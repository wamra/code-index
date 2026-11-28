package main

import (
	"encoding/json"
	"github.com/wamra/code-index/internal/store"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseGitDiff(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n" +
		"index 111..222 100644\n" +
		"--- a/a.go\n" +
		"+++ b/a.go\n" +
		"@@ -3,0 +4,2 @@ func x() {\n" +
		"+one\n" +
		"+two\n" +
		"@@ -10,2 +11 @@\n" +
		"--- removed line that looks like a header\n" +
		"-second\n" +
		"+++ added line that looks like a header\n" +
		"\\ No newline at end of file\n" +
		"@@ -20 +20,0 @@\n" +
		"-gone\n" +
		"diff --git a/old name.go b/new name.go\n" +
		"similarity index 80%\n" +
		"rename from old name.go\n" +
		"rename to new name.go\n" +
		"index 1..2 100644\n" +
		"--- a/old name.go\t\n" +
		"+++ b/new name.go\t\n" +
		"@@ -1 +1 @@\n" +
		"-x\n" +
		"+y\n" +
		"diff --git a/pure.go b/moved.go\n" +
		"similarity index 100%\n" +
		"rename from pure.go\n" +
		"rename to moved.go\n" +
		"diff --git a/mode.sh b/mode.sh\n" +
		"old mode 100644\n" +
		"new mode 100755\n" +
		"diff --git a/del.go b/del.go\n" +
		"deleted file mode 100644\n" +
		"index 3..0000000\n" +
		"--- a/del.go\n" +
		"+++ /dev/null\n" +
		"@@ -1,3 +0,0 @@\n" +
		"-a\n-b\n-c\n" +
		"diff --git a/empty.go b/empty.go\n" +
		"deleted file mode 100644\n" +
		"diff --git a/new.go b/new.go\n" +
		"new file mode 100644\n" +
		"--- /dev/null\n" +
		"+++ b/new.go\n" +
		"@@ -0,0 +1,2 @@\n" +
		"+a\n+b\n"
	got := parseGitDiff(diff)
	want := []fileChange{
		{Path: "a.go", OldPath: "a.go", Status: "modified",
			Old: []lineRange{{3, 0}, {10, 2}, {20, 1}}, New: []lineRange{{4, 2}, {11, 1}, {20, 0}}},
		{Path: "new name.go", OldPath: "old name.go", Status: "renamed", Old: []lineRange{{1, 1}}, New: []lineRange{{1, 1}}},
		{Path: "del.go", OldPath: "del.go", Status: "deleted", Old: []lineRange{{1, 3}}, New: []lineRange{{0, 0}}},
		{Path: "new.go", Status: "added", Old: []lineRange{{0, 0}}, New: []lineRange{{1, 2}}},
	}
	// pure.go (a rename without hunks), mode.sh and the header-only empty.go are dropped
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseGitDiff:\n got %+v\nwant %+v", got, want)
	}
}

func TestChangedSymbols(t *testing.T) {
	// class C (1-10) holds method m (3-6) and method n (8-9); function f (12-15); line 11 is outside any symbol
	syms := []symSpan{
		{ID: 1, Qualified: "C", Start: 1, End: 10},
		{ID: 2, Qualified: "C.m", Start: 3, End: 6, Parent: 1},
		{ID: 3, Qualified: "C.n", Start: 8, End: 9, Parent: 1},
		{ID: 4, Qualified: "f", Start: 12, End: 15},
	}
	names := func(ss []symSpan) string {
		var n []string
		for _, s := range ss {
			n = append(n, s.Qualified)
		}
		return strings.Join(n, ",")
	}
	cases := []struct {
		name   string
		ranges []lineRange
		want   string
		top    bool
	}{
		{"inside a method names the method, not the class", []lineRange{{4, 1}}, "C.m", false},
		{"class header line names the class", []lineRange{{1, 1}}, "C", false},
		{"a hunk across two methods", []lineRange{{5, 4}}, "C,C.m,C.n", false}, // line 7 belongs to the class
		{"two hunks, two symbols", []lineRange{{4, 1}, {13, 1}}, "C.m,f", false},
		{"outside every symbol", []lineRange{{11, 1}}, "", true},
		{"spanning a symbol and the gap after it", []lineRange{{14, 3}}, "f", true},
		{"deletion inside a method", []lineRange{{4, 0}}, "C.m", false},
		{"deletion between two functions", []lineRange{{11, 0}}, "", true},
		{"deletion at the end of a body", []lineRange{{14, 0}}, "f", false},
		{"deletion at the top of the file", []lineRange{{0, 0}}, "", true},
		{"nothing", nil, "", false},
	}
	for _, c := range cases {
		got, top := changedSymbols(syms, c.ranges)
		if names(got) != c.want || top != c.top {
			t.Errorf("%s: got %q top=%v, want %q top=%v", c.name, names(got), top, c.want, c.top)
		}
	}
}

// gitC runs git in dir with identity and signing set per command, so the test
// does not depend on the machine's git configuration.
func gitC(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func replaceInFile(t *testing.T, path, old, nw string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("%s lacks %q", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), old, nw, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

type diffJSON struct {
	Base  string `json:"base"`
	Depth int    `json:"depth"`
	Files []struct {
		Path    string `json:"path"`
		OldPath string `json:"old_path"`
		Status  string `json:"status"`
		Indexed bool   `json:"indexed"`
		Stale   bool   `json:"stale"`
		Symbols []struct {
			Symbol struct {
				Qualified string `json:"qualified_name"`
				Path      string `json:"path"`
				Line      int    `json:"line"`
			} `json:"symbol"`
			Change    string `json:"change"`
			CallSites int    `json:"call_sites"`
			Truncated int    `json:"truncated"`
			Edges     []struct {
				From  string
				Depth int
			} `json:"edges"`
		} `json:"symbols"`
	} `json:"files"`
	Affected []struct {
		Path      string `json:"path"`
		CallSites int    `json:"call_sites"`
		Changed   bool   `json:"changed"`
	} `json:"affected_files"`
}

func TestImpactDiff(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	var big strings.Builder
	for _, n := range []string{"One", "Two", "Three"} {
		big.WriteString("function " + n + " {\n  # padding line one\n  # padding line two\n  # padding line three\n}\n")
	}
	os.WriteFile(filepath.Join(e.root, "big.ps1"), []byte(big.String()), 0o644)
	gitC(t, e.root, "init", "-q") // before the index run, which adds .index/ to the repo's info/exclude
	mustOK(t, "index", e.root, "--quiet")
	gitC(t, e.root, "add", "-A")
	gitC(t, e.root, "commit", "-q", "-m", "base")
	cycle := filepath.Join(e.root, "cycle.ps1")

	// nothing changed: exit 0, a note on stderr
	code, out, errw := cli(t, "impact", "--diff")
	if code != 0 || !strings.Contains(errw, "no changes against HEAD") || !strings.Contains(out, "0 changed file(s)") {
		t.Fatalf("no changes: %d %q %q", code, out, errw)
	}

	// an uncommitted edit inside Gamma (lines 7-9), index refreshed
	replaceInFile(t, cycle, "function Gamma {\n  Alpha\n", "function Gamma {\n  Alpha # edited\n")
	mustOK(t, "index", e.root, "--quiet")
	out = mustOK(t, "impact", "--diff")
	for _, w := range []string{
		"impact --diff HEAD: 1 changed file(s), 1 changed symbol(s), depth 3",
		"cycle.ps1  (modified)",
		"Gamma  cycle.ps1:7-9  (5 call site(s))",
		"d1  cycle.ps1:5  Beta -> Gamma",
		"d3  cycle.ps1:15  cycle.ps1 (top level) -> Alpha",
		"affected files (1):\n  cycle.ps1  (5 call site(s), changed)\n",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("impact --diff lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "note:") {
		t.Errorf("an up-to-date index must not warn:\n%s", out)
	}
	// the existing impact output for the same symbol is what the diff lists
	if single := mustOK(t, "impact", "Gamma"); !strings.Contains(out, strings.ReplaceAll(strings.TrimRight(single, "\n"), "\n", "\n    ")) {
		t.Errorf("diff output does not embed `impact Gamma`:\n%s\nvs\n%s", out, single)
	}
	// staged work counts as well, and --depth/--limit apply
	gitC(t, e.root, "add", "cycle.ps1")
	out = mustOK(t, "impact", "--diff", "--depth", "1", "--limit", "1")
	if !strings.Contains(out, "(2 call site(s))") || !strings.Contains(out, "... 1 more (--limit)") || strings.Contains(out, "d2") {
		t.Errorf("--depth 1 --limit 1:\n%s", out)
	}

	// JSON has the same structure
	var j diffJSON
	if err := json.Unmarshal([]byte(mustOK(t, "impact", "--diff", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	if j.Base != "HEAD" || j.Depth != 3 || len(j.Files) != 1 || j.Files[0].Path != "cycle.ps1" || !j.Files[0].Indexed || j.Files[0].Stale ||
		len(j.Files[0].Symbols) != 1 || j.Files[0].Symbols[0].Symbol.Qualified != "Gamma" || j.Files[0].Symbols[0].Symbol.Line != 7 ||
		j.Files[0].Symbols[0].CallSites != 5 || len(j.Files[0].Symbols[0].Edges) != 5 ||
		len(j.Affected) != 1 || j.Affected[0].Path != "cycle.ps1" || !j.Affected[0].Changed || j.Affected[0].CallSites != 5 {
		t.Errorf("json = %+v", j)
	}
	if err := json.Unmarshal([]byte(mustOK(t, "impact", "--diff", "--json", "--limit", "2")), &j); err != nil || j.Files[0].Symbols[0].Truncated != 3 || len(j.Files[0].Symbols[0].Edges) != 2 {
		t.Errorf("json --limit: %v %+v", err, j)
	}

	// commit it; against HEAD there is nothing, against HEAD~1 the edit is back
	gitC(t, e.root, "commit", "-q", "-m", "edit gamma")
	if code, _, errw := cli(t, "impact", "--diff"); code != 0 || !strings.Contains(errw, "no changes against HEAD") {
		t.Errorf("after commit: %d %q", code, errw)
	}
	out = mustOK(t, "impact", "--diff", "HEAD~1")
	if !strings.Contains(out, "impact --diff HEAD~1: 1 changed file(s)") || !strings.Contains(out, "Gamma  cycle.ps1:7-9") {
		t.Errorf("--diff HEAD~1:\n%s", out)
	}
	if out2 := mustOK(t, "impact", "--diff=HEAD~1"); out2 != out {
		t.Errorf("--diff=REF differs from --diff REF:\n%s", out2)
	}

	// an edit the index has not seen: the note says so; a file edited in the diff
	// but with the index of an older version matches old and new ranges
	replaceInFile(t, cycle, "function Beta {\n  Gamma\n", "function Beta {\n  Gamma # stale edit, not indexed yet\n")
	out = mustOK(t, "impact", "--diff")
	if !strings.Contains(out, "note: changed after it was indexed") || !strings.Contains(out, "Beta  cycle.ps1:4-6") {
		t.Errorf("stale index:\n%s", out)
	}
	if err := json.Unmarshal([]byte(mustOK(t, "impact", "--diff", "--json")), &j); err != nil || !j.Files[0].Stale {
		t.Errorf("json stale: %v %+v", err, j)
	}
	gitC(t, e.root, "checkout", "-q", "--", "cycle.ps1")

	// a deleted file: its symbols are reported as removed (the index still has them)
	gitC(t, e.root, "rm", "-q", "d1.ps1")
	out = mustOK(t, "impact", "--diff")
	if !strings.Contains(out, "d1.ps1  (deleted)") || !strings.Contains(out, "Dup  d1.ps1:1-2  [removed]") {
		t.Errorf("deleted file:\n%s", out)
	}
	gitC(t, e.root, "reset", "-q", "--hard")

	// a rename with an edit follows the new path; the index still knows the old one
	gitC(t, e.root, "mv", "big.ps1", "renamed.ps1")
	replaceInFile(t, filepath.Join(e.root, "renamed.ps1"), "function Two {\n  # padding line one\n", "function Two {\n  # padding line uno\n")
	gitC(t, e.root, "add", "-A")
	if err := json.Unmarshal([]byte(mustOK(t, "impact", "--diff", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	if len(j.Files) != 1 || j.Files[0].Path != "renamed.ps1" || j.Files[0].OldPath != "big.ps1" || j.Files[0].Status != "renamed" ||
		!j.Files[0].Indexed || len(j.Files[0].Symbols) != 1 || j.Files[0].Symbols[0].Symbol.Qualified != "Two" {
		t.Errorf("rename = %+v", j.Files)
	}
	gitC(t, e.root, "reset", "-q", "--hard")

	// a changed file the index does not hold
	os.WriteFile(filepath.Join(e.root, "notes.txt"), []byte("x\n"), 0o644)
	gitC(t, e.root, "add", "notes.txt")
	gitC(t, e.root, "commit", "-q", "-m", "notes")
	replaceInFile(t, filepath.Join(e.root, "notes.txt"), "x", "y")
	code, out, errw = cli(t, "impact", "--diff")
	if code != 0 || !strings.Contains(out, "notes.txt  (modified)") || !strings.Contains(out, "note: not in the index") || !strings.Contains(errw, "none with a changed indexed symbol") {
		t.Errorf("unindexed file: %d %q %q", code, out, errw)
	}
	gitC(t, e.root, "reset", "-q", "--hard")

	// errors
	if code, _, errw := cli(t, "impact", "--diff", "no-such-ref"); code != 1 || !strings.Contains(errw, `"no-such-ref" is not a git revision`) {
		t.Errorf("bad ref: %d %q", code, errw)
	}
	if code, _, errw := cli(t, "impact", "Gamma", "--diff"); code != 1 || !strings.Contains(errw, "--diff takes a REF, not a SYMBOL") {
		t.Errorf("symbol after --diff: %d %q", code, errw)
	}
	if code, out, errw := cli(t, "impact", "--diff=--output=x"); code != 1 || out != "" || !strings.Contains(errw, "cannot start with '-'") {
		t.Errorf("dash ref: %d %q %q", code, out, errw)
	}
	if _, err := os.Stat(filepath.Join(e.root, "x")); err == nil {
		t.Error("a REF starting with '-' reached git")
	}
	for _, args := range [][]string{
		{"impact", "--diff=HEAD", "Gamma"},
		{"impact", "--diff", "HEAD", "Gamma"},
		{"impact", "Gamma", "--limit", "2"},
		{"impact", "--diff", "--limit", "-1"},
		{"impact"},
	} {
		if code, _, errw := cli(t, args...); code != 2 || !strings.Contains(errw, "usage") {
			t.Errorf("%v: %d %q", args, code, errw)
		}
	}
	// plain impact is unchanged
	if got := mustOK(t, "impact", "Gamma", "--depth", "1"); strings.Count(got, "\n") != 2 {
		t.Errorf("impact Gamma:\n%s", got)
	}

	// git not on PATH
	t.Setenv("PATH", t.TempDir())
	if code, _, errw := cli(t, "impact", "--diff"); code != 1 || !strings.Contains(errw, "git is not on PATH") {
		t.Errorf("no git: %d %q", code, errw)
	}
}

func TestImpactDiffNotARepo(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	if out, err := exec.Command("git", "-C", e.root, "rev-parse", "--is-inside-work-tree").CombinedOutput(); err == nil {
		t.Skipf("the temp dir is inside a git work tree: %s", out)
	}
	if code, out, errw := cli(t, "impact", "--diff"); code != 1 || out != "" || !strings.Contains(errw, "not a git repository") {
		t.Errorf("not a repo: %d %q %q", code, out, errw)
	}
}

func TestImpactDiffProvenanceAndExact(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	gitC(t, e.root, "init", "-q")
	mustOK(t, "index", e.root, "--quiet")
	gitC(t, e.root, "add", "-A")
	gitC(t, e.root, "commit", "-q", "-m", "base")
	replaceInFile(t, filepath.Join(e.root, "cycle.ps1"), "function Gamma {\n  Alpha\n", "function Gamma {\n  Alpha # edited\n")
	mustOK(t, "index", e.root, "--quiet")

	// every edge of this tree comes from references: exact, shown like `impact Gamma`
	out := mustOK(t, "impact", "--diff")
	if !strings.Contains(out, "Beta -> Gamma  [lsp candidate references] [exact]") || strings.Contains(out, "[inferred]") {
		t.Errorf("provenance tag:\n%s", out)
	}
	var j struct {
		Files []struct {
			Symbols []struct {
				CallSites int `json:"call_sites"`
				Edges     []struct {
					From       string `json:"from"`
					Provenance string `json:"provenance"`
				} `json:"edges"`
			} `json:"symbols"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "impact", "--diff", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	for _, ed := range j.Files[0].Symbols[0].Edges {
		if ed.Provenance != "exact" {
			t.Errorf("json edge %+v lacks provenance exact", ed)
		}
	}

	// Delta -> Gamma becomes inferred: the diff tags it, --exact leaves it out
	st, err := store.Open(filepath.Join(e.root, ".index", "code.db"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.DB().Exec(`UPDATE edges SET provenance='inferred' WHERE kind='calls'
		AND src_symbol_id=(SELECT id FROM symbols WHERE name='Delta') AND dst_symbol_id=(SELECT id FROM symbols WHERE name='Gamma')`)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("updated %d edges", n)
	}
	st.Close()
	out = mustOK(t, "impact", "--diff")
	if !strings.Contains(out, "Delta -> Gamma  [lsp candidate references] [inferred]") || !strings.Contains(out, "(5 call site(s))") {
		t.Errorf("inferred edge in the diff:\n%s", out)
	}
	exact := mustOK(t, "impact", "--diff", "--exact")
	if strings.Contains(exact, "Delta -> Gamma") || strings.Contains(exact, "[inferred]") || !strings.Contains(exact, "(4 call site(s))") || !strings.Contains(exact, "Beta -> Gamma") {
		t.Errorf("--exact:\n%s", exact)
	}
	if err := json.Unmarshal([]byte(mustOK(t, "impact", "--diff", "--exact", "--json")), &j); err != nil || j.Files[0].Symbols[0].CallSites != 4 {
		t.Errorf("json --exact: %v %+v", err, j)
	}
	// a ref with --exact in either order
	if out2 := mustOK(t, "impact", "--diff", "HEAD", "--exact"); out2 != strings.Replace(exact, "impact --diff HEAD", "impact --diff HEAD", 1) {
		t.Errorf("--diff REF --exact differs:\n%s", out2)
	}
}
