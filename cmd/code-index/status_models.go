package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarize"
)

// The models block of index-status/1: one entry per model and stage, saying
// what the model made (from the index) and how fast it ran (from the metrics
// log, absent until a run was measured), and one search entry saying which
// route answered searches and whether results were opened. The shape is the
// same in session-index, code-index and specs-index.

type statusModelItems struct {
	Total   int64 `json:"total"`
	Done    int64 `json:"done"`
	Pending int64 `json:"pending"`
	Failed  int64 `json:"failed"`
}

type statusModel struct {
	Stage   string `json:"stage"` // embed | summarize | embed_summaries
	Label   string `json:"label"`
	Model   string `json:"model"`   // the fingerprint the index records
	Current bool   `json:"current"` // the configured model; false: an earlier one whose work is still in the index
	Unit    string `json:"unit"`
	// Items is what this model made, counted in the index. Pending counts only
	// for the current model.
	Items          statusModelItems    `json:"items"`
	FailureReasons [][]any             `json:"failure_reasons,omitempty"` // [reason, count], most frequent first
	ByDay          [][]any             `json:"by_day,omitempty"`          // [day, items made]
	Speed          *metrics.ModelStats `json:"speed"`                     // null: nothing measured yet
}

// statusModels fills ix.Models and ix.Search. Every part is optional: a query
// or a log that cannot be read leaves its part out. It reads the log and the
// index and writes nothing, and asks no model.
func statusModels(ctx context.Context, st *store.Store, cfg config.Config, cfgOK bool, ix *statusIndex) {
	db := st.DB()
	sum, _ := metrics.Read(filepath.Dir(st.Path()))
	ix.Search = sum.Search
	ix.Savings, _ = metrics.ReadSavings(filepath.Dir(st.Path()))
	speed := func(stage, model string) *metrics.ModelStats {
		for i := range sum.Models {
			if m := &sum.Models[i]; m.Stage == stage && m.Model == model {
				return m
			}
		}
		return nil
	}
	stage := func(id string) statusStage {
		for _, s := range ix.Stages {
			if s.ID == id {
				return s
			}
		}
		return statusStage{}
	}

	// Embedding: one model per index, named by the stored fingerprint. A change
	// of embedder sends every chunk back to pending, so there are no earlier ones.
	stored, _ := st.Meta(ctx, "embed_fingerprint")
	stored = provider.NormalizeFingerprint(stored)
	configured := ""
	if cfgOK && cfg.EmbedEnabled() {
		ec := cfg.Embed.EmbedConfig
		if d, err := st.VecDims(ctx); ec.Dims == 0 && err == nil {
			ec.Dims = d
		}
		if emb, err := provider.NewEmbedder(ec); err == nil {
			configured = provider.NormalizeFingerprint(emb.Fingerprint())
		}
	}
	model := stored
	if model == "" {
		model = configured
	}
	if e := stage("embedded"); model != "" && (e.Total > 0 || stored != "") {
		m := statusModel{Stage: metrics.StageEmbed, Label: "Embedding", Model: model, Current: configured != "" && configured == model, Unit: "chunks",
			Items: statusModelItems{e.Total, e.Done, e.Pending, e.Failed}, Speed: speed(metrics.StageEmbed, model)}
		m.ByDay = dayRows(ctx, db, `SELECT substr(embedded_at,1,10), count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed' GROUP BY 1 ORDER BY 1`)
		ix.Models = append(ix.Models, m)
	}

	// Summaries: every model that wrote one, the configured one first.
	current := ""
	enabled := false
	if cfgOK {
		current = summarize.Fingerprint(cfg.Summarize)
		enabled = cfg.Summarize.Enabled != nil && *cfg.Summarize.Enabled
	}
	s := stage("summarized")
	done := map[string]int64{}
	var order []string
	if rows, err := db.QueryContext(ctx, `SELECT fingerprint, count(*) FROM summaries WHERE status = 'ok' GROUP BY 1 ORDER BY 2 DESC, 1`); err == nil {
		for rows.Next() {
			var fp string
			var n int64
			if rows.Scan(&fp, &n) == nil {
				done[fp] = n
				if fp != current {
					order = append(order, fp)
				}
			}
		}
		rows.Close()
	}
	if current != "" && (enabled || s.Done > 0 || s.Failed > 0) {
		order = append([]string{current}, order...)
	}
	for _, fp := range order {
		m := statusModel{Stage: metrics.StageSummarize, Label: "Summaries", Model: fp, Current: fp == current, Unit: "items",
			Items: statusModelItems{Total: done[fp], Done: done[fp]}, Speed: speed(metrics.StageSummarize, fp)}
		if m.Current {
			// What is waiting or failed is the configured model's to do.
			m.Items = statusModelItems{Total: s.Total, Done: s.Done, Pending: s.Pending, Failed: s.Failed}
			m.FailureReasons = reasonRows(ctx, db, fp)
		}
		m.ByDay = dayRows(ctx, db, `SELECT substr(updated_at,1,10), count(*) FROM summaries WHERE status = 'ok' AND updated_at IS NOT NULL AND fingerprint = ? GROUP BY 1 ORDER BY 1`, fp)
		ix.Models = append(ix.Models, m)
	}

	// Summary vectors: made with the index's embedder, one per summary.
	if stored != "" {
		emb, pend, failed, err := store.SummaryEmbedCounts(ctx, db, stored)
		if err == nil && (emb+failed > 0 || cfgOK && cfg.EmbedSummaries() && cfg.EmbedEnabled() && pend > 0) {
			m := statusModel{Stage: metrics.StageEmbedSummaries, Label: "Summary embedding", Model: stored, Current: configured == stored, Unit: "summaries",
				Items: statusModelItems{int64(emb + pend + failed), int64(emb), int64(pend), int64(failed)}, Speed: speed(metrics.StageEmbedSummaries, stored)}
			m.ByDay = dayRows(ctx, db, `SELECT substr(embedded_at,1,10), count(*) FROM summary_embeds WHERE embed_fingerprint = ? AND embedded_at <> 'failed' GROUP BY 1 ORDER BY 1`, stored)
			ix.Models = append(ix.Models, m)
		}
	}
}

// reasonRows is the [reason, count] list of the summaries fp failed, most frequent first.
func reasonRows(ctx context.Context, db *sql.DB, fp string) [][]any {
	rows, err := db.QueryContext(ctx, `SELECT COALESCE(fail_reason,''), count(*) FROM summaries WHERE status = 'failed' AND fingerprint = ? GROUP BY 1 ORDER BY 2 DESC, 1 LIMIT 8`, fp)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out [][]any
	for rows.Next() {
		var reason string
		var n int64
		if rows.Scan(&reason, &n) == nil {
			out = append(out, []any{reason, n})
		}
	}
	return out
}

// dayRows runs a [day, count] query; nil when it fails. Rows without a day
// (a timestamp that is not a date) are left out.
func dayRows(ctx context.Context, db *sql.DB, q string, args ...any) [][]any {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out [][]any
	for rows.Next() {
		var day sql.NullString
		var n int64
		if rows.Scan(&day, &n) != nil {
			return nil
		}
		if len(day.String) == 10 && strings.Count(day.String, "-") == 2 {
			out = append(out, []any{day.String, n})
		}
	}
	return out
}
