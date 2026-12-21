package main

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

// fakeGraph is an in-memory gSource: calls[from][to] is the number of call sites.
type fakeGraph struct {
	calls  map[string]map[string]int
	unres  map[string]int
	leaves map[string]bool
}

func newFakeGraph() *fakeGraph {
	return &fakeGraph{calls: map[string]map[string]int{}, unres: map[string]int{}, leaves: map[string]bool{}}
}

func (g *fakeGraph) call(from, to string, sites int) {
	if g.calls[from] == nil {
		g.calls[from] = map[string]int{}
	}
	g.calls[from][to] = sites
}

func (g *fakeGraph) node(k string) gNode {
	return gNode{Key: k, Kind: "function", Name: k, Path: "p/" + strings.ToLower(k) + ".go", Line: 1, Leaf: g.leaves[k]}
}

func (g *fakeGraph) Neighbours(key, dir string) ([]gNbr, int, error) {
	var out []gNbr
	if dir == "out" {
		for to, n := range g.calls[key] {
			out = append(out, gNbr{g.node(to), gEdge{From: key, To: to, Sites: n, Path: "p/" + strings.ToLower(key) + ".go", Line: 2, Confidence: "exact", Provenance: "exact"}})
		}
		return out, g.unres[key], nil
	}
	for from, m := range g.calls {
		if n, ok := m[key]; ok {
			out = append(out, gNbr{g.node(from), gEdge{From: from, To: key, Sites: n, Path: "p/" + strings.ToLower(from) + ".go", Line: 2, Confidence: "exact", Provenance: "exact"}})
		}
	}
	return out, 0, nil
}

func names(r *walkResult) string {
	var n []string
	for _, x := range r.Nodes {
		n = append(n, x.ID+"="+x.Name)
	}
	return strings.Join(n, " ")
}

func TestWalkCapKeepsTheMostCalledAndSaysWhatItCut(t *testing.T) {
	g := newFakeGraph()
	g.call("R", "A", 5)
	g.call("R", "C", 3)
	g.call("R", "B", 3)
	g.call("R", "D", 1)
	g.call("D", "Deep", 1)
	res, err := walkGraph(g, g.node("R"), "out", 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(res); got != "n1=R n2=A n3=B" {
		t.Errorf("nodes = %s; want the two most called, ties by name", got)
	}
	if res.Nodes[0].MoreOut != 2 || res.Nodes[0].MoreIn != 0 || res.Cut != 2 {
		t.Errorf("root more out %d more in %d cut %d; want 2, 0, 2", res.Nodes[0].MoreOut, res.Nodes[0].MoreIn, res.Cut)
	}
	// a node that was cut is not expanded, so Deep is never reached
	for _, n := range res.Nodes {
		if n.Name == "Deep" {
			t.Errorf("a cut neighbour was expanded")
		}
	}
}

func TestWalkExpandsEachNodeOnceAndStopsAtTheDepth(t *testing.T) {
	g := newFakeGraph()
	g.call("A", "B", 1)
	g.call("B", "C", 1)
	g.call("C", "A", 1) // a cycle
	g.call("C", "D", 1)
	res, err := walkGraph(g, g.node("A"), "both", 2, 25)
	if err != nil {
		t.Fatal(err)
	}
	// in: C (depth 1); out: B (depth 1); then C expands out to D and B expands in to A (known)
	if got := names(res); got != "n1=A n2=C n3=B n4=D" {
		t.Errorf("nodes = %s", got)
	}
	if len(res.Edges) != 4 { // C->A, A->B, B->C, C->D, each once
		t.Errorf("%d edges, want 4: %+v", len(res.Edges), res.Edges)
	}
	d := map[string]int{}
	for _, n := range res.Nodes {
		d[n.Name] = n.Depth
	}
	if d["A"] != 0 || d["B"] != 1 || d["C"] != 1 || d["D"] != 2 {
		t.Errorf("depths %v", d)
	}
}

func TestWalkCountsUnresolvedCallsAndNeverExpandsLeaves(t *testing.T) {
	g := newFakeGraph()
	g.call("A", "B", 1)
	g.call("B", "C", 1)
	g.unres["A"] = 4
	g.leaves["B"] = true
	res, _ := walkGraph(g, g.node("A"), "out", 3, 25)
	if res.Nodes[0].Unresolved != 4 {
		t.Errorf("unresolved = %d, want 4", res.Nodes[0].Unresolved)
	}
	if got := names(res); got != "n1=A n2=B" {
		t.Errorf("a leaf was expanded: %s", got)
	}
}

func TestEdgeAggKeepsTheBestProvenanceAndFlagsDisagreement(t *testing.T) {
	var a edgeAgg
	a.add("a.go", 3, "candidate", "unknown")
	a.add("a.go", 9, "exact", "exact")
	a.add("b.go", 1, "candidate", "inferred")
	if a.Sites != 3 || a.Path != "a.go" || a.Line != 3 {
		t.Errorf("sites/example = %d %s:%d; want 3 sites, the first one", a.Sites, a.Path, a.Line)
	}
	if a.Provenance != "exact" || a.Confidence != "exact" || !a.Mixed {
		t.Errorf("best = %s %s mixed=%v; want exact exact true", a.Confidence, a.Provenance, a.Mixed)
	}
	var b edgeAgg
	b.add("a.go", 3, "candidate", "exact")
	b.add("a.go", 4, "candidate", "exact")
	if b.Mixed {
		t.Errorf("sites agree but the edge is flagged mixed")
	}
}

func TestIsTestPath(t *testing.T) {
	for p, want := range map[string]bool{
		"pkg/a_test.go": true, "tests/test_a.py": true, "x/a_test.py": true, "web/a.test.ts": true, "a.test.js": true, "a.test.mjs": true,
		"a.spec.ts": true, "src/a.spec.js": true, "Widgets.Tests.ps1": true,
		"a.go": false, "test.go": false, "contest.py": false, "a.ts": false, "tests/helper.go": false, "a.tests.ps1": false,
	} {
		if got := isTestPath(p); got != want {
			t.Errorf("isTestPath(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestTwinNotesStateOnlyIdenticalCallSites(t *testing.T) {
	nodes := []*walkNode{
		{ID: "n1", gNode: gNode{Key: "s1", Name: "Run", Path: "a.go"}},
		{ID: "n2", gNode: gNode{Key: "s2", Name: "Impl.Run", Path: "b.go"}},
		{ID: "n3", gNode: gNode{Key: "s3", Name: "Other.Run", Path: "c.go"}},
		{ID: "n4", gNode: gNode{Key: "s4", Name: "Alone", Path: "d.go"}},
		{ID: "n5", gNode: gNode{Key: "s5", Name: "Nobody", Path: "e.go"}},
	}
	sites := map[string][]string{
		"s1": {"x.go:3:5", "x.go:9:1"}, "s2": {"x.go:9:1", "x.go:3:5"}, "s3": {"x.go:3:5", "x.go:9:1"},
		"s4": {"x.go:3:5"},
	}
	got := twinNotes(nodes, func(k string) []string { return sites[k] })
	want := []string{"Run, Impl.Run and Other.Run have identical call sites"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("notes = %q, want %q", got, want)
	}
	sites["s3"] = []string{"x.go:7:7"}
	got = twinNotes(nodes, func(k string) []string { return sites[k] })
	if fmt.Sprint(got) != fmt.Sprint([]string{"Run and Impl.Run have identical call sites"}) {
		t.Errorf("two nodes: %q", got)
	}
}

// bigFake is a root with a fan of callees that each have callees.
func bigFake(fan, sub int) *fakeGraph {
	g := newFakeGraph()
	for i := 0; i < fan; i++ {
		a := fmt.Sprintf("Mid%02d", i)
		g.call("Root", a, 1+i%3)
		for j := 0; j < sub; j++ {
			g.call(a, fmt.Sprintf("Leaf%02d_%02d", i, j), 1)
		}
	}
	return g
}

func TestBudgetDropsTheDeepestLevelFirstAndSaysSo(t *testing.T) {
	g := bigFake(6, 6)
	res, _ := walkGraph(g, g.node("Root"), "out", 2, 25)
	run := graphRun{Target: res.Nodes[0].gNode, Dir: "out", Depth: 2, Cap: 25, Level: "symbol", Res: res}
	full := run.text(1 << 20)
	if !strings.Contains(full, "Leaf05_05") || strings.Contains(full, "budget") {
		t.Fatalf("an unlimited budget must not cut anything:\n%s", full)
	}
	fit := run.text(len(full) - 1)
	if len(fit) > len(full)-1 {
		t.Fatalf("output %d chars over a budget of %d", len(fit), len(full)-1)
	}
	if strings.Contains(fit, "Leaf") || !strings.Contains(fit, "Mid05") {
		t.Errorf("the deepest level must go first and the next stay:\n%s", fit)
	}
	first := strings.SplitN(fit, "\n", 2)[0]
	if !strings.Contains(first, "budget") || !strings.Contains(first, "dropped depth 2") || !strings.Contains(first, "36 nodes") || !strings.Contains(first, "36 edges") {
		t.Errorf("header does not say what was dropped: %s", first)
	}
}

func TestBudgetNeverEmitsAPartialLine(t *testing.T) {
	g := bigFake(8, 4)
	res, _ := walkGraph(g, g.node("Root"), "out", 2, 25)
	run := graphRun{Target: res.Nodes[0].gNode, Dir: "out", Depth: 2, Cap: 25, Level: "symbol", Res: res}
	full := run.text(1 << 20)
	for budget := 250; budget < len(full); budget += 37 {
		out := run.text(budget)
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		if len(lines) > 1 && len(out) > budget {
			t.Fatalf("budget %d: %d chars", budget, len(out))
		}
		if !strings.HasSuffix(out, "\n") {
			t.Fatalf("budget %d: output does not end with a newline", budget)
		}
		// every non-header line is a whole node or edge line
		for _, l := range lines[1:] {
			ok := strings.HasPrefix(l, "n") && (strings.Contains(l, " -> ") && strings.Contains(l, " x") || strings.Contains(l, " function ")) || strings.HasPrefix(l, "note: ")
			if !ok {
				t.Fatalf("budget %d: odd line %q", budget, l)
			}
		}
	}
	// a budget no output can meet still yields the header and the root, whole
	out := run.text(10)
	if lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n"); len(lines) != 2 || !strings.HasPrefix(lines[1], "n1 function Root") {
		t.Errorf("tiny budget: %q", out)
	}
	_ = sort.Strings
}

func TestWalkPreferKeepsTheAcceptedNodesWhenTheCapCuts(t *testing.T) {
	g := newFakeGraph()
	g.call("A", "T", 1) // T is the only one a --tests walk wants; its file is p/t.go
	g.call("B", "T", 5)
	g.call("C", "T", 5)
	res, _ := walkGraph(g, g.node("T"), "in", 1, 2, func(n gNode) bool { return n.Name == "A" })
	if got := names(res); got != "n1=T n2=A n3=B" {
		t.Errorf("nodes = %s; want the preferred A first, then the most called", got)
	}
}
