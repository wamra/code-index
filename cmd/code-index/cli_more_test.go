package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

// whenIndexEdited runs SQL statements on the index of e, as a damaged or
// half-written index would have them.
func whenIndexEdited(t *testing.T, e env, stmts ...string) {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, s := range stmts {
		if _, err := st.DB().Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// indexCount reads one number from the index of e.
func indexCount(t *testing.T, e env, q string) int {
	t.Helper()
	st, err := store.OpenReadOnly(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	if err := st.DB().QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// Every command says how it is called when its arguments do not fit, exits 2
// and does nothing.
func TestCommandsRefuseArgumentsThatDoNotFit(t *testing.T) {
	e := givenGraphIndex(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"callers"}, "callers: exactly one SYMBOL is required"},
		{[]string{"callers", "Alpha", "Beta"}, "callers: exactly one SYMBOL is required"},
		{[]string{"callees"}, "callees: exactly one SYMBOL is required"},
		{[]string{"impact"}, impactUsage},
		{[]string{"impact", "Alpha", "--depth", "0"}, impactUsage},
		{[]string{"impact", "Alpha", "--limit", "3"}, impactUsage},
		{[]string{"path", "Alpha"}, "path: usage: path FROM TO [--exact] [--json]"},
		{[]string{"path", "Alpha", "Beta", "Gamma"}, "path: usage: path FROM TO [--exact] [--json]"},
		{[]string{"show"}, "show: exactly one SYMBOL is required"},
		{[]string{"show", "Alpha", "Beta"}, "show: exactly one SYMBOL is required"},
		{[]string{"search"}, "search: QUERY is required"},
		{[]string{"summarize", "a", "b"}, summarizeUsage},
		{[]string{"summarize", "--limit", "-1"}, summarizeUsage},
		{[]string{"index", "a", "b"}, "index: usage: index [PATH]"},
		{[]string{"index", "--embed", "--no-embed"}, "index: --embed and --no-embed together"},
		{[]string{"index", "--status"}, "index: --stdin-hook, --status and --probe need --hook"},
		{[]string{"sweep", "--embed", "--no-embed"}, "sweep: --embed and --no-embed together"},
	} {
		code, out, errw := cli(t, c.args...)
		if code != 2 || out != "" || !strings.Contains(errw, c.want) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want exit 2 and %q", c.args, code, out, errw, c.want)
		}
	}
	// nothing was written by any of them
	if n := indexCount(t, e, `SELECT count(*) FROM edges`); n != len(graphModel) {
		t.Errorf("the index holds %d edge(s) afterwards, want the %d of the fixture", n, len(graphModel))
	}
}

// A symbol the graph commands cannot settle on is refused with the reason, and
// a symbol without edges is an empty answer, not an error.
func TestGraphCommandsOnSymbolsWithoutAnAnswer(t *testing.T) {
	givenGraphIndex(t)
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"callers", "Nope"}, []string{`callers: no symbol matches "Nope"`}},
		{[]string{"impact", "Nope"}, []string{`impact: no symbol matches "Nope"`}},
		{[]string{"path", "Nope", "Alpha"}, []string{`path: no symbol matches "Nope"`}},
		{[]string{"path", "Alpha", "Nope"}, []string{`path: no symbol matches "Nope"`}},
		{[]string{"callees", "Dup"}, []string{`callees: "Dup" is ambiguous (2 candidates); pick one by qualified name or path:line`, "  function Dup  d1.ps1:1\n", "  function Dup  d2.ps1:1\n"}},
		{[]string{"path", "Lone", "Alpha"}, []string{"path: no call path from Lone to Alpha"}},
	} {
		code, out, errw := cli(t, c.args...)
		if code != 1 || out != "" {
			t.Errorf("%v: exit %d, stdout %q; want exit 1 and nothing printed", c.args, code, out)
		}
		for _, w := range c.want {
			if !strings.Contains(errw, w) {
				t.Errorf("%v: stderr lacks %q:\n%s", c.args, w, errw)
			}
		}
	}
	// Lone calls nothing and nothing calls it
	for _, q := range [][]string{{"callers", "Lone"}, {"callees", "Lone"}, {"impact", "Lone"}} {
		if got := whenGraphJSON(t, q...); len(got) != 0 {
			t.Errorf("%v --json = %v, want no edges", q, got)
		}
		code, out, errw := cli(t, q...)
		what := map[string]string{"callers": "callers of Lone", "callees": "callees of Lone", "impact": "callers of Lone"}[q[0]]
		if code != 0 || out != "" || !strings.Contains(errw, fmt.Sprintf("no %s found (the index has %d call edge(s))", what, len(graphModel))) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want exit 0 and a note that names the %d edges of the index", q, code, out, errw, len(graphModel))
		}
	}
	// a path of one symbol to itself needs no hop
	if code, _, errw := cli(t, "path", "Alpha", "Alpha"); code != 0 && !strings.Contains(errw, "Alpha") {
		t.Errorf("path Alpha Alpha: exit %d, stderr %q", code, errw)
	}
}

// givenNestedIndex indexes a class with two functions inside it:
//
//	box.ps1   1 class Box {
//	          2   function Open {
//	          3   }
//	          4   function Close {
//	          5   }
//	          6 }
func givenNestedIndex(t *testing.T) env {
	t.Helper()
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	if err := os.WriteFile(filepath.Join(e.root, "box.ps1"), []byte("class Box {\n  function Open {\n  }\n  function Close {\n  }\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustOK(t, "index", e.root, "--quiet")
	return e
}

func TestShowReadsEveryFormOfASymbol(t *testing.T) {
	e := givenNestedIndex(t)
	for _, c := range []struct {
		name string
		arg  string
		want []string
	}{
		{"a name", "Box", []string{"class Box\n", "  file:      box.ps1:1-6 (", "  child:     function Box.Open\n  child:     function Box.Close\n"}},
		{"a qualified name", "Box.Open", []string{"function Box.Open\n", "  file:      box.ps1:2-3 (", "  parent:    Box\n"}},
		{"a name in another case", "box.close", []string{"function Box.Close\n", "  file:      box.ps1:4-5 ("}},
		{"path:line picks the innermost symbol", "box.ps1:2", []string{"function Box.Open\n"}},
		{"path:line on the line of the class", "box.ps1:1", []string{"class Box\n"}},
		{"path:line on its closing line", "box.ps1:6", []string{"class Box\n"}},
		{"an absolute path:line", filepath.Join(e.root, "box.ps1") + ":4", []string{"function Box.Close\n"}},
		{"a ./ path:line", "./box.ps1:5", []string{"function Box.Close\n"}},
	} {
		out := mustOK(t, "show", c.arg)
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: show %s lacks %q:\n%s", c.name, c.arg, w, out)
			}
		}
		if !strings.HasPrefix(out, c.want[0]) || strings.Contains(out, "stale:") {
			t.Errorf("%s: show %s must start with %q and not be stale:\n%s", c.name, c.arg, c.want[0], out)
		}
	}
	if out := mustOK(t, "show", "Box.Open", "--source"); !strings.HasSuffix(out, "---\n  function Open {\n  }\n") {
		t.Errorf("show --source:\n%s", out)
	}
	var j struct {
		Qualified string   `json:"qualified_name"`
		Parent    string   `json:"parent"`
		Children  []string `json:"children"`
		Stale     string   `json:"stale"`
		Source    string   `json:"source"`
	}
	raw := mustOK(t, "show", "Box", "--json", "--source")
	if err := json.Unmarshal([]byte(raw), &j); err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	if len(j.Children) != 2 || j.Children[0] != "function Box.Open" || j.Stale != "" || !strings.HasPrefix(j.Source, "class Box {\n") || !strings.HasSuffix(j.Source, "\n}") {
		t.Errorf("show Box --json = %+v\n%s", j, raw)
	}

	// refusals
	for arg, want := range map[string]string{
		"Nope":        `show: no symbol matches "Nope"`,
		"box.ps1:99":  `show: no symbol matches "box.ps1:99"`,
		"none.ps1:1":  `show: no symbol matches "none.ps1:1"`,
		"Dup":         `show: "Dup" is ambiguous (2 candidates); pick one by qualified name or path:line`,
		"cycle.ps1:0": `show: no symbol matches "cycle.ps1:0"`,
	} {
		code, out, errw := cli(t, "show", arg)
		if code != 1 || out != "" || !strings.Contains(errw, want) {
			t.Errorf("show %s: exit %d, stdout %q, stderr %q; want exit 1 and %q", arg, code, out, errw, want)
		}
	}

	// a file that changed, then went away, since it was indexed
	file := filepath.Join(e.root, "box.ps1")
	if err := os.WriteFile(file, []byte("class Box {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := mustOK(t, "show", "Box"); !strings.Contains(out, "  stale:     file modified since it was indexed\n") {
		t.Errorf("show of a changed file:\n%s", out)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	out := mustOK(t, "show", "Box", "--source")
	if !strings.Contains(out, "  stale:     file deleted since it was indexed\n") || strings.Contains(out, "---") {
		t.Errorf("show --source of a deleted file must say so and print no source:\n%s", out)
	}
}

// doctor names what is wrong with an index, and fails only for damage.
func TestDoctorNamesWhatIsWrongWithTheIndex(t *testing.T) {
	line := func(out, level, name string) string {
		prefix := fmt.Sprintf("%-5s %-14s ", level, name)
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, prefix) {
				return strings.TrimPrefix(l, prefix)
			}
		}
		return ""
	}
	cases := []struct {
		name    string
		damage  func(t *testing.T, e env)
		level   string
		check   string
		detail  func(syms, chunks, body int) string
		failing bool
	}{
		{name: "nothing", damage: func(*testing.T, env) {}, level: "ok", check: "fts rows",
			detail: func(s, c, _ int) string {
				return fmt.Sprintf("symbols %d = name_fts %d, chunks %d = chunk_fts %d", s, s, c, c)
			}},
		{name: "nothing: freshness", damage: func(*testing.T, env) {}, level: "ok", check: "freshness",
			detail: func(int, int, int) string { return "every indexed file matches the disk" }},
		{name: "a file that failed to index", level: "WARN", check: "files",
			damage: func(t *testing.T, e env) {
				whenIndexEdited(t, e, `UPDATE files SET status='failed', fail_reason='boom' || char(10) || 'second line' WHERE path='cycle.ps1'`)
			},
			detail: func(int, int, int) string { return "1 file(s) failed to index; `code-index sweep` retries them" }},
		{name: "the reason a file failed", level: "WARN", check: "  failed",
			damage: func(t *testing.T, e env) {
				whenIndexEdited(t, e, `UPDATE files SET status='failed', fail_reason='boom' || char(10) || 'second line' WHERE path='cycle.ps1'`)
			},
			detail: func(int, int, int) string { return "cycle.ps1: boom second line" }},
		{name: "files changed and removed on disk", level: "WARN", check: "freshness",
			damage: func(t *testing.T, e env) {
				if err := os.WriteFile(filepath.Join(e.root, "d1.ps1"), []byte("function Other {\n}\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(e.root, "d2.ps1")); err != nil {
					t.Fatal(err)
				}
			},
			detail: func(int, int, int) string {
				return "1 file(s) modified and 1 deleted since indexing; run `code-index sweep`"
			}},
		{name: "a symbol without its name row", level: "FAIL", check: "fts rows", failing: true,
			damage: func(t *testing.T, e env) {
				whenIndexEdited(t, e, `DELETE FROM name_fts WHERE rowid = (SELECT min(rowid) FROM name_fts)`)
			},
			detail: func(s, c, _ int) string {
				return fmt.Sprintf("symbols %d vs name_fts %d, chunks %d vs chunk_fts %d (re-run `code-index index --force`)", s, s-1, c, c)
			}},
		{name: "a chunk without its text row", level: "FAIL", check: "fts rows", failing: true,
			damage: func(t *testing.T, e env) {
				whenIndexEdited(t, e, `DELETE FROM chunk_fts WHERE rowid = (SELECT min(rowid) FROM chunk_fts)`)
			},
			detail: func(s, c, _ int) string {
				return fmt.Sprintf("symbols %d vs name_fts %d, chunks %d vs chunk_fts %d (re-run `code-index index --force`)", s, s, c, c-1)
			}},
		{name: "a body window without its text row", level: "FAIL", check: "body rows", failing: true,
			damage: func(t *testing.T, e env) {
				whenIndexEdited(t, e, `DELETE FROM body_fts WHERE rowid = (SELECT min(rowid) FROM body_fts)`)
			},
			detail: func(_, _, b int) string {
				return fmt.Sprintf("body_chunks %d vs body_fts %d (re-run `code-index index --force`)", b, b-1)
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := givenGraphIndex(t)
			syms := indexCount(t, e, `SELECT count(*) FROM symbols`)
			chunks := indexCount(t, e, `SELECT count(*) FROM chunks`)
			body := indexCount(t, e, `SELECT count(*) FROM body_chunks`)
			if syms == 0 || chunks == 0 || body == 0 {
				t.Fatalf("the fixture index holds %d symbols, %d chunks, %d body windows", syms, chunks, body)
			}
			_, healthy, _ := cli(t, "doctor")

			c.damage(t, e)
			code, out, _ := cli(t, "doctor")

			want := c.detail(syms, chunks, body)
			if got := line(out, c.level, c.check); got != want {
				t.Errorf("doctor: %s %s = %q, want %q\n%s", c.level, c.check, got, want, out)
			}
			if c.failing {
				if code != 1 || line(healthy, "FAIL", c.check) != "" {
					t.Errorf("exit %d, want 1 for damage the healthy index did not have", code)
				}
			} else if strings.Count(out, "\nFAIL ") != strings.Count(healthy, "\nFAIL ") {
				t.Errorf("a warning must not add a failure:\n%s", out)
			}
		})
	}
}

// stats counts the files that failed to index.
func TestStatsCountsFailedFiles(t *testing.T) {
	e := givenGraphIndex(t)
	if out := mustOK(t, "stats", "--brief"); strings.Contains(out, "failed:") {
		t.Fatalf("a healthy index reports failures:\n%s", out)
	}
	whenIndexEdited(t, e, `UPDATE files SET status='failed', fail_reason='boom' WHERE path IN ('d1.ps1','d2.ps1')`)
	if out := mustOK(t, "stats", "--brief"); !strings.Contains(out, "failed:     2 file(s) failed to index\n") || !strings.Contains(mustOK(t, "stats"), "files:       3 (failed 2, ok 1)\n") {
		t.Errorf("stats:\n%s", out)
	}
}

// index says what it skipped, and refuses what is not a directory.
func TestIndexReportsBinaryFilesAndRefusesAFile(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	if err := os.WriteFile(filepath.Join(e.root, "blob.ps1"), []byte("function Blob {\n}\n\x00\x01"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := mustOK(t, "index", e.root); !strings.Contains(out, ", skipped binary 1") {
		t.Errorf("index summary:\n%s", out)
	}
	if code, _, errw := cli(t, "show", "Blob"); code != 1 || !strings.Contains(errw, `no symbol matches "Blob"`) {
		t.Errorf("a binary file was indexed: exit %d, %q", code, errw)
	}
	file := filepath.Join(e.root, "cycle.ps1")
	for _, target := range []string{file, filepath.Join(e.root, "no-such-dir")} {
		code, out, errw := cli(t, "index", target)
		if code != 1 || out != "" || !strings.Contains(errw, "index: "+target+" is not a directory") {
			t.Errorf("index %s: exit %d, stdout %q, stderr %q", target, code, out, errw)
		}
	}
}
