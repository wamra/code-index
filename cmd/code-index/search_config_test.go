package main

import (
	"encoding/json"
	"testing"
)

type searchResult struct {
	Hits []struct {
		Score float64 `json:"score"`
	} `json:"hits"`
}

func searchJSON(t *testing.T, args ...string) searchResult {
	t.Helper()
	var r searchResult
	if err := json.Unmarshal([]byte(mustOK(t, append([]string{"search", "widget", "--json", "--mode", "fts"}, args...)...)), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestKFlagBeatsDefaultKBeatsDefault(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	base := len(searchJSON(t).Hits)
	if base < 4 {
		t.Fatalf("the fixture must give at least 4 hits for the test to mean anything, got %d", base)
	}
	patchConfig(t, e, map[string]any{"search": map[string]any{"default_k": 2}})
	if got := len(searchJSON(t).Hits); got != 2 {
		t.Errorf("search.default_k=2: %d hits", got)
	}
	if got := len(searchJSON(t, "--k", "3").Hits); got != 3 {
		t.Errorf("--k 3 must beat search.default_k: %d hits", got)
	}
	// --k equal to the built-in default is still explicit
	patchConfig(t, e, map[string]any{"search": map[string]any{"default_k": 1}})
	if got := len(searchJSON(t, "--k", "10").Hits); got != base {
		t.Errorf("--k 10 must beat search.default_k=1: %d hits, want %d", got, base)
	}
}

func TestRRFKReachesTheFusion(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	def := searchJSON(t).Hits
	patchConfig(t, e, map[string]any{"search": map[string]any{"rrf_k": 1}})
	tuned := searchJSON(t).Hits
	if len(def) == 0 || len(tuned) == 0 || !(tuned[0].Score > 5*def[0].Score) {
		t.Errorf("rrf_k=1 must raise the fused scores: default %+v tuned %+v", def, tuned)
	}
}

// search is data, so an untrusted repo file keeps it (its paths are dropped:
// TestUntrustedRepoFileCannotMoveTheDB).
func TestUntrustedRepoFileKeepsSearch(t *testing.T) {
	e := setup(t, "")
	writeRepoFile(t, e.root, map[string]any{"search": map[string]any{"default_k": 1}})
	mustOK(t, "index", e.root, "--quiet")
	if got := len(searchJSON(t).Hits); got != 1 {
		t.Errorf("search.default_k from an untrusted repo file: %d hits", got)
	}
}
