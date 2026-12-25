package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

// depsTree is three packages that call each other in a ring (pa -> pb -> pc -> pa, pa calls pb twice)
// and three that only exist to be imported (qa, qb, qc).
func depsTree(t *testing.T, e env) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(e.root, "*"))
	for _, f := range files {
		os.RemoveAll(f)
	}
	for p, body := range map[string]string{
		"pa/a.ps1":       "function A {\n  B\n  B\n}\n",
		"pb/b.ps1":       "function B {\n  C\n}\n",
		"pc/c.ps1":       "function C {\n  A\n}\n",
		"qa/a.ps1":       "function QA {\n}\n",
		"qb/b.ps1":       "function QB {\n}\n",
		"qc/c.ps1":       "function QC {\n}\n",
		"ta/a.ps1":       "function TA {\n}\n",
		"tb/b.ps1":       "function TB {\n}\n",
		"tb/b.Tests.ps1": "function TestB {\n}\n",
		"qc/c.Tests.ps1": "function TestC {\n}\n",
	} {
		full := filepath.Join(e.root, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// addImports writes import rows the way a provider does: source tool, exact, src and dst NULL,
// dst_name the target, reason external for a module outside the workspace.
func addImports(t *testing.T, e env, rows ...[4]string) {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, r := range rows {
		var reason any
		if r[3] == "external" {
			reason = "external"
		}
		res, err := st.DB().Exec(`INSERT INTO edges(src_symbol_id, dst_symbol_id, dst_name, kind, file_id, line, col, source, confidence, reason, provenance)
			SELECT NULL, NULL, ?, 'imports', id, ?, 0, 'tool', 'exact', ?, 'exact' FROM files WHERE path=?`, r[1], 2, reason, r[0])
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Fatalf("no file %s", r[0])
		}
	}
}

// importRows: pa imports pb as a Go-like package directory, pb imports pc's file; qa -> qb -> qc -> qa by file;
// numpy and fmt are outside the workspace.
var importRows = [][4]string{
	{"pa/a.ps1", "pb", "", ""},
	{"pb/b.ps1", "pc/c.ps1", "", ""},
	{"qa/a.ps1", "qb/b.ps1", "", ""},
	{"qb/b.ps1", "qc/c.ps1", "", ""},
	{"qc/c.ps1", "qa/a.ps1", "", ""},
	{"qa/a.ps1", "numpy", "", "external"},
	{"qb/b.ps1", "numpy", "", "external"},
	{"qb/b.ps1", "fmt", "", "external"},
}

func indexedDeps(t *testing.T) env {
	t.Helper()
	e := setupOpts(t, "", "refs,callhier")
	depsTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	return e
}

func TestDepsRollsUpMixedKindsAndSaysWhichProducedEachDependency(t *testing.T) {
	e := indexedDeps(t)
	addImports(t, e, importRows...)
	out := mustOK(t, "deps", "pa", "--dir", "out", "--depth", "1")
	// pa calls pb twice and imports it once: one dependency, both kinds, with their counts
	for _, want := range []string{"deps pa (package) dir=out depth=1 level=package kinds=imports,calls,implements,extends", "n1 package pa d0", "n2 package pb d1", "n1 -> n2 imports x1, calls x2 pa/a.ps1:"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	only := mustOK(t, "deps", "pa", "--dir", "out", "--depth", "1", "--kinds", "imports")
	if !strings.Contains(only, "n1 -> n2 imports x1 ") || strings.Contains(only, "calls x") {
		t.Errorf("--kinds imports:\n%s", only)
	}
	// who depends on pb: pa, by both kinds
	in := mustOK(t, "deps", "pb", "--dir", "in", "--depth", "1")
	if !strings.Contains(in, "n2 -> n1 imports x1, calls x2") {
		t.Errorf("--dir in:\n%s", in)
	}
	// file level: the importing file, and the directory target as a node of its own
	f := mustOK(t, "deps", "pa/a.ps1", "--level", "file", "--dir", "out", "--depth", "1")
	if !strings.Contains(f, "file pa/a.ps1") || !strings.Contains(f, "package pb") || !strings.Contains(f, "imports x1") {
		t.Errorf("--level file:\n%s", f)
	}
}

func TestDepsExternalModulesAreListedApart(t *testing.T) {
	e := indexedDeps(t)
	addImports(t, e, importRows...)
	plain := mustOK(t, "deps", "qb", "--dir", "out", "--depth", "1")
	if strings.Contains(plain, "numpy") || strings.Contains(plain, "external") {
		t.Errorf("externals must not show without --external:\n%s", plain)
	}
	out := mustOK(t, "deps", "qb", "--dir", "out", "--depth", "1", "--external")
	if !strings.Contains(out, "external n1 qb: numpy x1, fmt x1") && !strings.Contains(out, "external n1 qb: fmt x1, numpy x1") {
		t.Errorf("--external:\n%s", out)
	}
	var j struct {
		Schema   string `json:"schema"`
		External []struct {
			Node, Name string
			Count      int
		} `json:"external"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "deps", "qb", "--dir", "out", "--depth", "1", "--external", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	if j.Schema != "code-deps/1" || len(j.External) != 2 {
		t.Errorf("json %+v", j)
	}
}

func TestDepsCyclesFindsAThreePackageCycleOnTheChosenKinds(t *testing.T) {
	e := indexedDeps(t)
	addImports(t, e, importRows...)
	// the calls ring pa -> pb -> pc -> pa
	calls := mustOK(t, "deps", ".", "--cycles", "--kinds", "calls")
	if !strings.Contains(calls, "1 cycle(s)") || !strings.Contains(calls, "cycle 1: 3 packages: pa, pb, pc") ||
		!strings.Contains(calls, "pa -> pb calls x2") || !strings.Contains(calls, "pc -> pa calls x1") {
		t.Errorf("calls cycles:\n%s", calls)
	}
	// the imports ring qa -> qb -> qc -> qa
	imps := mustOK(t, "deps", ".", "--cycles", "--kinds", "imports")
	if !strings.Contains(imps, "1 cycle(s)") || !strings.Contains(imps, "cycle 1: 3 packages: qa, qb, qc") || !strings.Contains(imps, "qc -> qa imports x1") {
		t.Errorf("imports cycles:\n%s", imps)
	}
	// both kinds: both rings, and pa's import of pb joins the first
	all := mustOK(t, "deps", ".", "--cycles")
	if !strings.Contains(all, "2 cycle(s)") {
		t.Errorf("all kinds:\n%s", all)
	}
	// a scope under which neither ring is complete
	if out := mustOK(t, "deps", "qa", "--cycles", "--kinds", "imports"); !strings.Contains(out, "0 cycle(s)") {
		t.Errorf("scope qa:\n%s", out)
	}
	var j struct {
		Schema string `json:"schema"`
		Cycles []struct {
			Members []string
			Path    []string
		} `json:"cycles"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "deps", ".", "--cycles", "--kinds", "imports", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	if j.Schema != "code-deps/1" || len(j.Cycles) != 1 || strings.Join(j.Cycles[0].Path, ">") != "qa>qb>qc>qa" {
		t.Errorf("json %+v", j)
	}
}

func TestDepsUsageAndBudget(t *testing.T) {
	e := indexedDeps(t)
	addImports(t, e, importRows...)
	for _, args := range [][]string{
		{"deps"}, {"deps", "pa", "--kinds", "nope"}, {"deps", "pa", "--level", "symbol"}, {"deps", "pa", "--dir", "up"}, {"deps", "pa", "--budget", "10"}, {"deps", "pa", "--depth", "0"},
	} {
		if code, _, errw := cli(t, args...); code != 2 || !strings.Contains(errw, "usage") {
			t.Errorf("%v: %d %q", args, code, errw)
		}
	}
	if code, _, errw := cli(t, "deps", "does/not/exist"); code == 0 || !strings.Contains(errw, "no symbol matches") {
		t.Errorf("unknown target: %d %q", code, errw)
	}
	out := mustOK(t, "deps", "pa", "--depth", "3", "--budget", "200")
	if len(out) > 200 && !strings.Contains(out, "budget 200") {
		t.Errorf("a budget that cuts must say so:\n%s", out)
	}
}

// What the call graph answers must not change when import rows exist: every query of the call
// graph, byte for byte, before and after.
func TestImportRowsDoNotChangeAnyCallAnswer(t *testing.T) {
	e := indexedDeps(t)
	answers := func() map[string]string {
		got := map[string]string{}
		for _, args := range [][]string{
			{"callers", "B"}, {"callers", "A", "--json"}, {"callees", "A"}, {"callees", "pa/a.ps1"}, {"impact", "B"}, {"impact", "C", "--json", "--depth", "5"},
			{"path", "A", "C"}, {"map"}, {"map", "--json"},
			{"graph", "A"}, {"graph", "A", "--json"}, {"graph", "B", "--kinds", "calls"}, {"graph", "pa/a.ps1", "--level", "file"}, {"graph", "pa", "--level", "package"},
			{"graph", "pb", "--level", "package", "--json"}, {"graph", "C", "--tests"}, {"graph", "A", "--exact"},
		} {
			code, out, errw := cli(t, args...)
			got[strings.Join(args, " ")] = strings.Join([]string{string(rune('0' + code)), out, errw}, "|")
		}
		return got
	}
	// stats and status keep their numbers: the lines of the imports are the only difference
	without := func(s string) string { // drops the imports line and its indented detail lines
		var keep []string
		skip := false
		for _, l := range strings.Split(s, "\n") {
			switch {
			case strings.HasPrefix(l, "imports:"):
				skip = true
			case skip && strings.HasPrefix(l, " "):
			default:
				skip = false
				keep = append(keep, l)
			}
		}
		return strings.Join(keep, "\n")
	}
	before := answers()
	statsBefore := mustOK(t, "stats")
	if strings.Contains(statsBefore, "imports") {
		t.Fatalf("stats before:\n%s", statsBefore)
	}
	statusBefore := mustOK(t, "status")
	briefBefore := mustOK(t, "stats", "--brief")
	addImports(t, e, importRows...)
	after := answers()
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s changed:\nbefore: %q\nafter:  %q", k, v, after[k])
		}
	}
	stats := mustOK(t, "stats")
	if !strings.Contains(stats, "imports:     8 (external 3)") || !strings.Contains(stats, "by lang:   powershell 8") {
		t.Errorf("stats lack the imports:\n%s", stats)
	}
	if without(stats) != without(statsBefore) {
		t.Errorf("stats changed beyond the import lines:\n%s\nwas\n%s", stats, statsBefore)
	}
	if status := mustOK(t, "status"); status != statusBefore {
		t.Errorf("status changed:\n%s\nwas\n%s", status, statusBefore)
	}
	brief := mustOK(t, "stats", "--brief")
	if !strings.Contains(brief, "imports:    8 import edge(s) (3 external)") || without(brief) != without(briefBefore) {
		t.Errorf("stats --brief:\n%s\nwas\n%s", brief, briefBefore)
	}
	if sj := mustOK(t, "status", "--json"); !strings.Contains(sj, `"import_edges": 8`) || !strings.Contains(sj, `"import_external": 3`) {
		t.Errorf("status --json lacks the import counts:\n%s", sj)
	}
}

func TestGraphAtFileAndPackageLevelAcceptsImportsAndKeepsItsDefault(t *testing.T) {
	e := indexedDeps(t)
	addImports(t, e, importRows...)
	def := mustOK(t, "graph", "pa", "--level", "package", "--dir", "out")
	if !strings.Contains(def, "dependencies are from call edges only (kinds: calls); imports are not included") || strings.Contains(def, "imports x") {
		t.Errorf("the default must stay a call graph:\n%s", def)
	}
	out := mustOK(t, "graph", "pa", "--level", "package", "--dir", "out", "--kinds", "imports,calls")
	if !strings.Contains(out, "kinds=imports,calls") || !strings.Contains(out, "imports+calls x2") || strings.Contains(out, "imports are not included") {
		t.Errorf("--kinds imports,calls:\n%s", out)
	}
	if code, _, errw := cli(t, "graph", "A", "--kinds", "imports"); code != 2 || !strings.Contains(errw, "usage") {
		t.Errorf("imports at symbol level: %d %q", code, errw)
	}
}

func TestImpactKindsAddImportersAndKeepTheDefault(t *testing.T) {
	e := indexedDeps(t)
	addImports(t, e, importRows...)
	// pa/a.ps1 imports the package pb; pb/b.ps1 imports pc/c.ps1
	def := mustOK(t, "impact", "B")
	withKinds := mustOK(t, "impact", "B", "--kinds", "calls")
	if def != withKinds {
		t.Errorf("--kinds calls must be the default:\n%s\nvs\n%s", def, withKinds)
	}
	out := mustOK(t, "impact", "C", "--kinds", "imports", "--depth", "3")
	// C lives in pc/c.ps1; pb/b.ps1 imports it, nothing imports pb/b.ps1 as a file, but pa/a.ps1 imports the package pb
	for _, want := range []string{"d1  pb/b.ps1:3", "pb/b.ps1 -> pc/c.ps1", "d2  pa/a.ps1:3", "pa/a.ps1 -> pb"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	var j struct {
		Kinds []string `json:"kinds"`
		Edges []struct {
			Kind  string
			Depth int
		} `json:"edges"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "impact", "C", "--kinds", "calls,imports", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	if strings.Join(j.Kinds, ",") != "calls,imports" || len(j.Edges) < 3 {
		t.Errorf("json %+v", j)
	}
	if strings.Contains(mustOK(t, "impact", "C", "--json"), `"kinds"`) {
		t.Error("the default JSON must not gain a kinds key")
	}
	if code, _, errw := cli(t, "impact", "C", "--kinds", "nope"); code != 2 || !strings.Contains(errw, "usage") {
		t.Errorf("bad kinds: %d %q", code, errw)
	}
}

// Edges written by test files are not build edges: a cycle that exists only through them is
// left out by default and shown, marked, with --tests.
func TestDepsCyclesLeaveOutCyclesThatExistOnlyThroughTestFiles(t *testing.T) {
	e := indexedDeps(t)
	addImports(t, e, importRows...)
	addImports(t, e,
		[4]string{"ta/a.ps1", "tb/b.ps1", "", ""},       // ta -> tb from a source file
		[4]string{"tb/b.Tests.ps1", "ta/a.ps1", "", ""}, // tb -> ta from a test file only
		[4]string{"qc/c.Tests.ps1", "qa/a.ps1", "", ""}, // qc -> qa also from a test file: still a source edge
	)
	def := mustOK(t, "deps", ".", "--cycles", "--kinds", "imports")
	if !strings.Contains(def, "1 cycle(s)") || !strings.Contains(def, "cycle 1: 3 packages: qa, qb, qc") || strings.Contains(def, "ta") && strings.Contains(def, "cycle 2") {
		t.Errorf("default:\n%s", def)
	}
	if strings.Contains(def, "[through tests]") || !strings.Contains(def, "1 cycle(s) exist only through test files and are left out; --tests lists them") {
		t.Errorf("default left-out line:\n%s", def)
	}
	with := mustOK(t, "deps", ".", "--cycles", "--kinds", "imports", "--tests")
	if !strings.Contains(with, "2 cycle(s)") || !strings.Contains(with, "cycle 1: 3 packages: qa, qb, qc\n") ||
		!strings.Contains(with, "cycle 2: 2 packages: ta, tb [through tests]") || strings.Contains(with, "more cycle(s)") {
		t.Errorf("--tests:\n%s", with)
	}
	var j struct {
		Schema          string `json:"schema"`
		TestOnlyLeftOut int    `json:"test_only_cycles_left_out"`
		Cycles          []struct {
			Members      []string
			ThroughTests bool `json:"through_tests"`
		} `json:"cycles"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "deps", ".", "--cycles", "--kinds", "imports", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	if j.Schema != "code-deps/1" || len(j.Cycles) != 1 || j.Cycles[0].ThroughTests || j.TestOnlyLeftOut != 1 {
		t.Errorf("json default %+v", j)
	}
	j.Cycles, j.TestOnlyLeftOut = nil, 0
	if err := json.Unmarshal([]byte(mustOK(t, "deps", ".", "--cycles", "--kinds", "imports", "--tests", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	if len(j.Cycles) != 2 || j.Cycles[0].ThroughTests || !j.Cycles[1].ThroughTests || j.TestOnlyLeftOut != 0 {
		t.Errorf("json --tests %+v", j)
	}
	// plain deps: the edge is tagged when only test files make it
	var d struct {
		Edges []struct {
			From, To string
			TestOnly bool `json:"test_only"`
		} `json:"edges"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "deps", "tb", "--dir", "out", "--depth", "1", "--kinds", "imports", "--json")), &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Edges) != 1 || !d.Edges[0].TestOnly {
		t.Errorf("deps json %+v", d)
	}
}
