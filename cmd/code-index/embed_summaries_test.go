package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/store"
)

// summarizeSymbol stores a summary for the symbol called name, under the key its
// chunks carry, the way `summarize` would.
func summarizeSymbol(t *testing.T, e env, name, text string) {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var key string
	if err := st.DB().QueryRow(`SELECT summary_key FROM symbols WHERE name=?`, name).Scan(&key); err != nil || key == "" {
		t.Fatalf("key of %s: %q %v", name, key, err)
	}
	if err := store.SummaryOK(context.Background(), st.DB(), key, store.SummaryFunction, "fp", text); err != nil {
		t.Fatal(err)
	}
}

func TestIndexEmbedEmbedsSummariesAndStatsShowThem(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := setup(t, srv.URL)
	mustOK(t, "index", e.root, "--embed", "--quiet")
	if out := mustOK(t, "stats"); !strings.Contains(out, "vectors:   embedded 0, pending 0, failed 0") {
		t.Errorf("stats before any summary:\n%s", out)
	}

	summarizeSymbol(t, e, "Get-Widget", "Quokka zebra marmalade fetcher.")
	out := mustOK(t, "stats")
	if !strings.Contains(out, "vectors:   embedded 0, pending 1, failed 0") {
		t.Errorf("stats with a pending summary vector:\n%s", out)
	}
	if out := mustOK(t, "doctor"); !strings.Contains(out, "WARN  summary vectors") || !strings.Contains(out, "1 pending") {
		t.Errorf("doctor with a pending summary vector:\n%s", out)
	}
	out = mustOK(t, "index", e.root, "--embed", "--quiet")
	if !strings.Contains(out, "embedded 0 chunk(s) with") || !strings.Contains(out, "embedded 1 summary(ies)") {
		t.Fatalf("index --embed output: %s", out)
	}
	if out := mustOK(t, "stats"); !strings.Contains(out, "vectors:   embedded 1, pending 0, failed 0") {
		t.Errorf("stats after embedding:\n%s", out)
	}
	if out := mustOK(t, "stats", "--brief"); !strings.Contains(out, "sum. vecs:  embedded 1, pending 0, failed 0") {
		t.Errorf("stats --brief:\n%s", out)
	}
	if out := mustOK(t, "doctor"); !strings.Contains(out, "ok    summary vectors") || !strings.Contains(out, "1 embedded, none pending") {
		t.Errorf("doctor after embedding:\n%s", out)
	}
	// the summary vector finds the symbol by what its summary says
	out = mustOK(t, "search", "quokka zebra marmalade", "--mode", "vector", "--k", "3")
	if !strings.Contains(strings.Split(out, "\n")[0], "Get-Widget") || !strings.HasSuffix(strings.TrimSpace(out), "route: vector+summaries") {
		t.Errorf("vector search by summary:\n%s", out)
	}
	// a run with nothing new embeds nothing and says nothing about summaries
	if out := mustOK(t, "index", e.root, "--embed", "--quiet"); strings.Contains(out, "summary(ies)") {
		t.Errorf("second run: %s", out)
	}
}

func TestEmbedSummariesFalseKeepsSummariesOutOfVectors(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := setup(t, srv.URL)
	var cfg map[string]any
	b, _ := os.ReadFile(e.cfgPath)
	json.Unmarshal(b, &cfg)
	cfg["embed"].(map[string]any)["summaries"] = false
	b, _ = json.Marshal(cfg)
	os.WriteFile(e.cfgPath, b, 0o644)

	mustOK(t, "index", e.root, "--quiet")
	summarizeSymbol(t, e, "Get-Widget", "Quokka zebra marmalade fetcher.")
	out := mustOK(t, "index", e.root, "--embed", "--quiet")
	if strings.Contains(out, "summary(ies)") {
		t.Errorf("summaries were embedded although embed.summaries is false: %s", out)
	}
	if out := mustOK(t, "doctor"); !strings.Contains(out, "summary vectors") || !strings.Contains(out, "embed.summaries is false") {
		t.Errorf("doctor:\n%s", out)
	}
	if out := mustOK(t, "search", "quokka zebra marmalade", "--mode", "vector"); !strings.HasSuffix(strings.TrimSpace(out), "route: vector") {
		t.Errorf("search:\n%s", out)
	}
}
