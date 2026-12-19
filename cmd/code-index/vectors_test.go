package main

import (
	"encoding/json"
	"github.com/wamra/code-index/internal/embedtest"
	"os"
	"path/filepath"
	"testing"
)

func TestVectorsExport(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := setup(t, srv.URL)
	mustOK(t, "index", e.root, "--embed", "--quiet")

	var d vectorsDoc
	out := mustOK(t, "vectors", "--json")
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatal(err)
	}
	if d.Schema != "vectors/1" || d.Model != "ollama|fake|64" || d.Dims != 64 || d.Method != "pca" || d.OutDims != 2 || len(d.Var) != 2 {
		t.Fatalf("header: %+v", d)
	}
	if d.Total == 0 || d.Count != d.Total || len(d.Points) != d.Count || len(d.Groups) == 0 || len(d.Kinds) == 0 {
		t.Fatalf("counts: total %d count %d points %d", d.Total, d.Count, len(d.Points))
	}
	for _, p := range d.Points {
		if p.Key == "" || len(p.V) != 2 || p.T == "" || len([]rune(p.T)) > 80 || p.G >= len(d.Groups) || p.K >= len(d.Kinds) {
			t.Fatalf("point %+v", p)
		}
	}
	if again := mustOK(t, "vectors", "--json"); again != out {
		t.Error("two runs on the same index differ")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(e.dbPath), "vectors-basis.json")); err != nil {
		t.Errorf("no basis cache: %v", err)
	}

	// a limit gives an evenly spread sample of that size; --dims widens the points
	var s vectorsDoc
	json.Unmarshal([]byte(mustOK(t, "vectors", "--json", "--limit", "5", "--dims", "3")), &s)
	if s.Count != 5 || s.Total != d.Total || s.OutDims != 3 || len(s.Points[0].V) != 3 {
		t.Errorf("sample: count %d total %d dims %d", s.Count, s.Total, s.OutDims)
	}
	// the keys are the ones search --explain reports
	x := parseSearch(t, mustOK(t, "search", "function that returns a widget by name", "--json", "--explain", "--k", "3"))
	keys := map[string]bool{}
	for _, p := range d.Points {
		keys[p.Key] = true
	}
	for _, h := range x.Explain.Hits {
		if h.Legs["vector"].Cosine != nil && !keys[h.Key] {
			t.Errorf("hit key %q is not a point of the map", h.Key)
		}
	}
	for _, bad := range [][]string{{"--limit", "0"}, {"--limit", "200001"}, {"--dims", "0"}, {"--dims", "33"}} {
		if code, _, _ := cli(t, append([]string{"vectors", "--json"}, bad...)...); code != 2 {
			t.Errorf("vectors %v exit %d", bad, code)
		}
	}
}

func TestVectorsWithoutEmbeddings(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	var d vectorsDoc
	if err := json.Unmarshal([]byte(mustOK(t, "vectors", "--json")), &d); err != nil {
		t.Fatal(err)
	}
	if d.Total != 0 || d.Count != 0 || len(d.Points) != 0 || d.Schema != "vectors/1" {
		t.Errorf("%+v", d)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(e.dbPath), "vectors-basis.json")); err == nil {
		t.Error("a basis was cached for an index without vectors")
	}
}

func TestVectorsBasisIsStable(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := setup(t, srv.URL)
	mustOK(t, "index", e.root, "--embed", "--quiet")
	cache := filepath.Join(filepath.Dir(e.dbPath), "vectors-basis.json")
	read := func() []byte {
		b, err := os.ReadFile(cache)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var wide, narrow vectorsDoc
	json.Unmarshal([]byte(mustOK(t, "vectors", "--json", "--limit", "200000", "--dims", "32")), &wide)
	first := read()
	json.Unmarshal([]byte(mustOK(t, "vectors", "--json", "--limit", "7", "--dims", "2")), &narrow)
	if string(read()) != string(first) {
		t.Fatal("a different --limit or --dims rewrote the basis")
	}
	byKey := map[string][]float64{}
	for _, p := range wide.Points {
		byKey[p.Key] = p.V
	}
	for _, p := range narrow.Points {
		if v := byKey[p.Key]; v == nil || v[0] != p.V[0] || v[1] != p.V[1] {
			t.Fatalf("point %s: %v vs %v", p.Key, byKey[p.Key], p.V)
		}
	}

	// the cached count is what the 10% rule compares against: within 10% keeps the
	// basis, a far count refits it
	var b map[string]any
	json.Unmarshal(first, &b)
	total := int(b["total"].(float64))
	setTotal := func(n int) []byte {
		b["total"] = n
		raw, _ := json.Marshal(b)
		if err := os.WriteFile(cache, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if total < 9 {
		t.Fatalf("fixture too small for a 10%% window: %d vectors", total)
	}
	near := setTotal(total + 1)
	mustOK(t, "vectors", "--json")
	if string(read()) != string(near) {
		t.Error("a count within 10% refitted the basis")
	}
	setTotal(total * 2)
	mustOK(t, "vectors", "--json")
	if string(read()) != string(first) {
		t.Error("a count beyond 10% did not refit the basis")
	}
}
