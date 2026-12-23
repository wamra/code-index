package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/summarize"
)

// status prints the index of this directory in the shared index-status/1 form
// that the index-status plugin reads: the pipeline stages from files to
// summaries with done, pending and failed counts, how many files changed on
// disk since indexing, and what needs attention with the command that fixes
// each. It is read-only and makes no provider call. The plugin runs it once
// per repository, in that repository's directory.

const statusSchema = "index-status/1"

type statusStage struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Unit    string `json:"unit"`
	Total   int64  `json:"total"`
	Done    int64  `json:"done"`
	Pending int64  `json:"pending"`
	Failed  int64  `json:"failed"`
}

type statusCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

type statusAttention struct {
	Severity string `json:"severity"`
	Text     string `json:"text"`
	Command  string `json:"command,omitempty"`
}

type statusLastRun struct {
	Finished string `json:"finished,omitempty"`
	Outcome  string `json:"outcome,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Millis   int64  `json:"millis,omitempty"`
}

type statusIndex struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"`
	Path      string            `json:"path"`
	State     string            `json:"state"`
	SizeBytes int64             `json:"size_bytes"`
	LastIndex string            `json:"last_index,omitempty"`
	LastRun   *statusLastRun    `json:"last_run,omitempty"`
	Stages    []statusStage     `json:"stages"`
	Counts    map[string]int64  `json:"counts"`
	Checks    []statusCheck     `json:"checks"`
	Attention []statusAttention `json:"attention"`
	// Models and Search say how the index's models and its search perform (see status_models.go).
	Models []statusModel        `json:"models,omitempty"`
	Search *metrics.SearchStats `json:"search,omitempty"`
	// SummaryCache is the machine-wide summary cache (see summarycache.go).
	SummaryCache *statusCacheInfo `json:"summary_cache,omitempty"`
	// Savings is what index calls saved against the grep-and-read baseline (metrics.ReadSavings); omitted when none was measured.
	Savings *metrics.SavingsStats `json:"savings,omitempty"`
	Detail  map[string]any        `json:"detail,omitempty"`
	// Running lists the jobs that hold their lock now (see runningJobs).
	Running []statusRunning `json:"running"`
}

// statusRunning is one job that is running: index, auto (an automatic run),
// embed or summarize. Since is when it started, when that is known.
type statusRunning struct {
	Job   string `json:"job"`
	Since string `json:"since,omitempty"`
}

// runningJobs probes the lock files beside the database without blocking: a
// held lock means the job runs now. auto.json only adds when an automatic run
// started; a "running" outcome there with no auto.lock held is a stale file and
// is not reported.
func runningJobs(dbPath string) []statusRunning {
	dir := filepath.Dir(dbPath)
	out := []statusRunning{}
	for _, j := range []struct{ job, lock string }{{"index", "index.lock"}, {"auto", "auto.lock"}, {"embed", "embed.lock"}, {"summarize", "summarize.lock"}} {
		if !filelock.Held(filepath.Join(dir, j.lock)) {
			continue
		}
		r := statusRunning{Job: j.job}
		if j.job == "auto" {
			if as, ok := readAutoState(dbPath); ok && as.Outcome == "running" && as.StartedMS > 0 {
				r.Since = time.UnixMilli(as.StartedMS).UTC().Format(time.RFC3339)
			}
		}
		out = append(out, r)
	}
	return out
}

type statusDoc struct {
	Schema  string        `json:"schema"`
	Plugin  string        `json:"plugin"`
	Version string        `json:"version"`
	Taken   string        `json:"taken"`
	Indexes []statusIndex `json:"indexes"`
}

func cmdStatus(args []string, out, errw io.Writer) int {
	fs := newFlags("status", errw)
	asJSON := fs.Bool("json", false, "print the index-status/1 JSON")
	detail := fs.Bool("detail", false, "also the language, symbol-kind and edge splits and the changed files")
	if _, err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	ix, err := repoStatus(context.Background(), errw, *detail)
	if err != nil {
		return fail(errw, "status: %v", err)
	}
	doc := statusDoc{Schema: statusSchema, Plugin: "code-index", Version: version, Taken: time.Now().UTC().Format(time.RFC3339), Indexes: []statusIndex{ix}}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			return fail(errw, "status: %v", err)
		}
		return 0
	}
	fmt.Fprintf(out, "%s: %s (%s)\n", ix.ID, ix.State, ix.Path)
	for _, s := range ix.Stages {
		fmt.Fprintf(out, "  %-14s %d of %d", s.Label, s.Done, s.Total)
		if s.Pending > 0 {
			fmt.Fprintf(out, ", %d pending", s.Pending)
		}
		if s.Failed > 0 {
			fmt.Fprintf(out, ", %d failed", s.Failed)
		}
		fmt.Fprintln(out)
	}
	if ix.SummaryCache != nil {
		fmt.Fprintf(out, "  summary cache  %s\n", ix.SummaryCache.line())
	}
	for _, a := range ix.Attention {
		fmt.Fprintf(out, "  %s: %s", a.Severity, a.Text)
		if a.Command != "" {
			fmt.Fprintf(out, " (%s)", a.Command)
		}
		fmt.Fprintln(out)
	}
	return 0
}

func split(ctx context.Context, db *sql.DB, q string) map[string]int64 {
	m := map[string]int64{}
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return m
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int64
		if rows.Scan(&k, &n) == nil {
			m[k] = n
		}
	}
	return m
}

func repoStatus(ctx context.Context, errw io.Writer, detail bool) (statusIndex, error) {
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return statusIndex{}, err
	}
	defer st.Close()
	db := st.DB()
	ix := statusIndex{ID: filepath.Base(root), Kind: "code", Path: root, Counts: map[string]int64{}, Checks: []statusCheck{}, Attention: []statusAttention{}, Running: runningJobs(st.Path())}
	if fi, err := os.Stat(st.Path()); err == nil {
		ix.SizeBytes = fi.Size()
	}
	ix.LastIndex, _ = st.Meta(ctx, "last_index_at")
	n := func(q string) int64 { return int64(count(ctx, db, q)) }
	files, failedFiles := n(`SELECT count(*) FROM files`), n(`SELECT count(*) FROM files WHERE status='failed'`)
	symbols, edges := n(`SELECT count(*) FROM symbols`), n(`SELECT count(*) FROM edges WHERE `+callEdgeKinds)
	relations := n(`SELECT count(*) FROM edges WHERE ` + relationEdgeKinds)
	chunks := n(`SELECT count(*) FROM chunks`)
	embedded := n(`SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`)
	embFailed := n(`SELECT count(*) FROM chunks WHERE embedded_at = 'failed'`)
	ix.Counts = map[string]int64{"files": files, "symbols": symbols, "edges": edges, "chunks": chunks, "chunks_embedded": embedded}
	if relations > 0 {
		ix.Counts["type_relations"] = relations // implements and extends; not part of "edges"
	}
	if uses := n(`SELECT count(*) FROM edges WHERE ` + useEdgeKinds + ` AND dst_symbol_id IS NOT NULL`); uses > 0 {
		ix.Counts["usages"] = uses // references that are not calls; not part of "edges"
	}
	if imps := n(`SELECT count(*) FROM edges WHERE ` + importEdgeKinds); imps > 0 {
		ix.Counts["import_edges"] = imps // read from the toolchain; not part of "edges"
		ix.Counts["import_external"] = n(`SELECT count(*) FROM edges WHERE ` + importEdgeKinds + ` AND reason='external'`)
	}

	cfg, _, _, cerr := loadConfig(root)
	fp := ""
	if cerr == nil {
		fp = summarize.Fingerprint(cfg.Summarize)
	}
	var sDone, sPending, sFailed int64
	if counts, err := summarize.CountAll(ctx, db, fp); err == nil {
		for _, c := range counts {
			sDone, sPending, sFailed = sDone+int64(c.Done), sPending+int64(c.Pending), sFailed+int64(c.Failed)
		}
	}
	ix.Stages = []statusStage{
		{ID: "files", Label: "Source files", Unit: "files", Total: files, Done: files - failedFiles, Failed: failedFiles},
		{ID: "symbols", Label: "Symbols", Unit: "symbols", Total: symbols, Done: symbols},
		{ID: "edges", Label: "Call edges", Unit: "edges", Total: edges, Done: edges},
		{ID: "embedded", Label: "Embedded", Unit: "chunks", Total: chunks, Done: embedded, Pending: chunks - embedded - embFailed, Failed: embFailed},
		{ID: "summarized", Label: "Summarized", Unit: "items", Total: sDone + sPending + sFailed, Done: sDone, Pending: sPending, Failed: sFailed},
	}
	if relations > 0 { // an index without type relations shows the stages it always did
		ix.Stages = slices.Insert(ix.Stages, 3, statusStage{ID: "relations", Label: "Type relations", Unit: "relations", Total: relations, Done: relations})
	}

	// What changed on disk since the last index run.
	var changed []string
	modified, deleted := int64(0), int64(0)
	if rows, err := db.QueryContext(ctx, `SELECT path, COALESCE(mtime,0), COALESCE(size,0), sha256 FROM files`); err == nil {
		for rows.Next() {
			var p, sha string
			var mt, sz int64
			if rows.Scan(&p, &mt, &sz, &sha) != nil {
				continue
			}
			switch search.Staleness(root, p, mt, sz, sha) {
			case "modified":
				modified++
				changed = append(changed, p)
			case "deleted":
				deleted++
				changed = append(changed, p)
			}
		}
		rows.Close()
	}
	ix.Counts["files_modified"], ix.Counts["files_deleted"] = modified, deleted

	if as, ok := readAutoState(st.Path()); ok {
		lr := &statusLastRun{Outcome: as.Outcome, Summary: as.Summary}
		if as.FinishedMS > 0 {
			lr.Finished = time.UnixMilli(as.FinishedMS).UTC().Format(time.RFC3339)
			lr.Millis = as.FinishedMS - as.StartedMS
		}
		ix.LastRun = lr
	}

	switch {
	case cerr != nil:
		ix.Checks = append(ix.Checks, statusCheck{"config", "fail", cerr.Error()})
		ix.Attention = append(ix.Attention, statusAttention{"high", "The configuration cannot be read: " + cerr.Error(), "code-index doctor"})
	case !cfg.EmbedEnabled():
		ix.Checks = append(ix.Checks, statusCheck{"semantic search", "warn", "off: names and full text only"})
		cmd := "code-index config upgrade --write"
		if oldStarterHint() == "" {
			cmd = "code-index config init"
		}
		if chunks > 0 {
			ix.Attention = append(ix.Attention, statusAttention{"high", fmt.Sprintf("Embeddings are off: none of %d chunks has one, so search matches names and text only.", chunks), cmd})
		}
	default:
		ix.Checks = append(ix.Checks, statusCheck{"semantic search", "ok", "on"})
	}
	if cerr == nil {
		ix.Checks = append(ix.Checks, statusCheck{"preset", "info", presetDetail(cfg)}, statusCheck{"summaries", "info", cfg.SummariesState()})
	}
	if failedFiles > 0 {
		ix.Attention = append(ix.Attention, statusAttention{"medium", fmt.Sprintf("%d files failed to index.", failedFiles), "code-index index"})
	}
	if modified+deleted > 0 {
		ix.Attention = append(ix.Attention, statusAttention{"medium", fmt.Sprintf("%d files changed on disk since the last index run (%d modified, %d deleted); search misses those edits.", modified+deleted, modified, deleted), "code-index sweep"})
	}
	if ix.LastRun != nil && (ix.LastRun.Outcome == "failed" || ix.LastRun.Outcome == "deadline") {
		ix.Attention = append(ix.Attention, statusAttention{"medium", "The last automatic run ended: " + ix.LastRun.Outcome + ".", "code-index doctor"})
	}
	if cerr == nil && cfg.EmbedEnabled() && chunks-embedded-embFailed > 0 {
		ix.Attention = append(ix.Attention, statusAttention{"low", fmt.Sprintf("%d chunks are not embedded yet.", chunks-embedded-embFailed), "code-index index --embed"})
	}
	if sPending > 0 && cerr == nil && cfg.Summarize.Enabled != nil && *cfg.Summarize.Enabled {
		ix.Attention = append(ix.Attention, statusAttention{"low", fmt.Sprintf("%d symbols and chunks have no summary yet.", sPending), "code-index summarize"})
	}
	statusModels(ctx, st, cfg, cerr == nil, &ix)
	if cerr == nil {
		ix.SummaryCache = cacheStatus(ctx, st, cfg)
	}
	switch {
	case files == 0:
		ix.State = "empty"
	case hasSev(ix.Attention, "high"):
		ix.State = "fail"
	case hasSev(ix.Attention, "medium"):
		ix.State = "warn"
	default:
		ix.State = "ok"
	}
	if detail {
		ix.Detail = map[string]any{
			"langs":          split(ctx, db, `SELECT lang, count(*) FROM files GROUP BY lang`),
			"symbol_kinds":   split(ctx, db, `SELECT kind, count(*) FROM symbols GROUP BY kind`),
			"edge_conf":      split(ctx, db, `SELECT confidence, count(*) FROM edges WHERE `+callEdgeKinds+` GROUP BY confidence`),
			"edge_source":    split(ctx, db, `SELECT source, count(*) FROM edges WHERE `+callEdgeKinds+` GROUP BY source`),
			"relation_kinds": split(ctx, db, `SELECT kind, count(*) FROM edges WHERE `+relationEdgeKinds+` GROUP BY kind`),
			"usage_kinds":    split(ctx, db, `SELECT COALESCE(usage,'other'), count(*) FROM edges WHERE `+useEdgeKinds+` AND dst_symbol_id IS NOT NULL GROUP BY usage`),
			"changed":        changed[:min(len(changed), 20)],
		}
		if cerr == nil {
			if u, _, err := uncovered(cfg, root); err == nil {
				ix.Detail["uncovered"] = u
			}
		}
	}
	return ix, nil
}

func hasSev(a []statusAttention, s string) bool {
	for _, x := range a {
		if x.Severity == s {
			return true
		}
	}
	return false
}
