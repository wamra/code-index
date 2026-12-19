package main

import (
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

// The index folder is shared with other indexes of the repo, so the log has
// this tool's own name.
func init() { metrics.FileName = "code-metrics.jsonl" }

// metricsFor returns the recorder of st's metrics log (code-metrics.jsonl in the
// folder that holds the database): how the models and search perform, for
// `status` to report. Only the repo's own index is ever measured, never a
// peer's. It is nil, recording nothing, with CODE_INDEX_METRICS=off.
func metricsFor(st *store.Store, errw io.Writer) *metrics.Recorder {
	if st == nil {
		return nil
	}
	r := metrics.New(filepath.Dir(st.Path()), "CODE_INDEX_METRICS")
	if r != nil {
		r.Warn = func(m string) { fmt.Fprintln(errw, m) }
	}
	return r
}

// logSearch notes one answered search in the metrics log: its mode, route,
// timings and the hashed ids of the hits, never the query. The plugin's tools
// run this command, so this is the one place both are measured.
func logSearch(rec *metrics.Recorder, asked, route string, k int, dur time.Duration, timing search.Timing, hits []search.Hit) {
	if rec == nil {
		return
	}
	s := metrics.Search{Mode: asked, Route: route, K: k, Dur: dur, Embedded: timing.Embedded, EmbedDur: timing.Embed}
	for _, h := range hits {
		id := h.ID()
		s.IDs = append(s.IDs, id)
		if len(h.Legs) > 0 {
			if s.Legs == nil {
				s.Legs = map[string][]string{}
			}
			s.Legs[id] = h.Legs
		}
	}
	rec.Search(s)
}
