package main

import (
	"encoding/json"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/search"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type searchDoc struct {
	Hits    []search.Hit       `json:"hits"`
	Route   string             `json:"route"`
	Explain *search.ExplainDoc `json:"explain"`
}

func parseSearch(t *testing.T, out string) searchDoc {
	t.Helper()
	var d searchDoc
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	return d
}

func metricsSize(e env) int64 {
	fi, err := os.Stat(filepath.Join(filepath.Dir(e.dbPath), "code-metrics.jsonl"))
	if err != nil {
		return 0
	}
	return fi.Size()
}

func stageIDs(d *search.ExplainDoc) []string {
	var ids []string
	for _, s := range d.Stages {
		ids = append(ids, s.ID)
	}
	return ids
}

func TestSearchExplainWithEmbedder(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := setup(t, srv.URL)
	mustOK(t, "index", e.root, "--embed", "--quiet")
	const q = "function that returns a widget by name"

	plain := mustOK(t, "search", q, "--json", "--k", "3")
	if strings.Contains(plain, `"explain"`) || strings.Contains(plain, `"key"`) {
		t.Fatalf("plain output carries explain data:\n%s", plain)
	}
	before := metricsSize(e)
	if before == 0 {
		t.Fatal("a plain search did not write the statistics log: the test cannot tell")
	}
	out := mustOK(t, "search", q, "--json", "--k", "3", "--explain")
	if metricsSize(e) != before {
		t.Error("an explained search wrote to the statistics log")
	}
	if again := mustOK(t, "search", q, "--json", "--k", "3"); again != plain {
		t.Error("plain output changed after an explained search")
	}

	// the hits and the route are the plain ones; only the key is added
	p, x := parseSearch(t, plain), parseSearch(t, out)
	if p.Route != x.Route || len(p.Hits) != len(x.Hits) || len(p.Hits) == 0 {
		t.Fatalf("route %q vs %q, %d vs %d hits", p.Route, x.Route, len(p.Hits), len(x.Hits))
	}
	for i := range x.Hits {
		if x.Hits[i].Key == "" {
			t.Errorf("hit %d has no key", i)
		}
		x.Hits[i].Key = ""
	}
	if !reflect.DeepEqual(p.Hits, x.Hits) {
		t.Errorf("hits differ:\nplain   %+v\nexplain %+v", p.Hits, x.Hits)
	}

	d := x.Explain
	if d == nil || d.Schema != "search-explain/1" || d.Mode != "auto" || d.Route != p.Route || d.Reason == "" {
		t.Fatalf("explain header: %+v", d)
	}
	if d.Embed == nil || !d.Embed.OK || d.Embed.Dims != 64 || d.Embed.Model != "ollama|fake|64" {
		t.Errorf("embed: %+v", d.Embed)
	}
	if d.Normalized == nil || !*d.Normalized {
		t.Errorf("normalized: %v", d.Normalized)
	}
	ids := strings.Join(stageIDs(d), ",")
	if !strings.HasPrefix(ids, "route,embed,leg:vector") || !strings.HasSuffix(ids, "fuse,hydrate") {
		t.Errorf("stages %s", ids)
	}
	stageSet := map[string]bool{}
	for _, s := range d.Stages {
		stageSet[s.ID] = true
		if s.Label == "" {
			t.Errorf("stage %s has no label", s.ID)
		}
	}
	for _, edge := range d.Edges {
		if !stageSet[edge[0]] || !stageSet[edge[1]] {
			t.Errorf("edge %v names a stage that does not exist", edge)
		}
	}
	var vec *search.ExplainLeg
	for i := range d.Legs {
		if d.Legs[i].ID == "vector" {
			vec = &d.Legs[i]
		}
	}
	if vec == nil || vec.Metric != "l2" || vec.HigherIsBetter || vec.Scanned == 0 || vec.Candidates == 0 {
		t.Errorf("vector leg: %+v", vec)
	}
	// the explain hits are the top-level hits, by key and order
	if len(d.Hits) != len(x.Hits) {
		t.Fatalf("%d explain hits for %d hits", len(d.Hits), len(x.Hits))
	}
	for i, h := range d.Hits {
		if h.Key != parseSearch(t, out).Hits[i].Key || h.Rank != i+1 {
			t.Errorf("hit %d: %+v", i, h)
		}
		if len(h.Legs) == 0 {
			t.Errorf("hit %d has no leg", i)
		}
		if lh, ok := h.Legs["vector"]; ok && (lh.Cosine == nil || lh.Rank < 1) {
			t.Errorf("hit %d vector leg: %+v", i, h.Legs)
		}
	}
	if lh := d.Hits[0].Legs["vector"]; lh.Cosine == nil || lh.Rank != 1 {
		t.Errorf("top hit vector leg: %+v", d.Hits[0].Legs)
	}
	if len(d.Candidates) < len(d.Hits) || len(d.Candidates) > 200 {
		t.Errorf("%d candidates", len(d.Candidates))
	}
	if d.Cosine == nil || len(d.Cosine.Keys) == 0 || len(d.Cosine.Query) != len(d.Cosine.Keys) || len(d.Cosine.Matrix) != len(d.Cosine.Keys) {
		t.Fatalf("cosine: %+v", d.Cosine)
	}
	if d.Cosine.Matrix[0][0] < 0.999 {
		t.Errorf("a vector is not like itself: %v", d.Cosine.Matrix[0][0])
	}
	if d.Terms != nil || len(d.QueryXY) != 0 || d.Hits[0].XY != nil {
		t.Errorf("terms or xy without being asked for or a basis: %+v %v", d.Terms, d.QueryXY)
	}

	// the projection is placed once `vectors` made its basis
	mustOK(t, "vectors", "--json")
	x2 := parseSearch(t, mustOK(t, "search", q, "--json", "--k", "3", "--explain", "--explain-terms")).Explain
	if len(x2.QueryXY) != 2 || len(x2.Hits[0].XY) != 2 {
		t.Errorf("xy: query %v hit %v", x2.QueryXY, x2.Hits[0].XY)
	}
	if x2.Terms == nil || len(x2.Terms.Terms) == 0 || len(x2.Terms.Matrix) != len(x2.Terms.Terms) || len(x2.Terms.Matrix[0]) != len(x2.Cosine.Keys) {
		t.Errorf("terms: %+v", x2.Terms)
	}
}

func TestSearchExplainWithoutEmbedder(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	before := metricsSize(e)
	out := mustOK(t, "search", "Get-Widget", "--json", "--explain")
	if metricsSize(e) != before {
		t.Error("an explained search wrote to the statistics log")
	}
	d := parseSearch(t, out).Explain
	if d == nil || d.Route != "name" || !strings.Contains(d.Reason, "identifier-shaped") {
		t.Fatalf("explain: %+v", d)
	}
	if d.Embed != nil || d.Cosine != nil || d.Normalized != nil || d.QueryXY != nil || d.Terms != nil {
		t.Errorf("vector facts without embeddings: %+v", d)
	}
	if got := strings.Join(stageIDs(d), ","); got != "route,leg:name,fuse,hydrate" {
		t.Errorf("stages %s", got)
	}
	if len(d.Legs) != 1 || d.Legs[0].ID != "name" || len(d.Hits) == 0 || d.Hits[0].Legs["name"].Rank != 1 {
		t.Errorf("legs %+v hits %+v", d.Legs, d.Hits)
	}
	// text hits get a key of their own
	body := parseSearch(t, mustOK(t, "search", "widget", "--kind", "text", "--json", "--explain"))
	if body.Explain == nil || len(body.Hits) == 0 || !strings.Contains(body.Hits[0].Key, ":") || body.Explain.Hits[0].Key != body.Hits[0].Key {
		t.Errorf("text hit keys: %+v", body.Hits)
	}
	if code, _, errw := cli(t, "search", "x", "--explain"); code != 2 || !strings.Contains(errw, "--json") {
		t.Errorf("--explain without --json: %d %q", code, errw)
	}
	if code, _, errw := cli(t, "search", "x", "--json", "--explain-terms"); code != 2 || !strings.Contains(errw, "--explain") {
		t.Errorf("--explain-terms alone: %d %q", code, errw)
	}
}
