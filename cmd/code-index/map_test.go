package main

import (
	"encoding/json"
	"fmt"
	"github.com/wamra/code-index/internal/store"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// twoSubsystems is two groups of functions in dirs a and b that call each other
// inside the group, one call from a to b, three functions nobody calls in dir c
// and a property that is not code.
func twoSubsystems() ([]mapSym, []mapEdge) {
	var syms []mapSym
	var edges []mapEdge
	id := int64(0)
	group := func(dir string, n int) []int64 {
		var ids []int64
		for i := 0; i < n; i++ {
			id++
			syms = append(syms, mapSym{ID: id, Qualified: fmt.Sprintf("%s%d", dir, i), Kind: "function", Path: dir + "/f.go", Line: i*3 + 1})
			ids = append(ids, id)
		}
		for i := range ids {
			for j := range ids {
				if i != j {
					edges = append(edges, mapEdge{ids[i], ids[j]})
				}
			}
		}
		return ids
	}
	a := group("a", 5)
	b := group("b", 4)
	edges = append(edges, mapEdge{a[0], b[0]})
	for i := 0; i < 3; i++ {
		id++
		syms = append(syms, mapSym{ID: id, Qualified: fmt.Sprintf("lonely%d", i), Kind: "function", Path: "c/x.go", Line: i + 1})
	}
	id++
	syms = append(syms, mapSym{ID: id, Qualified: "Prop", Kind: "property", Path: "c/x.go", Line: 40})
	return syms, edges
}

func TestBuildMap(t *testing.T) {
	syms, edges := twoSubsystems()
	// input order must not matter, and duplicate and self edges are ignored
	rev := append([]mapSym(nil), syms...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	redges := append([]mapEdge(nil), edges...)
	for i, j := 0, len(redges)-1; i < j; i, j = i+1, j-1 {
		redges[i], redges[j] = redges[j], redges[i]
	}
	redges = append(redges, edges[0], mapEdge{1, 1}, mapEdge{999, 1})
	r := buildMap(syms, edges, 1, 0)
	if r2 := buildMap(rev, redges, 1, 0); !reflect.DeepEqual(r, r2) {
		t.Errorf("result depends on the input order:\n%+v\n%+v", r, r2)
	}
	if r.Symbols != 13 || r.LinkedSymbols != 9 || r.Edges != 5*4+4*3+1 || r.ClusterTotal != 2 || r.DirectoryTotal != 1 {
		t.Fatalf("totals: %+v", r)
	}
	if len(r.Communities) != 2 {
		t.Fatalf("communities: %+v", r.Communities)
	}
	c1, c2 := r.Communities[0], r.Communities[1]
	if c1.ID != "C1" || c1.Size != 5 || c1.Directory != "a" || c2.ID != "C2" || c2.Size != 4 || c2.Directory != "b" {
		t.Errorf("clusters: %+v / %+v", c1, c2)
	}
	if c1.Central != "a0" || c1.Label != "a (a0)" || len(c1.Top) != 5 || c1.Top[0].Qualified != "a0" || c1.Top[0].Out != 5 || c1.Top[0].In != 4 {
		t.Errorf("C1 description: %+v", c1)
	}
	if len(c1.Files) != 1 || c1.Files[0] != (mapFileOut{"a/f.go", 5}) || c1.FileCount != 1 {
		t.Errorf("C1 files: %+v", c1.Files)
	}
	if len(c1.Links) != 1 || c1.Links[0].To != "C2" || c1.Links[0].Calls != 1 || c1.Links[0].CalledBy != 0 ||
		len(c2.Links) != 1 || c2.Links[0].To != "C1" || c2.Links[0].Calls != 0 || c2.Links[0].CalledBy != 1 {
		t.Errorf("links: %+v / %+v", c1.Links, c2.Links)
	}
	if len(r.DirectoryGroups) != 1 || r.DirectoryGroups[0].ID != "D1" || r.DirectoryGroups[0].Label != "c" || r.DirectoryGroups[0].Size != 3 {
		t.Errorf("directory groups: %+v", r.DirectoryGroups)
	}
	if len(r.Hubs) != 9 || r.Hubs[0].Qualified != "a0" || r.Hubs[0].Community != "C1" {
		t.Errorf("hubs: %+v", r.Hubs)
	}
	// --limit
	l := buildMap(syms, edges, 1, 1)
	if len(l.Communities) != 1 || len(l.Hubs) != 1 || l.ClusterTotal != 2 {
		t.Errorf("limit 1: %+v", l)
	}
	// a coarser resolution cannot give more communities than a finer one
	if lo, hi := buildMap(syms, edges, 0.01, 0), buildMap(syms, edges, 8, 0); lo.ClusterTotal > hi.ClusterTotal {
		t.Errorf("resolution: %d communities at 0.01, %d at 8", lo.ClusterTotal, hi.ClusterTotal)
	}
}

func TestBuildMapDegenerate(t *testing.T) {
	r := buildMap(nil, nil, 1, 10)
	if r.Symbols != 0 || r.ClusterTotal != 0 || r.DirectoryTotal != 0 || r.Communities == nil || r.Hubs == nil {
		t.Errorf("empty: %+v", r)
	}
	// one symbol, no edges: a directory group, no cluster
	r = buildMap([]mapSym{{ID: 1, Qualified: "main", Kind: "function", Path: "main.go", Line: 1}}, nil, 1, 10)
	if r.ClusterTotal != 0 || len(r.DirectoryGroups) != 1 || r.DirectoryGroups[0].Label != "(root)" {
		t.Errorf("single: %+v", r)
	}
	// only edges to unknown symbols
	r = buildMap([]mapSym{{ID: 1, Qualified: "a", Kind: "function", Path: "a.go", Line: 1}}, []mapEdge{{1, 2}}, 1, 10)
	if r.Edges != 0 || r.ClusterTotal != 0 {
		t.Errorf("dangling edge: %+v", r)
	}
}

// TestBuildMapLargeIsFast: 40000 symbols and 160000 call pairs in a few seconds
// (normally well under one); the limit is generous so a slow machine does not flake.
func TestBuildMapLargeIsFast(t *testing.T) {
	if testing.Short() {
		t.Skip("timing test")
	}
	const n = 40000
	syms := make([]mapSym, n)
	var edges []mapEdge
	for i := range syms {
		syms[i] = mapSym{ID: int64(i + 1), Qualified: fmt.Sprintf("f%d", i), Kind: "function", Path: fmt.Sprintf("pkg%d/f%d.go", i/200, i/20), Line: i%20*5 + 1}
		block := i / 100 * 100
		for j := 1; j <= 3; j++ {
			edges = append(edges, mapEdge{int64(i + 1), int64(block + (i*7+j*13)%100 + 1)})
		}
		edges = append(edges, mapEdge{int64(i + 1), int64((i*31+17)%n + 1)})
	}
	start := time.Now()
	r := buildMap(syms, edges, 1, 10)
	d := time.Since(start)
	if d > 30*time.Second {
		t.Errorf("buildMap on %d symbols / %d edges took %v", n, len(edges), d)
	}
	if r.ClusterTotal < 50 || len(r.Communities) != 10 || len(r.Hubs) != 10 {
		t.Errorf("implausible result: %d communities, %d listed", r.ClusterTotal, len(r.Communities))
	}
	t.Logf("%d symbols, %d edges: %d communities in %v", n, len(edges), r.ClusterTotal, d)
}

func TestMapCommand(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")

	out := mustOK(t, "map")
	for _, w := range []string{
		"map: 7 symbols, 4 with call edges, 4 call pairs; 1 communities, 1 directory groups",
		"C1  (root) (",
		"[4 symbols, 1 files]",
		"files: cycle.ps1 (4)",
		"D1  (root)  [3 symbols, 3 files]",
		"hubs (most connected symbols):",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("map output lacks %q:\n%s", w, out)
		}
	}
	// Gamma is called twice and calls once: the top hub
	if !strings.Contains(out, "  Gamma  function  cycle.ps1:7  in 2, out 1  [C1]\n") {
		t.Errorf("hubs:\n%s", out)
	}

	var j mapReport
	if err := json.Unmarshal([]byte(mustOK(t, "map", "--json", "--limit", "1")), &j); err != nil {
		t.Fatal(err)
	}
	if j.Symbols != 7 || j.Edges != 4 || j.ClusterTotal != 1 || len(j.Communities) != 1 || len(j.Hubs) != 1 || j.Hubs[0].Qualified != "Gamma" ||
		j.Communities[0].Size != 4 || len(j.DirectoryGroups) != 1 || j.DirectoryGroups[0].Size != 3 || j.Resolution != 1 {
		t.Errorf("json: %+v", j)
	}
	if err := json.Unmarshal([]byte(mustOK(t, "map", "--json", "--resolution", "2.5")), &j); err != nil || j.Resolution != 2.5 {
		t.Errorf("resolution: %v %+v", err, j)
	}

	// --report: default path inside .index, printed on stdout
	out = mustOK(t, "map", "--report")
	want := filepath.Join(e.root, ".index", "MAP.md")
	if strings.TrimSpace(out) != want {
		t.Fatalf("report path %q, want %q", out, want)
	}
	b, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	md := string(b)
	for _, w := range []string{"# Subsystem map", "## Hubs", "| `Gamma` | function | `cycle.ps1:7` | 2 | 1 | C1 |", "### C1 ", "Files: cycle.ps1 (4)", "## Symbols without call edges, by directory"} {
		if !strings.Contains(md, w) {
			t.Errorf("report lacks %q:\n%s", w, md)
		}
	}
	// an explicit file, both spellings
	for _, args := range [][]string{{"--report", filepath.Join(e.root, "out", "m.md")}, {"--report=" + filepath.Join(e.root, "out", "m.md")}} {
		os.RemoveAll(filepath.Join(e.root, "out"))
		if got := strings.TrimSpace(mustOK(t, append([]string{"map"}, args...)...)); got != filepath.Join(e.root, "out", "m.md") {
			t.Errorf("%v printed %q", args, got)
		}
		if _, err := os.Stat(filepath.Join(e.root, "out", "m.md")); err != nil {
			t.Errorf("%v wrote nothing: %v", args, err)
		}
	}
	// same index, same report
	mustOK(t, "map", "--report")
	if b2, _ := os.ReadFile(want); string(b2) != md {
		t.Error("the report is not reproducible")
	}

	// usage errors
	for _, args := range [][]string{
		{"map", "extra"},
		{"map", "--limit", "-1"},
		{"map", "--resolution", "0"},
		{"map", "--resolution", "-1"},
		{"map", "--report", "--json"},
		{"map", "--report=a.md", "b.md"},
	} {
		if code, _, errw := cli(t, args...); code != 2 || !strings.Contains(errw, "usage") {
			t.Errorf("%v: %d %q", args, code, errw)
		}
	}
}

func TestMapWithoutEdges(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet", "--no-edges")
	code, out, errw := cli(t, "map")
	if code != 0 || !strings.Contains(errw, "no call edges") || !strings.Contains(out, "0 communities, 1 directory groups") || !strings.Contains(out, "D1  (root)  [") {
		t.Errorf("map on an index without edges: %d %q %q", code, out, errw)
	}
}

func TestMapStatesEdgesAndExact(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	st, err := store.Open(filepath.Join(e.root, ".index", "code.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE edges SET provenance='inferred' WHERE kind='calls'
		AND src_symbol_id=(SELECT id FROM symbols WHERE name='Delta')`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	all := mustOK(t, "map")
	if !strings.Contains(all, "4 call pairs") {
		t.Errorf("default map uses every call edge:\n%s", all)
	}
	ex := mustOK(t, "map", "--exact")
	if !strings.Contains(ex, "3 call pairs") || !strings.Contains(ex, "exact") {
		t.Errorf("--exact map:\n%s", ex)
	}
	var j mapReport
	if err := json.Unmarshal([]byte(mustOK(t, "map", "--json", "--exact")), &j); err != nil || !j.ExactOnly || j.Edges != 3 {
		t.Errorf("json --exact: %v %+v", err, j)
	}
	j = mapReport{}
	if err := json.Unmarshal([]byte(mustOK(t, "map", "--json")), &j); err != nil || j.ExactOnly || j.Edges != 4 {
		t.Errorf("json: %v %+v", err, j)
	}
	mustOK(t, "map", "--report", "--exact")
	b, _ := os.ReadFile(filepath.Join(e.root, ".index", "MAP.md"))
	if !strings.Contains(string(b), "exact") {
		t.Errorf("report does not say exact:\n%s", b)
	}
}
