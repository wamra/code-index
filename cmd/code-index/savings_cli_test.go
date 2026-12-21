package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/metrics"
)

// ledger reads the events of the index's statistics log.
func ledger(t *testing.T, e env) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(e.dbPath), metrics.FileName))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var evs []map[string]any
	for _, l := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		if len(l) == 0 {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal(l, &ev); err != nil {
			t.Fatalf("bad log line %q: %v", l, err)
		}
		evs = append(evs, ev)
	}
	return evs
}

func num(ev map[string]any, k string) int64 {
	f, _ := ev[k].(float64)
	return int64(f)
}

func sizeOf(t *testing.T, e env, rels ...string) []int64 {
	t.Helper()
	var out []int64
	for _, r := range rels {
		st, err := os.Stat(filepath.Join(e.root, r))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, st.Size())
	}
	return out
}

// lastSaving runs the command, then checks that exactly one savings-bearing
// event was added to the log and returns it with the command's stdout.
func lastSaving(t *testing.T, e env, args ...string) (map[string]any, string) {
	t.Helper()
	before := len(ledger(t, e))
	out := mustOK(t, args...)
	evs := ledger(t, e)
	if len(evs) != before+1 {
		t.Fatalf("code-index %s: want one new log line, got %d", strings.Join(args, " "), len(evs)-before)
	}
	ev := evs[len(evs)-1]
	if num(ev, "rv") != metrics.RuleVersion {
		t.Fatalf("code-index %s: the event carries no rule version: %v", strings.Join(args, " "), ev)
	}
	if num(ev, "out_b") != int64(len(out)) {
		t.Fatalf("code-index %s: out_b %d, stdout %d bytes", strings.Join(args, " "), num(ev, "out_b"), len(out))
	}
	if ev["by"] != "agent" {
		t.Fatalf("code-index %s: by = %v", strings.Join(args, " "), ev["by"])
	}
	return ev, out
}

func wantBase(t *testing.T, ev map[string]any, greps int, sizes []int64) {
	t.Helper()
	b, c := metrics.Baseline(greps, sizes)
	if num(ev, "base_b") != b || num(ev, "base_c") != int64(c) {
		t.Fatalf("baseline: got base_b %d base_c %d, want %d %d (greps %d, sizes %v): %v", num(ev, "base_b"), num(ev, "base_c"), b, c, greps, sizes, ev)
	}
}

func TestSavingsSearchShowChunks(t *testing.T) {
	e := setup(t, "")
	t.Setenv("CODE_INDEX_CALLER", "agent")
	mustOK(t, "index", e.root, "--quiet")

	// hits of a search, in order: the distinct files behind them
	var res struct {
		Hits []struct {
			Path string `json:"path"`
		} `json:"hits"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "search", "Get-Widget", "--json")), &res); err != nil || len(res.Hits) == 0 {
		t.Fatalf("hits: %v %v", res, err)
	}
	var files []string
	seen := map[string]bool{}
	for _, h := range res.Hits {
		if !seen[h.Path] {
			seen[h.Path] = true
			files = append(files, h.Path)
		}
	}
	for _, args := range [][]string{{"search", "Get-Widget"}, {"search", "Get-Widget", "--json"}} {
		ev, _ := lastSaving(t, e, args...)
		if ev["e"] != "search" {
			t.Fatalf("event: %v", ev)
		}
		wantBase(t, ev, 1, sizeOf(t, e, files...))
	}

	// nothing found: the greps would have run and returned nothing
	ev, _ := lastSaving(t, e, "search", "nosuchtokenanywhere", "--mode", "fts")
	if num(ev, "n") != 0 || num(ev, "base_b") != 0 || num(ev, "base_c") != 1 {
		t.Fatalf("zero-hit search: %v", ev)
	}

	for _, args := range [][]string{{"show", "Get-Widget"}, {"show", "Get-Widget", "--source", "--json"}, {"chunks", "Get-Widget"}, {"chunks", "Get-Widget", "--json"}} {
		ev, _ := lastSaving(t, e, args...)
		if ev["e"] != "open" || num(ev, "base_b") != 0 || num(ev, "base_c") != 0 {
			t.Fatalf("%v: %v", args, ev)
		}
	}
}

func TestSavingsGraphCommands(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	t.Setenv("CODE_INDEX_CALLER", "agent")
	mustOK(t, "index", e.root, "--quiet")
	cycle := sizeOf(t, e, "cycle.ps1")

	cases := []struct {
		args  []string
		op    string
		greps int
		files bool // the answer names cycle.ps1
	}{
		{[]string{"callers", "Gamma"}, "callers", 1, true},
		{[]string{"callers", "Gamma", "--json"}, "callers", 1, true},
		{[]string{"callees", "Beta"}, "callees", 1, true},
		{[]string{"callees", "Beta", "--json"}, "callees", 1, true},
		{[]string{"impact", "Gamma"}, "impact", 3, true},
		{[]string{"impact", "Gamma", "--depth", "1", "--json"}, "impact", 1, true},
		{[]string{"path", "Alpha", "Gamma"}, "path", 2, true},
		{[]string{"path", "Alpha", "Gamma", "--json"}, "path", 2, true},
		{[]string{"graph", "Beta", "--dir", "out", "--depth", "3"}, "graph", 2, true},
		{[]string{"graph", "Beta", "--dir", "out", "--depth", "3", "--json"}, "graph", 2, true},
	}
	for _, c := range cases {
		ev, _ := lastSaving(t, e, c.args...)
		if ev["e"] != "call" || ev["op"] != c.op {
			t.Fatalf("%v: %v", c.args, ev)
		}
		wantBase(t, ev, c.greps, cycle)
	}

	// an answer with no results: no files, the greps still counted
	ev, out := lastSaving(t, e, "callers", "Delta")
	if out != "" || num(ev, "n") != 0 || num(ev, "base_b") != 0 || num(ev, "base_c") != 1 {
		t.Fatalf("empty callers: %q %v", out, ev)
	}

	// a graph with no neighbours at file level (all calls stay in one file): nothing found
	ev, _ = lastSaving(t, e, "graph", "Beta", "--dir", "out", "--level", "file")
	if num(ev, "n") != 0 || num(ev, "base_b") != 0 || num(ev, "base_c") != 1 {
		t.Fatalf("empty file-level graph: %v", ev)
	}

	// package level rolls up to directories: the files come from the call sites
	ev, _ = lastSaving(t, e, "graph", "Gamma", "--level", "package", "--json")
	if ev["op"] != "graph" {
		t.Fatalf("package graph: %v", ev)
	}
}

func TestSavingsImpactDiff(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	t.Setenv("CODE_INDEX_CALLER", "agent")
	gitC(t, e.root, "init", "-q")
	mustOK(t, "index", e.root, "--quiet")
	gitC(t, e.root, "add", "-A")
	gitC(t, e.root, "commit", "-q", "-m", "base")
	replaceInFile(t, filepath.Join(e.root, "cycle.ps1"), "function Gamma {\n  Alpha\n", "function Gamma {\n  Alpha # edited\n")
	mustOK(t, "index", e.root, "--quiet")
	for _, args := range [][]string{{"impact", "--diff"}, {"impact", "--diff", "--json"}} {
		ev, _ := lastSaving(t, e, args...)
		if ev["op"] != "impact" || num(ev, "n") == 0 {
			t.Fatalf("%v: %v", args, ev)
		}
		wantBase(t, ev, 3, sizeOf(t, e, "cycle.ps1"))
	}
}

func TestSavingsStatusBlock(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	t.Setenv("CODE_INDEX_CALLER", "agent")
	mustOK(t, "index", e.root, "--quiet")

	// no savings-bearing event yet: no block
	if strings.Contains(mustOK(t, "status", "--json"), `"savings"`) {
		t.Fatal("savings block without a savings-bearing event")
	}
	mustOK(t, "search", "Gamma", "--mode", "fts")
	mustOK(t, "callers", "Gamma")
	mustOK(t, "show", "Gamma")

	savings := func() (json.RawMessage, metrics.SavingsStats) {
		var doc struct {
			Indexes []struct {
				Savings json.RawMessage      `json:"savings"`
				Search  *metrics.SearchStats `json:"search"`
			} `json:"indexes"`
		}
		if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc); err != nil {
			t.Fatal(err)
		}
		var s metrics.SavingsStats
		if err := json.Unmarshal(doc.Indexes[0].Savings, &s); err != nil {
			t.Fatalf("savings block: %v", err)
		}
		// the existing search statistics count searches only
		if sr := doc.Indexes[0].Search; sr == nil || sr.Searches != 1 || sr.Opens != 1 {
			t.Fatalf("search statistics: %+v", sr)
		}
		return doc.Indexes[0].Savings, s
	}
	raw1, s := savings()
	raw2, _ := savings()
	if !bytes.Equal(raw1, raw2) {
		t.Fatalf("two reads differ:\n%s\n%s", raw1, raw2)
	}
	if s.Rule != metrics.RuleVersion || s.Params != metrics.CurrentParams() || s.Since == "" || s.Last == "" {
		t.Fatalf("block header: %+v", s)
	}
	kinds := map[string]int64{}
	for _, r := range s.Rows {
		if r.By != "agent" || r.Rule != metrics.RuleVersion {
			t.Fatalf("row: %+v", r)
		}
		kinds[r.Kind+"/"+r.Op] += r.Calls
	}
	if kinds["search/search"] != 1 || kinds["call/callers"] != 1 || kinds["open/open"] != 1 {
		t.Fatalf("rows: %+v", s.Rows)
	}
}

func TestSavingsMetricsOffWritesNothing(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	t.Setenv("CODE_INDEX_METRICS", "off")
	mustOK(t, "index", e.root, "--quiet")
	for _, args := range [][]string{{"search", "Gamma", "--mode", "fts"}, {"show", "Gamma"}, {"chunks", "Gamma"}, {"callers", "Gamma"}, {"callees", "Beta"},
		{"impact", "Gamma"}, {"path", "Alpha", "Gamma"}, {"graph", "Gamma"}} {
		mustOK(t, args...)
	}
	entries, _ := os.ReadDir(filepath.Dir(e.dbPath))
	for _, d := range entries {
		if strings.HasPrefix(d.Name(), "code-metrics") {
			t.Fatalf("metrics off, but %s was written", d.Name())
		}
	}
}
