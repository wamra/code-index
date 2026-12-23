package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/extract"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarize"
	"github.com/wamra/code-index/internal/summarycache"
	"github.com/wamra/code-index/internal/workspace"
)

func count(ctx context.Context, db *sql.DB, q string, args ...any) int {
	var n int
	_ = db.QueryRowContext(ctx, q, args...).Scan(&n)
	return n
}

// breakdown renders "a 3, b 2" from a two-column (label, n) query.
func breakdown(ctx context.Context, db *sql.DB, q string) string {
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return err.Error()
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var l string
		var n int
		if rows.Scan(&l, &n) == nil {
			parts = append(parts, fmt.Sprintf("%s %d", l, n))
		}
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

func cmdStats(args []string, out, errw io.Writer) int {
	fs := newFlags("stats", errw)
	brief := fs.Bool("brief", false, "a few lines: counts, summaries, embedder and how many files changed since indexing")
	if _, err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "stats: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	db := st.DB()
	if *brief {
		return statsBrief(ctx, st, root, out)
	}
	size := int64(0)
	if fi, err := os.Stat(st.Path()); err == nil {
		size = fi.Size()
	}
	fmt.Fprintf(out, "workspace:   %s\n", root)
	fmt.Fprintf(out, "database:    %s (%.1f KiB)\n", st.Path(), float64(size)/1024)
	last, _ := st.Meta(ctx, "last_index_at")
	if last == "" {
		last = "never"
	}
	fmt.Fprintf(out, "last index:  %s\n", last)
	fmt.Fprintf(out, "files:       %d (%s)\n", count(ctx, db, `SELECT count(*) FROM files`),
		breakdown(ctx, db, `SELECT status, count(*) FROM files GROUP BY status ORDER BY status`))
	fmt.Fprintf(out, "  by lang:   %s\n", breakdown(ctx, db, `SELECT lang, count(*) FROM files GROUP BY lang ORDER BY lang`))
	fmt.Fprintf(out, "symbols:     %d\n", count(ctx, db, `SELECT count(*) FROM symbols`))
	fmt.Fprintf(out, "  by kind:   %s\n", breakdown(ctx, db, `SELECT kind, count(*) FROM symbols GROUP BY kind ORDER BY count(*) DESC, kind`))
	total := count(ctx, db, `SELECT count(*) FROM chunks`)
	done := count(ctx, db, `SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`)
	failed := count(ctx, db, `SELECT count(*) FROM chunks WHERE embedded_at = 'failed'`)
	fmt.Fprintf(out, "chunks:      %d (embedded %d, pending %d, failed %d)\n", total, done, total-done-failed, failed)
	fmt.Fprintf(out, "body text:   %d window(s) in %d file(s)\n", count(ctx, db, `SELECT count(*) FROM body_chunks`), count(ctx, db, `SELECT count(DISTINCT file_id) FROM body_chunks`))
	fmt.Fprintf(out, "edges:       %d\n", count(ctx, db, `SELECT count(*) FROM edges WHERE `+callEdgeKinds))
	fmt.Fprintf(out, "  by kind:   %s\n", breakdown(ctx, db, `SELECT kind, count(*) FROM edges WHERE `+callEdgeKinds+` GROUP BY kind ORDER BY count(*) DESC, kind`))
	fmt.Fprintf(out, "  by source: %s\n", breakdown(ctx, db, `SELECT source, count(*) FROM edges WHERE `+callEdgeKinds+` GROUP BY source ORDER BY count(*) DESC, source`))
	fmt.Fprintf(out, "  by conf:   %s\n", breakdown(ctx, db, `SELECT confidence, count(*) FROM edges WHERE `+callEdgeKinds+` GROUP BY confidence ORDER BY count(*) DESC, confidence`))
	fmt.Fprintf(out, "  by prov:   %s\n", breakdown(ctx, db, `SELECT provenance, count(*) FROM edges WHERE `+callEdgeKinds+` GROUP BY provenance ORDER BY count(*) DESC, provenance`))
	if n := count(ctx, db, `SELECT count(*) FROM edges WHERE `+relationEdgeKinds); n > 0 {
		fmt.Fprintf(out, "type relations: %d\n", n)
		fmt.Fprintf(out, "  by kind:   %s\n", breakdown(ctx, db, `SELECT kind, count(*) FROM edges WHERE `+relationEdgeKinds+` GROUP BY kind ORDER BY count(*) DESC, kind`))
	}
	if u := useCountsText(ctx, db); u != "" {
		fmt.Fprintf(out, "usages:      %s\n", u)
	}
	if n := count(ctx, db, `SELECT count(*) FROM edges WHERE `+importEdgeKinds); n > 0 {
		fmt.Fprintf(out, "imports:     %d (external %d)\n", n, count(ctx, db, `SELECT count(*) FROM edges WHERE `+importEdgeKinds+` AND reason='external'`))
		fmt.Fprintf(out, "  by lang:   %s\n", breakdown(ctx, db, `SELECT f.lang, count(*) FROM edges e JOIN files f ON f.id=e.file_id WHERE e.kind='imports' AND e.source='tool' GROUP BY f.lang ORDER BY count(*) DESC, f.lang`))
	}
	fp := ""
	if cfg, _, _, err := loadConfig(root); err == nil {
		fp = summarize.Fingerprint(cfg.Summarize)
	}
	if counts, err := summarize.CountAll(ctx, db, fp); err == nil {
		var done, pending, failed int
		for _, c := range counts {
			done, pending, failed = done+c.Done, pending+c.Pending, failed+c.Failed
		}
		fmt.Fprintf(out, "summaries:   done %d, pending %d, failed %d\n", done, pending, failed)
		for _, c := range counts {
			fmt.Fprintf(out, "  %-9s  done %d, pending %d, failed %d\n", c.Kind+":", c.Done, c.Pending, c.Failed)
		}
		fmt.Fprintf(out, "  %-9s  %s\n", "vectors:", summaryVectors(ctx, st))
	}
	efp, _ := st.Meta(ctx, "embed_fingerprint")
	dims, _ := st.VecDims(ctx)
	if efp == "" {
		fmt.Fprintln(out, "embedder:    none recorded")
	} else {
		fmt.Fprintf(out, "embedder:    %s (%d dims)\n", efp, dims)
	}
	if s := semanticStatus(ctx, st, root); s != "" {
		fmt.Fprintf(out, "semantic:    %s\n", s)
	}
	if h := oldStarterHint(); h != "" {
		fmt.Fprintf(out, "hint:        %s\n", h)
	}
	if cfg, _, _, err := loadConfig(root); err == nil {
		fmt.Fprintf(out, "patterns:    %s\n", patternSummary(cfg))
	}
	return 0
}

// statsBrief is `stats --brief`: the counts, the summaries, the embedder and the
// freshness of the files on disk, in a few lines.
func statsBrief(ctx context.Context, st *store.Store, root string, out io.Writer) int {
	db := st.DB()
	last, _ := st.Meta(ctx, "last_index_at")
	if last == "" {
		last = "never"
	}
	fmt.Fprintf(out, "workspace:  %s\nlast index: %s\n", root, last)
	fmt.Fprintf(out, "files:      %d; symbols %d; edges %d; chunks %d (embedded %d)\n",
		count(ctx, db, `SELECT count(*) FROM files`), count(ctx, db, `SELECT count(*) FROM symbols`), count(ctx, db, `SELECT count(*) FROM edges WHERE `+callEdgeKinds),
		count(ctx, db, `SELECT count(*) FROM chunks`), count(ctx, db, `SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`))
	if n := count(ctx, db, `SELECT count(*) FROM edges WHERE `+relationEdgeKinds); n > 0 {
		fmt.Fprintf(out, "relations:  %d type relation(s) (implements, extends)\n", n)
	}
	if u := useCountsText(ctx, db); u != "" {
		fmt.Fprintf(out, "usages:     %s\n", u)
	}
	if n := count(ctx, db, `SELECT count(*) FROM edges WHERE `+importEdgeKinds); n > 0 {
		fmt.Fprintf(out, "imports:    %d import edge(s) (%d external)\n", n, count(ctx, db, `SELECT count(*) FROM edges WHERE `+importEdgeKinds+` AND reason='external'`))
	}
	if failed := count(ctx, db, `SELECT count(*) FROM files WHERE status='failed'`); failed > 0 {
		fmt.Fprintf(out, "failed:     %d file(s) failed to index\n", failed)
	}
	fp := ""
	cfg, _, cnotes, cerr := loadConfig(root)
	if cerr == nil {
		fp = summarize.Fingerprint(cfg.Summarize)
	}
	if counts, err := summarize.CountAll(ctx, db, fp); err == nil {
		var done, pending, failed int
		for _, c := range counts {
			done, pending, failed = done+c.Done, pending+c.Pending, failed+c.Failed
		}
		fmt.Fprintf(out, "summaries:  done %d, pending %d, failed %d\n", done, pending, failed)
	}
	fmt.Fprintf(out, "sum. vecs:  %s\n", summaryVectors(ctx, st))
	if efp, _ := st.Meta(ctx, "embed_fingerprint"); efp == "" {
		fmt.Fprintln(out, "embedder:   none recorded")
	} else {
		dims, _ := st.VecDims(ctx)
		fmt.Fprintf(out, "embedder:   %s (%d dims)\n", efp, dims)
	}
	if s := semanticStatus(ctx, st, root); s != "" {
		fmt.Fprintf(out, "semantic:   %s\n", s)
	}
	if h := oldStarterHint(); h != "" {
		fmt.Fprintf(out, "hint:       %s\n", h)
	}
	modified, deleted := 0, 0
	if rows, err := db.QueryContext(ctx, `SELECT path, COALESCE(mtime,0), COALESCE(size,0), sha256 FROM files`); err == nil {
		for rows.Next() {
			var p, sha string
			var mt, sz int64
			if rows.Scan(&p, &mt, &sz, &sha) == nil {
				switch search.Staleness(root, p, mt, sz, sha) {
				case "modified":
					modified++
				case "deleted":
					deleted++
				}
			}
		}
		rows.Close()
	}
	if modified+deleted == 0 {
		fmt.Fprintln(out, "freshness:  every indexed file matches the disk")
	} else {
		fmt.Fprintf(out, "freshness:  STALE: %d file(s) modified, %d deleted since indexing\n", modified, deleted)
	}
	if cerr == nil {
		fmt.Fprintf(out, "patterns:   %s\n", patternSummary(cfg))
		fmt.Fprintf(out, "auto:       index.auto %s", cfg.Index.Auto)
		if as, ok := readAutoState(st.Path()); ok {
			fmt.Fprintf(out, "; last automatic run %s ago: %s", time.Since(time.UnixMilli(max(as.StartedMS, as.FinishedMS))).Round(time.Second), as.Outcome)
		}
		fmt.Fprintln(out)
	}
	// configuration notes (a setting the trust rule ignored, a bad value): the one place a caller
	// that drops stderr, such as the Claude Code mod's status tool, still sees them
	for _, n := range cnotes {
		fmt.Fprintf(out, "note:       %s\n", n)
	}
	if def, ok := orphanedDefault(root, st.Path()); ok {
		fmt.Fprintf(out, "note:       an older index is left at %s; the configured database is %s\n", def, st.Path())
	}
	return 0
}

// patternSummary is the effective index.include and index.ignore counts (after
// the layers and defaults are applied), for status and doctor.
func patternSummary(cfg config.Config) string {
	inc, incRe, ign, ignRe := cfg.Index.PatternCounts()
	in := "index.include: none (every file of a configured language)"
	if inc > 0 {
		in = fmt.Sprintf("index.include: %d pattern(s), %d regex", inc, incRe)
	}
	return fmt.Sprintf("%s; index.ignore: %d pattern(s), %d regex", in, ign, ignRe)
}

// repoIgnoreNote returns a note when the repo's own file sets index.ignore and
// the effective list is not what that file alone would give (the way releases
// before 2.0.0 layered it: the repo list replaced the central one).
func repoIgnoreNote(cfg config.Config, root string) string {
	own, ok := config.RepoIgnore(root)
	if !ok {
		return ""
	}
	if len(own) == 0 {
		own = config.DefaultIgnore
	}
	if slices.Equal(own, cfg.Index.Ignore) {
		return ""
	}
	return fmt.Sprintf("the repo's own index.ignore (%d pattern(s)) is added to the central and default patterns instead of replacing them since 2.0.0; the effective list has %d, so the next `index` run may skip or pick up other files", len(own), len(cfg.Index.Ignore))
}

// presetDetail is the doctor and status text of the capacity preset: how it was
// chosen and which defaults it supplied.
func presetDetail(cfg config.Config) string {
	s := cfg.PresetLine()
	if keys := cfg.PresetFromKeys(); len(keys) > 0 {
		s += "; defaults from it: " + strings.Join(keys, ", ")
	} else {
		s += "; no defaults from it"
	}
	return s
}

type check struct{ level, name, detail string }

func cmdDoctor(args []string, out, errw io.Writer) int {
	fs := newFlags("doctor", errw)
	noIndex := fs.Bool("no-index", false, "check the configuration, language servers and embedder only; skip the index of this directory")
	if _, err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	var checks []check
	add := func(level, name, format string, a ...any) {
		checks = append(checks, check{level, name, fmt.Sprintf(format, a...)})
	}
	ctx := context.Background()

	cfg, csrc, cnotes, cerr := loadConfig(cwdRoot())
	if cerr != nil {
		add("FAIL", "config", "%v", cerr)
	} else {
		files := map[string]bool{}
		for k, f := range csrc {
			if k != "discovery" && k != "discovery_state" && f != "default" && f != config.DiscoveredSource {
				files[strings.SplitN(f, "#", 2)[0]] = true
			}
		}
		switch csrc["discovery_state"] {
		case config.DiscoveryDiscovered:
			add("ok", "config", "%d language(s) discovered on this machine on each run (nothing written; `code-index config init` writes them for editing): %s", len(cfg.Languages), csrc["discovery"])
		case config.DiscoveryOff:
			add("WARN", "config", "no language is indexed: %s", csrc["discovery"])
		default:
			add("ok", "config", "%d language(s), nothing discovered; files read: %s", len(cfg.Languages), joinKeys(files))
		}
	}
	for _, n := range cnotes {
		add("WARN", "config note", "%s", n)
	}
	if cerr == nil {
		add("ok", "preset", "%s", presetDetail(cfg))
	}
	if h := oldStarterHint(); h != "" {
		add("ok", "config hint", "%s", h)
	}

	if *noIndex {
		if cerr == nil {
			add("ok", "patterns", "%s", patternSummary(cfg))
			if n := repoIgnoreNote(cfg, cwdRoot()); n != "" {
				add("ok", "patterns note", "%s", n)
			}
			autoChecks(cfg, "", add)
			for _, name := range cfg.LanguageNames() {
				level, detail := languageCheck(cfg, cwdRoot(), name)
				add(level, "language "+name, "%s", detail)
			}
			coverageChecks(cfg, cwdRoot(), add)
			embedderCheck(ctx, cfg, nil, add)
			summarizerCheck(ctx, cfg, add)
		}
		return printChecks(checks, out)
	}

	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		add("FAIL", "index", "%v", err)
		return printChecks(checks, out)
	}
	defer st.Close()
	db := st.DB()
	ver, _ := st.Meta(ctx, "schema_version")
	add("ok", "index", "%s (schema %s)", st.Path(), ver)
	if def, ok := orphanedDefault(root, st.Path()); ok {
		add("WARN", "orphaned database", "%s exists next to the configured database %s: an older index that paths.db no longer points to (its vectors and summaries are not used; delete it, or move it over the configured one after removing that)", def, st.Path())
	}
	if !workspace.InWorkspaceDir(root, st.Path()) {
		if workspace.InRepo(root, st.Path()) {
			if ig, known := workspace.DBIgnored(root, st.Path()); !known {
				add("ok", "git-ignore", "the database %s is inside the repo; git-ignore status not checked (%s is not a git repo, or git is unavailable)", st.Path(), root)
			} else if !ig {
				add("WARN", "git-ignore", "the database %s is inside the repo and git does not ignore it; `code-index index` adds it (and its lock files) to the repo's info/exclude", st.Path())
			} else {
				add("ok", "git-ignore", "the database %s is inside the repo and ignored by git", st.Path())
			}
		} else {
			add("ok", "git-ignore", "the database is not inside the repo (CODE_INDEX_DB or paths.db), nothing to ignore")
		}
	} else if ig, known := workspace.GitIgnored(root); !known {
		add("ok", "git-ignore", "%s/ not checked (%s is not a git repo, or git is unavailable)", workspace.DirName, root)
	} else if ig {
		add("ok", "git-ignore", "%s/ is ignored by git", workspace.DirName)
	} else {
		add("WARN", "git-ignore", "%s/ is NOT ignored by git; `code-index index` adds it to the repo's info/exclude", workspace.DirName)
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		add("FAIL", "workspace", "root %s is not accessible", root)
	} else {
		add("ok", "workspace", "%s", root)
	}

	if cerr == nil {
		add("ok", "patterns", "%s", patternSummary(cfg))
		if n := repoIgnoreNote(cfg, root); n != "" {
			add("ok", "patterns note", "%s", n)
		}
		autoChecks(cfg, st.Path(), add)
	}
	for _, t := range []string{"chunk_fts", "name_fts", "body_fts"} {
		if err := store.FTSIntegrity(ctx, db, t); err != nil {
			add("FAIL", t, "integrity check: %v", err)
		} else {
			add("ok", t, "integrity check passed")
		}
	}
	syms, nameRows := count(ctx, db, `SELECT count(*) FROM symbols`), count(ctx, db, `SELECT count(*) FROM name_fts`)
	chunks, ftsRows := count(ctx, db, `SELECT count(*) FROM chunks`), count(ctx, db, `SELECT count(*) FROM chunk_fts`)
	if syms != nameRows || chunks != ftsRows {
		add("FAIL", "fts rows", "symbols %d vs name_fts %d, chunks %d vs chunk_fts %d (re-run `code-index index --force`)", syms, nameRows, chunks, ftsRows)
	} else {
		add("ok", "fts rows", "symbols %d = name_fts %d, chunks %d = chunk_fts %d", syms, nameRows, chunks, ftsRows)
	}
	if bodyRows, bodyFTS := count(ctx, db, `SELECT count(*) FROM body_chunks`), count(ctx, db, `SELECT count(*) FROM body_fts`); bodyRows != bodyFTS {
		add("FAIL", "body rows", "body_chunks %d vs body_fts %d (re-run `code-index index --force`)", bodyRows, bodyFTS)
	} else if !cfg.Index.BodySearchOn() {
		add("ok", "body rows", "body search is off (index.body_search); %d window(s) stored", bodyRows)
	} else {
		add("ok", "body rows", "%d window(s) of file text = body_fts %d", bodyRows, bodyFTS)
	}

	if cerr == nil {
		used := map[string]int{}
		rows, _ := db.QueryContext(ctx, `SELECT lang, count(*) FROM files GROUP BY lang`)
		if rows != nil {
			for rows.Next() {
				var l string
				var n int
				if rows.Scan(&l, &n) == nil {
					used[l] = n
				}
			}
			rows.Close()
		}
		for _, name := range cfg.LanguageNames() {
			level, detail := languageCheck(cfg, root, name)
			add(level, "language "+name, "%s (%d file(s) indexed)", detail, used[name])
		}
		importChecks(cfg, root, used, add)
		coverageChecks(cfg, root, add)
	}

	if failed := count(ctx, db, `SELECT count(*) FROM files WHERE status='failed'`); failed > 0 {
		add("WARN", "files", "%d file(s) failed to index; `code-index sweep` retries them", failed)
		rows, _ := db.QueryContext(ctx, `SELECT path, COALESCE(fail_reason,'') FROM files WHERE status='failed' ORDER BY path LIMIT 5`)
		if rows != nil {
			for rows.Next() {
				var p, r string
				if rows.Scan(&p, &r) == nil {
					add("WARN", "  failed", "%s: %s", p, oneLine(r, 160))
				}
			}
			rows.Close()
		}
	}
	// stale files
	frows, err := db.QueryContext(ctx, `SELECT path, COALESCE(mtime,0), COALESCE(size,0), sha256 FROM files`)
	if err == nil {
		modified, deleted := 0, 0
		for frows.Next() {
			var p, sha string
			var mt, sz int64
			if frows.Scan(&p, &mt, &sz, &sha) == nil {
				switch search.Staleness(root, p, mt, sz, sha) {
				case "modified":
					modified++
				case "deleted":
					deleted++
				}
			}
		}
		frows.Close()
		if modified+deleted > 0 {
			add("WARN", "freshness", "%d file(s) modified and %d deleted since indexing; run `code-index sweep`", modified, deleted)
		} else {
			add("ok", "freshness", "every indexed file matches the disk")
		}
	}

	var emb provider.Embedder
	if cerr == nil {
		emb = embedderCheck(ctx, cfg, st, add)
	}
	if emb != nil {
		fp, _ := st.Meta(ctx, "embed_fingerprint")
		dims, _ := st.VecDims(ctx)
		if fp != "" && fp != emb.Fingerprint() {
			add("WARN", "embeddings", "stored with %q, configured %q: vector search is off until `code-index index --embed` re-embeds", fp, emb.Fingerprint())
		} else if dims != 0 && emb.Dims() != 0 && dims != emb.Dims() {
			add("WARN", "embeddings", "index has %d dims, embedder %d", dims, emb.Dims())
		}
		pend, _ := embed.Pending(ctx, st)
		if pend > 0 {
			add("WARN", "embeddings", "%d chunk(s) pending; run `code-index index --embed`", pend)
		} else {
			add("ok", "embeddings", "no chunks pending")
		}
		switch {
		case !cfg.EmbedSummaries():
			add("ok", "summary vectors", "off (embed.summaries is false): summaries are searched by full text only")
		default:
			emb2, pend2, fail2, _ := store.SummaryEmbedCounts(ctx, db, fp)
			if pend2 > 0 {
				add("WARN", "summary vectors", "%d embedded, %d pending, %d failed; run `code-index index --embed`", emb2, pend2, fail2)
			} else {
				add("ok", "summary vectors", "%d embedded, none pending, %d failed", emb2, fail2)
			}
		}
		capN, src := cfg.Embed.DailyCap()
		usedToday, _ := store.UsageToday(ctx, db, store.UsageEmbed, time.Now())
		if capN == 0 {
			add("ok", "usage", "%d chunk(s) embedded today (UTC), cap: %s", usedToday, src)
		} else {
			add("ok", "usage", "%d of %d chunk(s) embedded today (UTC), cap: %s", usedToday, capN, src)
		}
	}
	if cerr == nil {
		summarizerCheck(ctx, cfg, add)
		summaryChecks(ctx, st, cfg, add)
		c := cacheStatus(ctx, st, cfg)
		level := "ok"
		if c.State == summarycache.StateNewer || c.State == summarycache.StateUnreadable {
			level = "WARN"
		}
		add(level, "summary cache", "%s", c.line())
	}
	return printChecks(checks, out)
}

// summarizerCheck reports the summarizer like the embedder: off, misconfigured,
// unreachable or reachable, with the key state and whether it is a hosted provider.
func summarizerCheck(ctx context.Context, cfg config.Config, add func(level, name, format string, a ...any)) {
	sc := cfg.Summarize
	if sc.Enabled != nil && !*sc.Enabled {
		if cfg.SummariesState() != "off (config)" {
			add("ok", "summarizer", "disabled by the %s preset (summarize.enabled defaults to false there; set it to true in config.json, or preset to custom): no summaries are made", cfg.PresetName())
			return
		}
		add("ok", "summarizer", "disabled (summarize.enabled is false): no summaries are made")
		return
	}
	s, err := provider.NewSummarizer(sc)
	if err != nil {
		add("FAIL", "summarizer", "%v", err)
		return
	}
	if sc.Provider == provider.Bedrock {
		// Bedrock has no free probe: its health check is a billed model request
		add("ok", "summarizer", "bedrock %s configured (region %q, hosted: source code is sent to it by `summarize`); not probed, because a probe is a billed model request", sc.Model, sc.Region)
		return
	}
	hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	herr := s.Health(hctx)
	cancel()
	if errors.Is(herr, provider.ErrRemoteModel) {
		add("FAIL", "summarizer", "%s %s: %v", sc.Provider, sc.Model, herr)
		return
	}
	if herr != nil {
		add("WARN", "summarizer", "%s %s: %v", sc.Provider, sc.Model, herr)
		return
	}
	where := "local"
	if provider.Hosted(sc.Provider, sc.BaseURL) {
		where = "hosted: source code is sent to it by `summarize`"
	}
	add("ok", "summarizer", "%s %s reachable (%s; api key: %s)", sc.Provider, sc.Model, where, provider.KeyState(sc.APIKeyEnv))
}

// summaryChecks reports what is summarized, the usage against the daily cap and
// whether summary_fts agrees with the summaries table.
func summaryChecks(ctx context.Context, st *store.Store, cfg config.Config, add func(level, name, format string, a ...any)) {
	db := st.DB()
	fp := summarize.Fingerprint(cfg.Summarize)
	counts, err := summarize.CountAll(ctx, db, fp)
	if err != nil {
		add("FAIL", "summaries", "%v", err)
		return
	}
	var done, pending, failed int
	for _, c := range counts {
		done, pending, failed = done+c.Done, pending+c.Pending, failed+c.Failed
	}
	switch {
	case failed > 0:
		add("WARN", "summaries", "done %d, pending %d, failed %d; `code-index summarize` retries failed items on later runs", done, pending, failed)
	case pending > 0:
		add("ok", "summaries", "done %d, pending %d (nothing is summarized until `code-index summarize` runs)", done, pending)
	default:
		add("ok", "summaries", "done %d, none pending", done)
	}
	if ok, rows := count(ctx, db, `SELECT count(*) FROM summaries WHERE status='ok'`), count(ctx, db, `SELECT count(*) FROM summary_fts`); ok != rows {
		add("FAIL", "summary_fts", "summaries %d vs summary_fts %d (a summary row and its full-text row disagree)", ok, rows)
	} else if err := store.FTSIntegrity(ctx, db, "summary_fts"); err != nil {
		add("FAIL", "summary_fts", "integrity check: %v", err)
	} else {
		add("ok", "summary_fts", "%d row(s) = summaries, integrity check passed", rows)
	}
	capN, src := cfg.Summarize.DailyCap()
	used, _ := store.UsageToday(ctx, db, store.UsageSummarize, time.Now())
	if capN == 0 {
		add("ok", "sum usage", "%d item(s) summarized today (UTC), cap: %s", used, src)
	} else {
		add("ok", "sum usage", "%d of %d item(s) summarized today (UTC), cap: %s", used, capN, src)
	}
}

func printChecks(checks []check, out io.Writer) int {
	code := 0
	for _, c := range checks {
		fmt.Fprintf(out, "%-5s %-14s %s\n", c.level, c.name, c.detail)
		if c.level == "FAIL" {
			code = 1
		}
	}
	return code
}

func joinKeys(m map[string]bool) string {
	if len(m) == 0 {
		return "none (defaults)"
	}
	return strings.Join(sortedKeys(m), ", ")
}

// languageCheck looks up the command of every extractor of the language
// (command_env, argv[0], command_fallbacks, as the indexer resolves them). It
// returns "ok" with "name (type): path" for each, or "WARN" naming the
// extractors whose command is missing.
func languageCheck(cfg config.Config, root, lang string) (level, detail string) {
	var found, missing []string
	for _, ne := range cfg.ExtractorsFor(lang) {
		p, err := extract.ResolveCommandIn(ne.Extractor, root, os.Getenv, exec.LookPath)
		if err != nil {
			missing = append(missing, fmt.Sprintf("%s (%s): %v", ne.Name, ne.Type, err))
			continue
		}
		found = append(found, fmt.Sprintf("%s (%s): %s", ne.Name, ne.Type, p))
	}
	switch {
	case len(found)+len(missing) == 0:
		return "WARN", "no extractor configured"
	case len(missing) > 0:
		d := "missing: " + strings.Join(missing, "; ")
		if len(found) > 0 {
			d += "; found: " + strings.Join(found, "; ")
		}
		return "WARN", d
	}
	return "ok", strings.Join(found, "; ")
}

// summaryVectors describes how many summaries have a vector made by the
// embedder recorded in the index (embedded, pending, failed).
func summaryVectors(ctx context.Context, st *store.Store) string {
	fp, _ := st.Meta(ctx, "embed_fingerprint")
	emb, pend, failed, err := store.SummaryEmbedCounts(ctx, st.DB(), fp)
	if err != nil {
		return "unknown: " + err.Error()
	}
	return fmt.Sprintf("embedded %d, pending %d, failed %d", emb, pend, failed)
}
