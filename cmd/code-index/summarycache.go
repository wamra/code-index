package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarize"
	"github.com/wamra/code-index/internal/summarycache"
)

// metaCacheRun is the folder db meta key of what the last run that used the
// summary cache got from it.
const metaCacheRun = "summary_cache_last"

type cacheRun struct {
	At     string `json:"at"`
	Hits   int    `json:"hits"`   // summaries taken from the cache
	Misses int    `json:"misses"` // index: items the cache did not have; summarize: model calls
	Copied int    `json:"copied"` // folder summaries added to the cache
}

func summaryCachePath(cfg config.Config) string {
	return config.SummaryCachePath(configPath(), cfg.SummaryCache, homeDir())
}

func openSummaryCache(cfg config.Config, errw io.Writer) *summarycache.Cache {
	return summarycache.New(summaryCachePath(cfg), func(s string) { fmt.Fprintf(errw, "code-index: warning: %s\n", s) })
}

// syncSummaryCache copies the folder's summaries into the cache and, with
// apply, takes from it the ones the folder lacks. No model is called.
func syncSummaryCache(ctx context.Context, st *store.Store, cfg config.Config, cache *summarycache.Cache, kinds []string, sc summarize.Scope, apply bool) (run cacheRun, err error) {
	if run.Copied, err = summarize.BackfillCache(ctx, st, cache); err != nil || !apply {
		return run, err
	}
	if kinds == nil {
		kinds = summarize.KindsFromConfig(cfg.Summarize.Kinds)
	}
	run.Hits, run.Misses, err = summarize.ApplyCache(ctx, st, cache, summarize.Fingerprint(cfg.Summarize), kinds, sc)
	return run, err
}

func saveCacheRun(ctx context.Context, st *store.Store, run cacheRun) {
	if run.Hits+run.Misses+run.Copied == 0 {
		return
	}
	run.At = time.Now().UTC().Format(time.RFC3339)
	b, _ := json.Marshal(run)
	_ = st.SetMeta(context.WithoutCancel(ctx), metaCacheRun, string(b))
}

// indexSummaryCache is the cache step of an index run. It returns a clause for
// the run's report ("" when nothing was reused).
func indexSummaryCache(ctx context.Context, st *store.Store, cfg config.Config, errw io.Writer) (string, error) {
	cache := openSummaryCache(cfg, errw)
	defer cache.Close()
	run, err := syncSummaryCache(ctx, st, cfg, cache, nil, summarize.Scope{}, true)
	saveCacheRun(ctx, st, run)
	if err != nil || run.Hits == 0 {
		return "", err
	}
	return fmt.Sprintf("summary cache: reused %d summary(ies), no model call", run.Hits), nil
}

// statusCacheInfo is the summary_cache block of status --json.
type statusCacheInfo struct {
	Path  string    `json:"path,omitempty"`
	State string    `json:"state"`
	Rows  int64     `json:"rows"`
	Error string    `json:"error,omitempty"`
	Last  *cacheRun `json:"last_run,omitempty"`
}

func cacheStatus(ctx context.Context, st *store.Store, cfg config.Config) *statusCacheInfo {
	in := summarycache.Inspect(ctx, summaryCachePath(cfg))
	s := &statusCacheInfo{Path: in.Path, State: in.State, Rows: in.Rows, Error: in.Err}
	if v, _ := st.Meta(ctx, metaCacheRun); v != "" {
		var r cacheRun
		if json.Unmarshal([]byte(v), &r) == nil {
			s.Last = &r
		}
	}
	return s
}

// line is the cache as status and doctor print it.
func (s *statusCacheInfo) line() string {
	switch s.State {
	case summarycache.StateOff:
		return "off"
	case summarycache.StateMissing:
		return s.Path + " (not created yet)"
	case summarycache.StateOK:
		l := fmt.Sprintf("%s, %d row(s)", s.Path, s.Rows)
		if s.Last != nil {
			l += fmt.Sprintf("; last run: %d hit(s), %d miss(es), %d copied", s.Last.Hits, s.Last.Misses, s.Last.Copied)
		}
		return l
	}
	return s.Path + " is not used: " + s.Error
}

// cacheStepLimit bounds the summary cache step of an automatic run. The step
// reads two local databases and calls no model.
const cacheStepLimit = 30 * time.Second
