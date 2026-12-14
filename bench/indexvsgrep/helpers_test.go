package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeFile(t *testing.T, root, rel, text string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExecReturnsOutputAndExitCode(t *testing.T) {
	e := givenEnv(t)
	e.Repeat = 3
	out, ms, code := e.exec(e.Environ, e.Binary, "version")
	if out != "code-index 9.9.9-fake\n" || code != 0 || ms < 0 {
		t.Errorf("version: %q, exit %d, %v ms", out, code, ms)
	}
	// stdout and stderr together, and the exit code of the command
	out, _, code = e.exec(e.Environ, e.Binary, "callers", "Dup")
	if code != 1 || !strings.HasPrefix(out, `"Dup" is ambiguous (2 candidates):`) {
		t.Errorf("refused command: %q, exit %d", out, code)
	}
	// a program that cannot be started: -1 and the reason in the output
	out, _, code = e.exec(nil, filepath.Join(e.Repo, "no-such-program"))
	if code != -1 || out == "" {
		t.Errorf("missing program: %q, exit %d", out, code)
	}
	// execOnce runs once and leaves Repeat as it was
	e.Repeat = 0
	if out, _, code := e.execOnce(e.Environ, e.Binary, "index", "."); code != 0 || lastNonEmpty(out) != "indexed 3 files, 5 symbols [.]" || e.Repeat != 0 {
		t.Errorf("index: %q, exit %d, repeat %d", out, code, e.Repeat)
	}
}

func TestLinesAndExists(t *testing.T) {
	e := givenEnv(t)
	if !e.exists("lib/a.go") || e.exists("lib") || e.exists("lib/none.go") {
		t.Error("exists: a file is there, a directory and a missing file are not")
	}
	if got := e.lines("lib/a.go"); len(got) != 7 || got[2] != "func Alpha() int {" {
		t.Errorf("lines = %q", got)
	}
	if got := e.lines("lib/none.go"); got != nil {
		t.Errorf("lines of a missing file = %q", got)
	}
	// read once: a later change of the file is not seen
	writeFile(t, e.Repo, "lib/a.go", "changed\n")
	if got := e.lines("lib/a.go"); len(got) != 7 {
		t.Errorf("lines were read again: %q", got)
	}
}

func TestReadWindows(t *testing.T) {
	e := givenEnv(t)
	var long strings.Builder
	for i := 0; i < 200; i++ {
		long.WriteString("line\n")
	}
	writeFile(t, e.Repo, "long.txt", long.String())
	writeFile(t, e.Repo, "empty.txt", "")
	anchors := []GrepHit{
		{File: "long.txt", Line: 100}, {File: "long.txt", Line: 5}, {File: "long.txt", Line: 20},
		{File: "lib/a.go", Line: 3}, {File: "long.txt", Line: 190}, {File: "missing.txt", Line: 1},
	}
	steps, ivs := e.read(anchors)
	// 10 above and 39 below each anchor, clamped to the file; windows that
	// touch are one read; files in the order they were first named
	want := []Interval{{"long.txt", 1, 59}, {"long.txt", 90, 139}, {"long.txt", 180, 200}, {"lib/a.go", 1, 7}}
	if !reflect.DeepEqual(ivs, want) {
		t.Errorf("windows = %v, want %v", ivs, want)
	}
	if len(steps) != 4 || steps[0].Cmd != "read long.txt lines 1-59" || steps[0].Bytes != 59*5 || steps[0].Tool != "read" {
		t.Errorf("steps = %+v", steps)
	}
	if steps[3].Bytes != len(repoFiles["lib/a.go"]) {
		t.Errorf("a whole small file costs %d bytes, the file has %d", steps[3].Bytes, len(repoFiles["lib/a.go"]))
	}

	e.ReadMode = "file"
	steps, ivs = e.read(anchors)
	if want := []Interval{{"long.txt", 1, 200}, {"lib/a.go", 1, 7}}; !reflect.DeepEqual(ivs, want) || steps[0].Bytes != 1000 {
		t.Errorf("file mode: windows %v, first read %d bytes", ivs, steps[0].Bytes)
	}
	if steps, ivs := e.read(nil); steps != nil || ivs != nil {
		t.Errorf("no anchors: %v %v", steps, ivs)
	}
}

func TestHitSelection(t *testing.T) {
	hits := []GrepHit{
		{"b.go", 1, "// Alpha is mentioned"},
		{"b.go", 9, "func Alpha() {"},
		{"b.go", 12, "x := Alpha()"},
		{"a.go", 4, "  # Alpha in a shell comment"},
		{"a.go", 7, "function Other {"},
		{"c.go", 2, "y := Alpha()"},
		{"d.go", 3, "z := Alpha()"},
		{"d.go", 8, "type Alpha struct{}"},
	}
	for _, h := range hits {
		want := h.Text == "x := Alpha()" || h.Text == "y := Alpha()" || h.Text == "z := Alpha()"
		if isCode(h) != want {
			t.Errorf("isCode(%q) = %v", h.Text, !want)
		}
	}
	if got := firstN(hits, 2, isCode); len(got) != 2 || got[0].Line != 12 || got[1].File != "c.go" {
		t.Errorf("firstN = %v", got)
	}
	if got := firstN(hits, 10, isCode); len(got) != 3 {
		t.Errorf("firstN with a large n = %v", got)
	}

	// most hits first, ties by path; the anchor is the declaration that holds
	// the symbol when asked for one, else the file's first hit
	got := topFiles(hits, 3, "Alpha", true)
	want := []GrepHit{hits[1], hits[3], hits[7]}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("topFiles with declarations = %v, want %v", got, want)
	}
	got = topFiles(hits, 2, "", false)
	if want := []GrepHit{hits[0], hits[3]}; !reflect.DeepEqual(got, want) {
		t.Errorf("topFiles first hits = %v, want %v", got, want)
	}
	if got := topFiles(nil, 3, "x", true); got != nil {
		t.Errorf("topFiles of nothing = %v", got)
	}
	if got := GrepIntervals(hits[:2]); !reflect.DeepEqual(got, []Interval{{"b.go", 1, 1}, {"b.go", 9, 9}}) {
		t.Errorf("GrepIntervals = %v", got)
	}
}

func TestEnclosingAndSkipName(t *testing.T) {
	e := givenEnv(t)
	writeFile(t, e.Repo, "m.go", "package m\n\nvar x = 1\n\nfunc (r *Recv) Method() {\n\tcall()\n}\n")
	writeFile(t, e.Repo, "s.ps1", "function Get-Thing {\n  Other\n}\n  def helper():\n    Other\n")
	for _, c := range []struct {
		hit  GrepHit
		want string
	}{
		{GrepHit{File: "lib/a.go", Line: 4}, "Alpha"},
		{GrepHit{File: "m.go", Line: 6}, "Method"}, // the receiver is not the name
		{GrepHit{File: "m.go", Line: 3}, ""},       // above every function
		{GrepHit{File: "s.ps1", Line: 2}, "Get-Thing"},
		{GrepHit{File: "s.ps1", Line: 5}, "helper"},
		{GrepHit{File: "lib/a.go", Line: 400}, ""}, // past the end of the file
		{GrepHit{File: "none.go", Line: 1}, ""},
	} {
		if got := e.enclosing(c.hit); got != c.want {
			t.Errorf("enclosing(%s:%d) = %q, want %q", c.hit.File, c.hit.Line, got, c.want)
		}
	}
	for name, want := range map[string]bool{"": true, "init": true, "main": true, "ab": true, "TestX": true, "BenchmarkY": true, "Alpha": false, "run": false} {
		if skipName(name) != want {
			t.Errorf("skipName(%q) = %v", name, !want)
		}
	}
	if got := quoteArgs([]string{"-e", "a|b", "two words", "plain.go", `back\slash`, "glob*"}); !reflect.DeepEqual(got, []string{"-e", "'a|b'", "'two words'", "plain.go", `'back\slash'`, "'glob*'"}) {
		t.Errorf("quoteArgs = %q", got)
	}
	if firstLine("  one\ntwo\n") != "one" || firstLine("single") != "single" || lastNonEmpty("a\n b \n\n") != "b" {
		t.Error("firstLine / lastNonEmpty")
	}
}

func TestParseExpectedChecksTheGroundTruthAgainstTheTree(t *testing.T) {
	e := givenEnv(t)
	cases := []struct {
		name  string
		q     Question
		items int
		errs  []string
	}{
		{"a file and a range", Question{ID: "d1", Kind: "definition", Symbol: "Alpha", Expected: []string{"lib/a.go", "lib/a.go:3-5"}}, 2, nil},
		{"a concept question", Question{ID: "c1", Kind: "concept", Query: "q", Grep: "g", Expected: []string{"main.go:1"}}, 1, nil},
		{"no id, nothing expected", Question{Kind: "callers", Symbol: "A"}, 0, []string{`"": id and expected are required`}},
		{"no symbol", Question{ID: "d2", Kind: "impact", Expected: []string{"main.go"}}, 1, []string{"d2: symbol is required"}},
		{"concept without its grep", Question{ID: "c2", Kind: "concept", Query: "q", Expected: []string{"main.go"}}, 1, []string{"c2: query and grep are required for a concept question"}},
		{"unknown kind", Question{ID: "x1", Kind: "guess", Expected: []string{"main.go"}}, 1, []string{`x1: unknown kind "guess"`}},
		{"a bad range, a missing file and a range past the end", Question{ID: "d3", Kind: "definition", Symbol: "A",
			Expected: []string{"main.go:9-2", "lib/none.go:1", "main.go:5-7", "main.go:6"}}, 1,
			[]string{`d3: bad line range in "main.go:9-2"`, "d3: lib/none.go does not exist", "d3: main.go:5-7 ends past the last line (6)"}},
	}
	for _, c := range cases {
		got, errs := e.parseExpected(c.q)
		if len(got) != c.items || !reflect.DeepEqual(errs, c.errs) {
			t.Errorf("%s: %d items, errors %q; want %d items, errors %q", c.name, len(got), errs, c.items, c.errs)
		}
	}
}
