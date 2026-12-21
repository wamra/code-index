package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The graph of graphTree (cycle.ps1: Alpha 1, Beta 4, Gamma 7, Delta 10, Lone 13):
// Alpha -> Beta -> Gamma -> Alpha, Delta -> Gamma, and the top level calls Alpha.
func TestGraphNeighbourhoodOfASymbol(t *testing.T) {
	givenGraphIndex(t)
	want := "graph Gamma (function cycle.ps1:7) dir=both depth=2 level=symbol | 5 nodes, 5 edges | changed since index: 0 files\n" +
		"n1 function Gamma cycle.ps1:7 d0\n" +
		"n2 function Beta cycle.ps1:4 d1\n" +
		"n3 function Delta cycle.ps1:10 d1\n" +
		"n4 function Alpha cycle.ps1:1 d1\n" +
		"n5 file cycle.ps1 d2\n" +
		"n1 -> n4 x1 cycle.ps1:8 [candidate exact]\n" +
		"n2 -> n1 x1 cycle.ps1:5 [candidate exact]\n" +
		"n3 -> n1 x1 cycle.ps1:11 [candidate exact]\n" +
		"n4 -> n2 x1 cycle.ps1:2 [candidate exact]\n" +
		"n5 -> n4 x1 cycle.ps1:15 [candidate exact]\n"
	if got := mustOK(t, "graph", "Gamma"); got != want {
		t.Errorf("graph Gamma:\n%s\nwant:\n%s", got, want)
	}
	// the same answer for the same question
	if a, b := mustOK(t, "graph", "Gamma"), mustOK(t, "graph", "Gamma"); a != b {
		t.Errorf("graph is not stable")
	}
	// one hop, callers only
	got := mustOK(t, "graph", "Gamma", "--dir", "in", "--depth", "1")
	if !strings.Contains(got, "dir=in depth=1 level=symbol | 3 nodes, 2 edges") || strings.Contains(got, "Alpha") {
		t.Errorf("graph Gamma --dir in --depth 1:\n%s", got)
	}
	// one hop, callees only
	got = mustOK(t, "graph", "Gamma", "--dir", "out", "--depth", "1")
	if !strings.Contains(got, "2 nodes, 1 edges") || !strings.Contains(got, "n1 -> n2 x1 cycle.ps1:8") {
		t.Errorf("graph Gamma --dir out --depth 1:\n%s", got)
	}
	// path:line resolves like callers, flags may follow the target
	if got := mustOK(t, "graph", "cycle.ps1:8", "--depth", "1"); !strings.HasPrefix(got, "graph Gamma (function") {
		t.Errorf("graph cycle.ps1:8:\n%s", got)
	}
}

func TestGraphSaysWhenFileLevelSitesChangeOnDisk(t *testing.T) {
	e := givenGraphIndex(t)
	f := filepath.Join(e.root, "cycle.ps1")
	b, _ := os.ReadFile(f)
	if err := os.WriteFile(f, append(b, []byte("# edited\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := mustOK(t, "graph", "Gamma"); !strings.Contains(got, "changed since index: 1 files") {
		t.Errorf("an edited file is not counted:\n%s", got)
	}
}

func TestGraphJSON(t *testing.T) {
	givenGraphIndex(t)
	var g struct {
		Schema string `json:"schema"`
		Target struct {
			ID   string `json:"id"`
			Name string `json:"qualified_name"`
		} `json:"target"`
		Dir, Level string
		Depth, Cap int
		Nodes      []struct {
			ID, Kind, Path string
			Depth, Line    int
		}
		Edges []struct {
			From, To, Provenance, Confidence string
			Sites, Line                      int
			Kinds                            []string
		}
		Notes      []string
		Truncation struct {
			Cut int `json:"neighbours_cut"`
		}
	}
	out := mustOK(t, "graph", "Gamma", "--json")
	if err := json.Unmarshal([]byte(out), &g); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if g.Schema != "code-graph/1" || g.Target.ID != "n1" || g.Target.Name != "Gamma" || g.Dir != "both" || g.Level != "symbol" || g.Depth != 2 || g.Cap != 25 {
		t.Errorf("json header: %+v", g)
	}
	if len(g.Nodes) != 5 || len(g.Edges) != 5 || g.Nodes[4].Kind != "file" || g.Edges[0].From != "n1" || g.Edges[0].To != "n4" || g.Edges[0].Sites != 1 || g.Edges[0].Kinds[0] != "calls" {
		t.Errorf("json body: %+v", g)
	}
	if g.Notes == nil {
		t.Errorf("notes must be an array")
	}
	// an unconnected symbol is an empty answer, not an error
	out = mustOK(t, "graph", "Lone", "--json")
	var empty struct {
		Nodes []any
		Edges []any
	}
	if err := json.Unmarshal([]byte(out), &empty); err != nil || len(empty.Nodes) != 1 || len(empty.Edges) != 0 || !strings.Contains(out, `"edges": []`) {
		t.Errorf("graph Lone --json: %v\n%s", err, out)
	}
}

func TestGraphCapAndDepthLimit(t *testing.T) {
	givenGraphIndex(t)
	got := mustOK(t, "graph", "Gamma", "--dir", "in", "--depth", "1", "--cap", "1")
	if !strings.Contains(got, "cap 1 cut 1 neighbours") || !strings.Contains(got, "n1 function Gamma cycle.ps1:7 d0 +1 more in\n") || !strings.Contains(got, "n2 function Beta") || strings.Contains(got, "Delta") {
		t.Errorf("--cap 1:\n%s", got)
	}
	if got := mustOK(t, "graph", "Gamma", "--depth", "99"); !strings.Contains(got, "depth=10 ") || !strings.Contains(got, "note: depth limited to 10") {
		t.Errorf("--depth 99 is not clamped and said:\n%s", got)
	}
}

func TestGraphTwinsAndEmpty(t *testing.T) {
	givenGraphIndex(t)
	// Beta and Delta each have one caller; no two share call sites
	if got := mustOK(t, "graph", "Gamma"); strings.Contains(got, "identical call sites") {
		t.Errorf("unexpected twin note:\n%s", got)
	}
	code, out, errw := cli(t, "graph", "Lone")
	if code != 0 || out != "" || !strings.Contains(errw, "no call edges around Lone found (the index has 5 call edge(s))") {
		t.Errorf("graph Lone: %d %q %q", code, out, errw)
	}
	code, out, errw = cli(t, "graph", "Lone", "--exact")
	if code != 0 || out != "" || !strings.Contains(errw, "no call edges around Lone found with --exact") {
		t.Errorf("graph Lone --exact: %d %q %q", code, out, errw)
	}
}

func TestGraphRefusesLikeCallers(t *testing.T) {
	givenGraphIndex(t)
	if code, out, errw := cli(t, "graph", "Nope"); code != 1 || out != "" || !strings.Contains(errw, `graph: no symbol matches "Nope"`) {
		t.Errorf("graph Nope: %d %q %q", code, out, errw)
	}
	code, out, errw := cli(t, "graph", "Dup")
	if code != 1 || out != "" || !strings.Contains(errw, `graph: "Dup" is ambiguous (2 candidates); pick one by qualified name or path:line`) || !strings.Contains(errw, "  function Dup  d1.ps1:1\n") {
		t.Errorf("graph Dup: %d %q %q", code, out, errw)
	}
	for _, args := range [][]string{
		{"graph"}, {"graph", "A", "B"}, {"graph", "Gamma", "--dir", "sideways"}, {"graph", "Gamma", "--depth", "0"},
		{"graph", "Gamma", "--cap", "0"}, {"graph", "Gamma", "--level", "module"}, {"graph", "Gamma", "--budget", "5"},
		{"graph", "Gamma", "--tests", "--dir", "out"}, {"graph", "Gamma", "--tests", "--level", "file"}, {"graph", "Gamma", "--bogus"},
	} {
		if code, out, errw := cli(t, args...); code != 2 || out != "" || !strings.Contains(errw, "graph: usage: graph TARGET") && !strings.Contains(errw, "flag provided but not defined") {
			t.Errorf("%v: %d %q %q; want exit 2 and the usage", args, code, out, errw)
		}
	}
}

// givenLayeredIndex indexes two directories: app/main.ps1 calls lib/util.ps1 twice
// (Run -> Helper, Run -> Other) and lib/util.ps1 calls itself (Helper -> Other).
func givenLayeredIndex(t *testing.T) env {
	t.Helper()
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	for _, p := range []string{"cycle.ps1", "d1.ps1", "d2.ps1"} {
		os.Remove(filepath.Join(e.root, p))
	}
	for p, body := range map[string]string{
		"app/main.ps1":           "function Run {\n  Helper\n  Other\n}\nRun\n",
		"lib/util.ps1":           "function Helper {\n  Other\n}\nfunction Other {\n}\n",
		"lib/Other.Tests.ps1":    "function Test-Other {\n  Other\n}\n",
		"app/Run.Tests.ps1":      "function Test-Run {\n  Run\n}\n",
		"app/deep/Run.Tests.ps1": "function Test-Deep {\n  Test-Run\n}\n",
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(e.root, p)), 0o755)
		os.WriteFile(filepath.Join(e.root, p), []byte(body), 0o644)
	}
	mustOK(t, "index", e.root, "--quiet")
	setProvenance(t, e, 0, "exact")
	return e
}

func TestGraphPackageAndFileLevelRollUpCallEdges(t *testing.T) {
	givenLayeredIndex(t)
	got := mustOK(t, "graph", "app", "--level", "package", "--dir", "out")
	if !strings.Contains(got, "level=package") || !strings.Contains(got, "dependencies are from call edges only (kinds: calls); imports are not included\n") {
		t.Errorf("package header:\n%s", got)
	}
	if !strings.Contains(got, "n1 package app d0\n") || !strings.Contains(got, "n2 package lib d1\n") || !strings.Contains(got, "n1 -> n2 x2 app/main.ps1:2 [candidate exact]\n") {
		t.Errorf("graph app --level package --dir out:\n%s", got)
	}
	if strings.Contains(got, "n2 -> n2") || strings.Count(got, " -> ") != 1 {
		t.Errorf("a self-edge (lib calling lib) must be dropped:\n%s", got)
	}
	// the other way round, from lib
	got = mustOK(t, "graph", "lib", "--level", "package", "--dir", "in", "--depth", "1")
	if !strings.Contains(got, "n2 -> n1 x2 app/main.ps1:2") {
		t.Errorf("graph lib --level package --dir in:\n%s", got)
	}
	// file level: a file path and a symbol both name a file
	got = mustOK(t, "graph", "lib/util.ps1", "--level", "file", "--dir", "in", "--depth", "1")
	if !strings.Contains(got, "n1 file lib/util.ps1 d0") || !strings.Contains(got, "app/main.ps1") || !strings.Contains(got, "x2") {
		t.Errorf("graph lib/util.ps1 --level file:\n%s", got)
	}
	if got2 := mustOK(t, "graph", "Helper", "--level", "file", "--dir", "in", "--depth", "1"); !strings.Contains(got2, "n1 file lib/util.ps1 d0") {
		t.Errorf("a symbol rolls up to its file:\n%s", got2)
	}
	// a directory at file level is refused with the way out
	if code, _, errw := cli(t, "graph", "lib", "--level", "file"); code != 1 || !strings.Contains(errw, "--level package") {
		t.Errorf("graph lib --level file: %d %q", code, errw)
	}
	// the JSON of a rolled-up graph names the kind of its edges
	var g struct {
		Level string
		Edges []struct{ Kinds []string }
		Notes []string
	}
	if err := json.Unmarshal([]byte(mustOK(t, "graph", "app", "--level", "package", "--json")), &g); err != nil || g.Level != "package" || len(g.Edges) == 0 || g.Edges[0].Kinds[0] != "calls" || len(g.Notes) == 0 {
		t.Errorf("package json: %v %+v", err, g)
	}
}

func TestGraphTestsListsTheTestSymbolsThatReachTheTarget(t *testing.T) {
	givenLayeredIndex(t)
	got := mustOK(t, "graph", "Other", "--tests", "--depth", "3")
	if !strings.HasPrefix(got, "graph tests of Other (function lib/util.ps1:4) dir=in depth=3 level=symbol | 3 tests | changed since index: 0 files\n") ||
		!strings.Contains(got, "function Test-Other lib/Other.Tests.ps1:1 d1\n") {
		t.Errorf("graph Other --tests:\n%s", got)
	}
	// Run is reached by Test-Run (one hop) and Test-Deep (two)
	got = mustOK(t, "graph", "Run", "--tests")
	if !strings.Contains(got, "2 tests") || !strings.Contains(got, "function Test-Run app/Run.Tests.ps1:1 d1\n") || !strings.Contains(got, "function Test-Deep app/deep/Run.Tests.ps1:1 d2\n") {
		t.Errorf("graph Run --tests:\n%s", got)
	}
	if got := mustOK(t, "graph", "Run", "--tests", "--depth", "1"); strings.Contains(got, "Test-Deep") {
		t.Errorf("--depth 1 reached two hops:\n%s", got)
	}
	code, out, errw := cli(t, "graph", "Test-Deep", "--tests")
	if code != 0 || out != "" || !strings.Contains(errw, "no tests reaching Test-Deep within depth 2 found") {
		t.Errorf("graph Test-Deep --tests: %d %q %q", code, out, errw)
	}
}

func TestGraphBudgetSaysWhatItDropped(t *testing.T) {
	givenLayeredIndex(t)
	full := mustOK(t, "graph", "Run", "--dir", "in", "--depth", "3", "--budget", "100000")
	if strings.Contains(full, "budget") {
		t.Fatalf("a budget that fits must not be mentioned:\n%s", full)
	}
	short := mustOK(t, "graph", "Run", "--dir", "in", "--depth", "3", "--budget", "320")
	if len(short) > 320 || !strings.Contains(strings.SplitN(short, "\n", 2)[0], "budget 320: left out depth 1") {
		t.Errorf("budget 320 (%d chars):\n%s", len(short), short)
	}
}

func TestGraphBudgetFillsPartlyAndJSONIgnoresIt(t *testing.T) {
	givenLayeredIndex(t)
	args := []string{"graph", "Run", "--dir", "in", "--depth", "3"}
	full := mustOK(t, append(args, "--budget", "100000")...)
	for budget := 200; budget <= len(full); budget++ {
		got := mustOK(t, append(args, "--budget", strconv.Itoa(budget))...)
		head := strings.SplitN(got, "\n", 2)[0]
		if len(got) > budget && strings.Count(got, "\n") > 2 {
			t.Fatalf("budget %d: %d chars\n%s", budget, len(got), got)
		}
		if (len(got) < len(full)) != strings.Contains(head, "left out") {
			t.Fatalf("budget %d: header %q does not match what was cut", budget, head)
		}
	}
	// a nearer node and its edge come before the whole next level: Test-Run fits, Test-Deep does not
	got := mustOK(t, append(args, "--budget", strconv.Itoa(len(full)-1))...)
	if !strings.Contains(got, "left out depth 2: 1 of 1 nodes, 1 of 1 edges") || strings.Contains(got, "Test-Deep") || !strings.Contains(got, "Test-Run") {
		t.Errorf("budget %d:\n%s", len(full)-1, got)
	}
	// JSON is never cut by the budget
	if a, b := mustOK(t, append(args, "--json", "--budget", "200")...), mustOK(t, append(args, "--json")...); a != b || strings.Contains(a, "left out") {
		t.Errorf("--json depends on --budget")
	}
}

func TestGraphCapCutsTestsLastAndCountsThem(t *testing.T) {
	givenLayeredIndex(t)
	got := mustOK(t, "graph", "Other", "--dir", "in", "--depth", "1", "--cap", "2")
	if !strings.Contains(got, "+1 more in (1 tests)") || strings.Contains(got, "Test-Other") || !strings.Contains(got, "cap 2 cut 1 neighbours") {
		t.Errorf("--cap 2 keeps the production callers and counts the cut test:\n%s", got)
	}
	// with --tests the tests are kept, and the note stays as before
	got = mustOK(t, "graph", "Other", "--tests", "--cap", "1")
	if strings.Contains(got, "tests)") && strings.Contains(got, "more in") {
		t.Errorf("--tests changes the cap note:\n%s", got)
	}
	var j struct {
		Nodes []struct {
			Name        string `json:"qualified_name"`
			MoreIn      int    `json:"more_in"`
			MoreInTests int    `json:"more_in_tests"`
		}
		Truncated struct {
			ByCap         bool `json:"by_cap"`
			NeighboursCut int  `json:"neighbours_cut"`
			TestsCut      int  `json:"tests_cut"`
			NodesWithMore int  `json:"nodes_with_more"`
			Budget        bool `json:"budget"`
		}
	}
	out := mustOK(t, "graph", "Other", "--dir", "in", "--depth", "1", "--cap", "2", "--json", "--budget", "200")
	if err := json.Unmarshal([]byte(out), &j); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if j.Nodes[0].MoreIn != 1 || j.Nodes[0].MoreInTests != 1 || !j.Truncated.ByCap || j.Truncated.NeighboursCut != 1 || j.Truncated.TestsCut != 1 || j.Truncated.NodesWithMore != 1 || j.Truncated.Budget {
		t.Errorf("json truncation: %+v\n%s", j, out)
	}
	out = mustOK(t, "graph", "Other", "--json")
	if strings.Contains(out, `"by_cap": true`) || !strings.Contains(out, `"truncated"`) {
		t.Errorf("an uncut walk must say so:\n%s", out)
	}
}
