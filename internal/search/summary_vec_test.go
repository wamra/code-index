package search_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

// summarize gives deploy_release a summary whose words appear nowhere in the code.
func summarizeDeploy(t *testing.T, w *workspace, text string) {
	t.Helper()
	var key string
	w.st.DB().QueryRow(`SELECT summary_key FROM symbols WHERE name='deploy_release'`).Scan(&key)
	if key == "" {
		t.Fatal("deploy_release has no summary key")
	}
	if err := store.SummaryOK(context.Background(), w.st.DB(), key, store.SummaryFunction, "fp", text); err != nil {
		t.Fatal(err)
	}
}

func TestSummaryVectorLegFindsCodeBySummary(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	w := setup(t)
	e := embedder(t, srv.URL, "fake")
	ctx := context.Background()
	const q = "quokka zebra marmalade"
	summarizeDeploy(t, w, "Quokka zebra marmalade orchestrator.")

	// chunks only: the summary vector leg has nothing to add
	if r, err := embed.DrainAll(ctx, w.st, e, embed.Opts{}); err != nil || r.Chunks == 0 || r.Summaries != 0 {
		t.Fatalf("drain without summaries: %+v %v", r, err)
	}
	hits0, route := run(t, w, q, search.Opts{Mode: "vector", Embedder: e})
	if route != "vector" {
		t.Errorf("no summary vectors yet: route = %s", route)
	}
	if len(hits0) > 0 && hits0[0].Qualified == "deploy_release" {
		t.Errorf("the test needs deploy_release not to win on chunk vectors alone: %s", names(hits0))
	}

	r, err := embed.DrainAll(ctx, w.st, e, embed.Opts{Summaries: true})
	if err != nil || r.Summaries != 1 || r.Chunks != 0 {
		t.Fatalf("drain summaries: %+v %v", r, err)
	}
	for _, mode := range []string{"vector", "auto", "hybrid"} {
		hits, route := run(t, w, q, search.Opts{Mode: mode, Embedder: e})
		if len(hits) == 0 || hits[0].Qualified != "deploy_release" || !strings.Contains(route, "summaries") && mode != "auto" {
			t.Errorf("mode %s: route=%s hits=%s", mode, route, names(hits))
		}
		if mode == "vector" && route != "vector+summaries" {
			t.Errorf("vector route = %s", route)
		}
		if mode == "hybrid" && route != "hybrid (fts+vector+summaries)" {
			t.Errorf("hybrid route = %s", route)
		}
	}
	// filters still apply to the mapped rows
	hits, _ := run(t, w, q, search.Opts{Mode: "vector", Embedder: e, Lang: "powershell", K: 20})
	for _, h := range hits {
		if h.Lang != "powershell" {
			t.Errorf("lang filter leak: %+v", h)
		}
	}
	hits, _ = run(t, w, q, search.Opts{Mode: "vector", Embedder: e, Path: "deploy.sh", K: 20})
	if len(hits) == 0 || hits[0].Qualified != "deploy_release" {
		t.Errorf("path filter: %s", names(hits))
	}

	// embed.summaries false: the leg is off, the chunk legs are untouched
	_, route = run(t, w, q, search.Opts{Mode: "vector", Embedder: e, NoSummaryVectors: true})
	if route != "vector" {
		t.Errorf("NoSummaryVectors: route = %s", route)
	}
}

func TestSummaryVectorLegDegradesSilently(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	w := setup(t)
	e := embedder(t, srv.URL, "fake")
	ctx := context.Background()
	summarizeDeploy(t, w, "Quokka zebra marmalade orchestrator.")
	if _, err := embed.DrainAll(ctx, w.st, e, embed.Opts{Summaries: true}); err != nil {
		t.Fatal(err)
	}
	var warnings []string
	warn := func(m string) { warnings = append(warnings, m) }

	// embedder off: full text, which still finds the summary text; no warning about summaries
	hits, route := run(t, w, "quokka zebra marmalade", search.Opts{Warn: warn})
	if route != "fts" || len(hits) == 0 || hits[0].Qualified != "deploy_release" || len(warnings) != 0 {
		t.Errorf("no embedder: route=%s hits=%s warnings=%v", route, names(hits), warnings)
	}

	// slow embedder: the existing timeout fallback, nothing new in the message
	srv.Delay.Store(int64(3 * time.Second))
	tune := config.SearchConfig{EmbedTimeoutMS: 100}
	_, route = run(t, w, "quokka zebra marmalade", search.Opts{Embedder: e, Tuning: tune, Warn: warn})
	if route != "fts" || len(warnings) != 1 || !strings.Contains(warnings[0], "timed out after 100ms") {
		t.Errorf("timeout: route=%s warnings=%v", route, warnings)
	}
	srv.Delay.Store(0)

	// summary vectors dropped (a database that never had them): no warning, plain vector route
	warnings = nil
	w.st.DB().Exec(`DELETE FROM summary_vec`)
	w.st.DB().Exec(`DELETE FROM summary_embeds`)
	_, route = run(t, w, "quokka zebra marmalade", search.Opts{Embedder: e, Warn: warn})
	if route != "vector" || len(warnings) != 0 {
		t.Errorf("no summary vectors: route=%s warnings=%v", route, warnings)
	}
}
