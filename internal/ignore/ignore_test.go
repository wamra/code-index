package ignore

import (
	"strconv"
	"strings"
	"testing"
)

func TestGitignore(t *testing.T) {
	m := Parse("", []byte("# comment\n*.log\n/build\nnode_modules/\ndocs/**/*.tmp\n!keep.log\nsrc/gen?.go\n"))
	cases := []struct {
		rel string
		dir bool
		ign bool
	}{
		{"a.log", false, true},
		{"x/y/a.log", false, true},
		{"keep.log", false, false},
		{"build", true, true},
		{"sub/build", true, false}, // anchored
		{"node_modules", true, true},
		{"a/node_modules", true, true},
		{"node_modules", false, false}, // dir-only rule
		{"docs/a/b/c.tmp", false, true},
		{"docs/c.tmp", false, true},
		{"src/gen1.go", false, true},
		{"src/gen12.go", false, false},
		{"main.go", false, false},
	}
	for _, c := range cases {
		s := &Set{}
		s.Add(m)
		if got := s.Ignored(c.rel, c.dir); got != c.ign {
			t.Errorf("Ignored(%q, dir=%v) = %v, want %v", c.rel, c.dir, got, c.ign)
		}
	}
}

func TestNestedOverride(t *testing.T) {
	s := &Set{}
	s.Add(Parse("", []byte("*.gen\n")))
	s.Add(Parse("pkg", []byte("!*.gen\nlocal.txt\n")))
	if !s.Ignored("a.gen", false) {
		t.Error("root a.gen should be ignored")
	}
	if s.Ignored("pkg/a.gen", false) {
		t.Error("pkg/a.gen should be re-included by the nested file")
	}
	if !s.Ignored("pkg/local.txt", false) || s.Ignored("local.txt", false) {
		t.Error("nested pattern must only apply below its directory")
	}
}

func mustList(t *testing.T, pats ...string) *Matcher {
	t.Helper()
	m, err := ParseList(pats)
	if err != nil {
		t.Fatalf("ParseList(%q): %v", pats, err)
	}
	return m
}

func TestParseListRegexIgnore(t *testing.T) {
	m := mustList(t, `re:\.gen\.go$`, `re:^third_party/`, `re:^build$`, "*.tmp")
	for _, c := range []struct {
		rel   string
		isDir bool
		want  Result
	}{
		{"api/x.gen.go", false, Ignored},
		{"api/x.go", false, None},
		{"third_party", true, None}, // the directory itself has no trailing slash, so ^third_party/ does not match it
		{"third_party/a.go", false, Ignored},
		{"build", true, Ignored}, // a match on a directory (tested without a trailing slash)
		{"build", false, Ignored},
		{"sub/build", true, None}, // unanchored only where the expression is
		{"a.tmp", false, Ignored},
	} {
		if got := m.Match(c.rel, c.isDir); got != c.want {
			t.Errorf("Match(%q, dir=%v) = %v, want %v", c.rel, c.isDir, got, c.want)
		}
	}
}

func TestParseListRegexNegationIsOrderSensitive(t *testing.T) {
	var s Set
	s.Add(mustList(t, `re:\.go$`, `!re:^keep/`))
	if !s.Ignored("a/b.go", false) || s.Ignored("keep/b.go", false) {
		t.Errorf("negated regex after the ignore must re-include keep/b.go only")
	}
	var s2 Set
	s2.Add(mustList(t, `!re:^keep/`, `re:\.go$`)) // the later rule wins, as in gitignore
	if !s2.Ignored("keep/b.go", false) {
		t.Errorf("a later ignore must win over an earlier negation")
	}
	var s3 Set
	s3.Add(mustList(t, "*.go", "!keep/b.go"))
	if s3.Ignored("keep/b.go", false) || !s3.Ignored("x/y.go", false) {
		t.Errorf("a negated glob keeps working next to regexes")
	}
	// a directory skipped by a regex cannot be re-entered by a file negation (as in git)
	var s4 Set
	s4.Add(mustList(t, `re:^out$`, `!re:^out/keep\.go$`))
	if !s4.Ignored("out", true) {
		t.Errorf("directory out must be ignored")
	}
}

func TestParseListInvalidPatterns(t *testing.T) {
	for _, p := range []string{"re:(", "!re:[a-", "re:", "[z-a]", "src/[z-a]*.go"} {
		if _, err := ParseList([]string{"ok", p}); err == nil || !strings.Contains(err.Error(), strconv.Quote(p)) {
			t.Errorf("ParseList(%q) error = %v, want one naming the pattern", p, err)
		}
	}
}

func TestParseKeepsRegexPrefixAsGlobInGitignore(t *testing.T) {
	// .gitignore lines never mean a regex: "re:x" is a literal name there
	m := Parse("", []byte("re:x\n"))
	if m.Match("re:x", false) != Ignored || m.Match("rex", false) != None || m.Match("a/re:x", false) != Ignored {
		t.Errorf("Parse must read re:x as a glob")
	}
	// and an invalid glob is still dropped silently there
	if got := Parse("", []byte("[z-a]\n")).Len(); got != 0 {
		t.Errorf("an invalid .gitignore glob must be dropped, got %d rules", got)
	}
}

func TestMatchPathInclude(t *testing.T) {
	for _, c := range []struct {
		pats []string
		rel  string
		want bool
	}{
		{[]string{"*.go"}, "a/b/c.go", true},
		{[]string{"*.go"}, "c.py", false},
		{[]string{"src/*.go"}, "src/a.go", true},
		{[]string{"src/*.go"}, "x/src/a.go", false}, // a slash anchors at the root
		{[]string{"src/*.go"}, "src/deep/a.go", false},
		{[]string{"src/**"}, "src/deep/a.go", true},
		{[]string{"**/api/*.go"}, "x/y/api/a.go", true},
		{[]string{"src"}, "src/deep/a.go", true}, // a directory name selects what is inside
		{[]string{"src"}, "x/src/a.go", true},
		{[]string{"src/"}, "src/a.go", true},
		{[]string{"src/"}, "src", false}, // a file named src is not a directory
		{[]string{`re:^src/.*\.go$`}, "src/a/b.go", true},
		{[]string{`re:^src/.*\.go$`}, "lib/src/a.go", false},
		{[]string{`re:_test\.go$`}, "pkg/x_test.go", true},
		{[]string{`re:^src$`}, "src/a.go", false}, // a regex sees the file path only
		{[]string{"src/**", `!re:_test\.go$`}, "src/a_test.go", false},
		{[]string{"src/**", `!re:_test\.go$`}, "src/a.go", true},
		{[]string{`!re:_test\.go$`, "src/**"}, "src/a_test.go", true}, // order decides
		{nil, "anything", false},
	} {
		if got := mustList(t, c.pats...).MatchPath(c.rel); got != c.want {
			t.Errorf("MatchPath(%q) with %q = %v, want %v", c.rel, c.pats, got, c.want)
		}
	}
}

func TestBackslashIsNeverASeparator(t *testing.T) {
	// patterns are matched against slash-separated paths; on Windows too
	glob := mustList(t, `src\app.go`) // a glob: backslash escapes "a"
	if glob.Match("src/app.go", false) != None || glob.Match(`src\app.go`, false) != None {
		t.Errorf("a backslash in a glob must not stand for a path separator")
	}
	if glob.Match("srcapp.go", false) != Ignored {
		t.Errorf("a backslash in a glob escapes the next character")
	}
	re := mustList(t, `re:src\\app\.go`) // a regex for a literal backslash
	if re.Match("src/app.go", false) != None {
		t.Errorf("a regex with an escaped backslash must not match a slash")
	}
	if !mustList(t, `src\app.go`).MatchPath("srcapp.go") || mustList(t, `src\app.go`).MatchPath("src/app.go") {
		t.Errorf("include globs read a backslash as an escape too")
	}
	match, err := CompilePath(`src\app.go*`)
	if err != nil || match("src/app.go") {
		t.Errorf("CompilePath must not read a backslash as a separator (err %v)", err)
	}
}

func TestCompilePath(t *testing.T) {
	for _, c := range []struct {
		pat, path string
		want      bool
	}{
		{"*.go", "a/b/c.go", true},
		{"*.go", "a/b/c.py", false},
		{"a/*.go", "a/c.go", true},
		{"a/*.go", "x/a/c.go", false},
		{"**/c.go", "a/b/c.go", true},
		{"a/**", "a/b/c.go", true},
		{"?.go", "c.go", true},
		{"[ab].go", "b.go", true},
		{"[ab].go", "c.go", false},
		{`re:^a/.*\.go$`, "a/b/c.go", true},
		{`re:b/c`, "a/b/c.go", true}, // unanchored
		{`re:^b/c`, "a/b/c.go", false},
		{`re:C\.GO`, "a/b/c.go", false}, // case-sensitive
	} {
		m, err := CompilePath(c.pat)
		if err != nil {
			t.Fatalf("%q: %v", c.pat, err)
		}
		if got := m(c.path); got != c.want {
			t.Errorf("%q on %q = %v, want %v", c.pat, c.path, got, c.want)
		}
	}
	for _, bad := range []string{"re:(", "re:", "[z-a]*"} {
		if _, err := CompilePath(bad); err == nil || !strings.Contains(err.Error(), strconv.Quote(bad)) && bad != "re:" {
			t.Errorf("CompilePath(%q) error = %v", bad, err)
		}
	}
	if !HasMeta("a*") || !HasMeta("a?") || !HasMeta("[a]") || HasMeta("plain/text.go") {
		t.Errorf("HasMeta")
	}
}

// With no "re:" pattern a list behaves exactly like the old way of reading
// index.ignore (the lines joined and parsed as .gitignore lines).
func TestParseListEqualsParseOfJoinedLines(t *testing.T) {
	pats := []string{".git", "node_modules", "vendor", "dist", "build", "__pycache__", ".venv", "target",
		"*.log", "/root_only", "docs/**/*.tmp", "!keep.log", "gen/", `\#hash`, `\!bang`, "sp ace.go ", "src/gen?.go", "[ab].c", "# comment", ""}
	paths := []string{".git", "a/.git", "node_modules", "x/node_modules/y.js", "a.log", "d/a.log", "keep.log", "root_only", "d/root_only",
		"docs/a/b.tmp", "docs/b.tmp", "gen", "d/gen", "#hash", "!bang", "sp ace.go", "src/gen1.go", "src/gen12.go", "a.c", "c.c", "main.go", "target"}
	list, err := ParseList(pats)
	if err != nil {
		t.Fatal(err)
	}
	old := Parse("", []byte(strings.Join(pats, "\n")))
	for _, p := range paths {
		for _, dir := range []bool{false, true} {
			if a, b := list.Match(p, dir), old.Match(p, dir); a != b {
				t.Errorf("%q dir=%v: ParseList %v, Parse %v", p, dir, a, b)
			}
		}
	}
}
