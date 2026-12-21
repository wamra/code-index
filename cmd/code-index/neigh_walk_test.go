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
	paths  map[string]string // a node's file, when it is not the default
}

func newFakeGraph() *fakeGraph {
	return &fakeGraph{calls: map[string]map[string]int{}, unres: map[string]int{}, leaves: map[string]bool{}, paths: map[string]string{}}
}

func (g *fakeGraph) call(from, to string, sites int) {
	if g.calls[from] == nil {
		g.calls[from] = map[string]int{}
	}
	g.calls[from][to] = sites
}

func (g *fakeGraph) node(k string) gNode {
	p := "p/" + strings.ToLower(k) + ".go"
	if o, ok := g.paths[k]; ok {
		p = o
	}
	return gNode{Key: k, Kind: "function", Name: k, Path: p, Line: 1, Leaf: g.leaves[k]}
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

func fakeRun(g *fakeGraph, dir string, depth int) *graphRun {
	res, _ := walkGraph(g, g.node("Root"), dir, depth, 25)
	return &graphRun{Target: res.Nodes[0].gNode, Dir: dir, Depth: depth, Cap: 25, Level: "symbol", Res: res}
}

func TestBudgetKeepsNearLevelsWholeThenFillsTheNextOneAndSaysWhatIsLeft(t *testing.T) {
	g := bigFake(6, 6)
	run := fakeRun(g, "out", 2)
	full := run.text(1 << 20)
	if !strings.Contains(full, "Leaf05_05") || strings.Contains(full, "budget") {
		t.Fatalf("an unlimited budget must not cut anything:\n%s", full)
	}
	fit := run.text(len(full) - 1)
	if len(fit) > len(full)-1 {
		t.Fatalf("output %d chars over a budget of %d", len(fit), len(full)-1)
	}
	if !strings.Contains(fit, "Mid05") || strings.Count(fit, "Leaf") != 35 {
		t.Errorf("the nearer level stays whole and all but one leaf fit:\n%s", fit)
	}
	first := strings.SplitN(fit, "\n", 2)[0]
	if !strings.Contains(first, "budget") || !strings.Contains(first, "left out depth 2: 1 of 36 nodes, 1 of 36 edges") || !strings.Contains(first, "| 42 nodes, 41 edges") {
		t.Errorf("header does not say what was left out: %s", first)
	}
	// a budget below the whole first level fills depth 1 only, and says so for both levels
	small := run.text(420)
	h := strings.SplitN(small, "\n", 2)[0]
	if len(small) > 420 || strings.Contains(small, "Leaf") || !strings.Contains(h, "depth 1: ") || !strings.Contains(h, "depth 2: 36 of 36 nodes, 36 of 36 edges") {
		t.Errorf("budget 420 (%d chars):\n%s", len(small), small)
	}
}

func TestBudgetFillsTheNextLevelByEdgeSitesThenName(t *testing.T) {
	g := newFakeGraph()
	g.call("Root", "M", 1)
	g.call("M", "Zed", 4)
	g.call("M", "Alpha", 1)
	g.call("M", "Beta", 1)
	g.call("M", "Gamma", 9)
	run := fakeRun(g, "out", 2)
	full := run.text(1 << 20)
	var shownAt = map[string]int{}
	for b := 150; b <= len(full); b++ {
		out := run.text(b)
		for _, n := range []string{"Gamma", "Zed", "Alpha", "Beta"} {
			if _, ok := shownAt[n]; !ok && strings.Contains(out, "function "+n+" ") {
				shownAt[n] = b
			}
		}
	}
	if !(shownAt["Gamma"] < shownAt["Zed"] && shownAt["Zed"] < shownAt["Alpha"] && shownAt["Alpha"] < shownAt["Beta"]) {
		t.Errorf("fill order by smallest budget that shows each node: %v", shownAt)
	}
}

func TestBudgetAccountingIsExactAndMonotonic(t *testing.T) {
	for _, dir := range []string{"out", "in"} {
		g := bigFake(8, 4)
		if dir == "in" { // the same shape, walked from the leaves' side
			g = newFakeGraph()
			for i := 0; i < 8; i++ {
				m := fmt.Sprintf("Mid%02d", i)
				g.call(m, "Root", 1+i%3)
				for j := 0; j < 4; j++ {
					g.call(fmt.Sprintf("Leaf%02d_%02d", i, j), m, 1+j)
				}
			}
		}
		run := fakeRun(g, dir, 2)
		full := run.text(1 << 20)
		prevNodes, prevEdges := 0, 0
		for budget := 200; budget <= len(full)+3; budget++ {
			out := run.text(budget)
			lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
			if budget >= 200 && len(lines) > 2 && len(out) > budget {
				t.Fatalf("%s budget %d: %d chars", dir, budget, len(out))
			}
			ids := map[string]bool{}
			nodes, edges := 0, 0
			for _, l := range lines[1:] {
				f := strings.Fields(l)
				switch {
				case strings.HasPrefix(l, "note: "):
				case len(f) > 2 && f[1] == "->":
					edges++
					if !ids[f[0]] || !ids[f[2]] {
						t.Fatalf("%s budget %d: edge %q printed before both ends", dir, budget, l)
					}
				case len(f) > 2 && f[1] == "function":
					nodes++
					ids[f[0]] = true
				default:
					t.Fatalf("%s budget %d: odd line %q", dir, budget, l)
				}
			}
			if !strings.Contains(lines[0], fmt.Sprintf("| %d nodes, %d edges", nodes, edges)) {
				t.Fatalf("%s budget %d: header counts differ from the lines (%d nodes, %d edges): %s", dir, budget, nodes, edges, lines[0])
			}
			if nodes < prevNodes || edges < prevEdges {
				t.Fatalf("%s budget %d: %d nodes, %d edges after %d, %d at a smaller budget", dir, budget, nodes, edges, prevNodes, prevEdges)
			}
			prevNodes, prevEdges = nodes, edges
		}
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

// nameList is the node names in walk order, root first.
func nameList(r *walkResult) string {
	var n []string
	for _, x := range r.Nodes {
		n = append(n, x.Name)
	}
	return strings.Join(n, " ")
}

func TestWalkCapPrefersProductionSymbolsAndCountsTheTestsItCut(t *testing.T) {
	g := newFakeGraph()
	for _, c := range []string{"CallerA", "CallerB", "CallerC"} {
		g.call(c, "T", 1)
	}
	for _, c := range []string{"TestOne", "TestTwo", "TestThree"} {
		g.call(c, "T", 5) // more sites than the production callers
		g.paths[c] = "p/x_test.go"
	}
	notTest := func(n gNode) bool { return !isTestPath(n.Path) }
	res, _ := walkGraph(g, g.node("T"), "in", 1, 3, notTest)
	if got := names(res); got != "n1=T n2=CallerA n3=CallerB n4=CallerC" {
		t.Errorf("nodes = %s; want the production callers first although the tests have more sites", got)
	}
	if n := res.Nodes[0]; n.MoreIn != 3 || n.MoreInTests != 3 || res.CutTests != 3 || res.Cut != 3 {
		t.Errorf("more in %d (%d tests), cut %d (%d tests); want 3 (3 tests), 3 (3 tests)", n.MoreIn, n.MoreInTests, res.Cut, res.CutTests)
	}
	if got := res.Nodes[0].text(true); !strings.Contains(got, "+3 more in (3 tests)") {
		t.Errorf("node line: %s", got)
	}
	if got := res.Nodes[0].text(false); strings.Contains(got, "tests") {
		t.Errorf("with --tests the note stays as before: %s", got)
	}
	// production first, then sites, name, path
	res, _ = walkGraph(g, g.node("T"), "in", 1, 4, notTest)
	if got := names(res); got != "n1=T n2=CallerA n3=CallerB n4=CallerC n5=TestOne" {
		t.Errorf("nodes = %s", got)
	}
	if n := res.Nodes[0]; n.MoreIn != 2 || n.MoreInTests != 2 {
		t.Errorf("more in %d (%d tests)", n.MoreIn, n.MoreInTests)
	}
}
