package indexer

import (
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/config"
)

// patTree mixes files of the configured language (.sh) with ignored, secret
// and other-language files, so that include can be shown to only narrow.
var patTree = map[string]string{
	".gitignore":         "gen/\n",
	"a.sh":               "a",
	"notes.txt":          "not a configured language",
	"src/main.sh":        "m",
	"src/util_test.sh":   "t",
	"src/deep/inner.sh":  "i",
	"lib/lib.sh":         "l",
	"cmd/tool/run.sh":    "r",
	"cmd/tool/run.txt":   "txt",
	"gen/g.sh":           "ignored by .gitignore",
	"vendor/v.sh":        "ignored by index.ignore",
	"src/.env":           "S=1",
	"src/server.pem":     "k",
	"third_party/t/x.sh": "tp",
	"build/out.sh":       "b",
	"x/build/o.sh":       "nested build",
}

func patCfg(idx config.Index) config.Config {
	idx.MaxFileSize = 1 << 20
	c := config.Config{
		Languages: map[string]config.Language{"any": {Command: "x", Extensions: []string{".sh", ".env", ".pem"}}},
		Index:     idx,
	}
	return c.Resolved()
}

func walkRels(t *testing.T, root string, idx config.Index) string {
	t.Helper()
	c, _, err := walk(root, patCfg(idx))
	if err != nil {
		t.Fatal(err)
	}
	return rels(c)
}

// Without include and without "re:" patterns the walk is what it always was.
func TestWalkWithoutNewSettingsIsUnchanged(t *testing.T) {
	root := tree(t, patTree)
	want := "a.sh,build/out.sh,cmd/tool/run.sh,lib/lib.sh,src/deep/inner.sh,src/main.sh,src/util_test.sh,third_party/t/x.sh,x/build/o.sh"
	if got := walkRels(t, root, config.Index{Ignore: []string{"vendor"}}); got != want {
		t.Errorf("walk = %s\nwant   %s", got, want)
	}
	// the default ignore list (node_modules ... build ...) keeps working too
	want = "a.sh,cmd/tool/run.sh,lib/lib.sh,src/deep/inner.sh,src/main.sh,src/util_test.sh,third_party/t/x.sh"
	if got := walkRels(t, root, config.Index{}); got != want {
		t.Errorf("walk with the default ignore = %s\nwant %s", got, want)
	}
}

func TestWalkGlobInclude(t *testing.T) {
	root := tree(t, patTree)
	for _, c := range []struct {
		include []string
		want    string
	}{
		{[]string{"src/**"}, "src/deep/inner.sh,src/main.sh,src/util_test.sh"}, // never src/.env or src/server.pem
		{[]string{"src/*.sh"}, "src/main.sh,src/util_test.sh"},
		{[]string{"*_test.sh"}, "src/util_test.sh"},
		{[]string{"main.sh", "lib/"}, "lib/lib.sh,src/main.sh"},
		{[]string{"src", "!deep"}, "src/main.sh,src/util_test.sh"},
		{[]string{"*.txt"}, ""}, // notes.txt and run.txt are not of a configured language
		{[]string{"**"}, "a.sh,cmd/tool/run.sh,lib/lib.sh,src/deep/inner.sh,src/main.sh,src/util_test.sh,third_party/t/x.sh"},
	} {
		if got := walkRels(t, root, config.Index{Include: c.include}); got != c.want {
			t.Errorf("include %q = %s\nwant %s", c.include, got, c.want)
		}
	}
}

func TestWalkRegexInclude(t *testing.T) {
	root := tree(t, patTree)
	for _, c := range []struct {
		include []string
		want    string
	}{
		{[]string{`re:^src/.*\.sh$`}, "src/deep/inner.sh,src/main.sh,src/util_test.sh"},
		{[]string{`re:_test\.sh$`}, "src/util_test.sh"},
		{[]string{`re:^(lib|cmd)/`}, "cmd/tool/run.sh,lib/lib.sh"},
		{[]string{`re:/deep/`, "a.sh"}, "a.sh,src/deep/inner.sh"},
		{[]string{`re:\.sh$`, `!re:^src/`}, "a.sh,cmd/tool/run.sh,lib/lib.sh,third_party/t/x.sh"},
		{[]string{`re:\.env$`, `re:\.pem$`}, ""}, // secret files never come back through include
		{[]string{`re:gen/`}, ""},                // .gitignore wins
		{[]string{`re:vendor/`}, ""},             // index.ignore wins (default list has vendor)
	} {
		if got := walkRels(t, root, config.Index{Include: c.include, Ignore: []string{"vendor", "build"}}); got != c.want {
			t.Errorf("include %q = %s\nwant %s", c.include, got, c.want)
		}
	}
}

func TestWalkRegexIgnoreSkipsDirectories(t *testing.T) {
	root := tree(t, patTree)
	// a regex matched on a directory skips its whole subtree
	got := walkRels(t, root, config.Index{Ignore: []string{`re:^third_party$`, `re:(^|/)build$`, "vendor"}})
	want := "a.sh,cmd/tool/run.sh,lib/lib.sh,src/deep/inner.sh,src/main.sh,src/util_test.sh"
	if got != want {
		t.Errorf("walk = %s\nwant %s", got, want)
	}
	// a regex on files, with a negation that re-includes one of them
	got = walkRels(t, root, config.Index{Ignore: []string{`re:_test\.sh$`, `re:^cmd/.*\.sh$`, `!re:^cmd/tool/run\.sh$`, "vendor", "build", "third_party"}})
	want = "a.sh,cmd/tool/run.sh,lib/lib.sh,src/deep/inner.sh,src/main.sh"
	if got != want {
		t.Errorf("regex negation: walk = %s\nwant %s", got, want)
	}
	// a negation cannot bring back a directory's content once the directory is skipped (as in git)
	got = walkRels(t, root, config.Index{Ignore: []string{`re:^cmd$`, `!re:^cmd/tool/run\.sh$`, "vendor", "build", "third_party"}})
	if strings.Contains(got, "cmd/") {
		t.Errorf("a skipped directory was re-entered: %s", got)
	}
}

func TestWalkIncludeAndIgnoreCombine(t *testing.T) {
	root := tree(t, patTree)
	got := walkRels(t, root, config.Index{Include: []string{"src/**"}, Ignore: []string{`re:_test\.sh$`, "vendor"}})
	if want := "src/deep/inner.sh,src/main.sh"; got != want {
		t.Errorf("walk = %s, want %s", got, want)
	}
	// an invalid pattern is an error from the walk, not silently ignored
	if _, _, err := walk(root, patCfg(config.Index{Include: []string{"re:("}})); err == nil || !strings.Contains(err.Error(), "index.include") {
		t.Errorf("walk with an invalid include: err = %v", err)
	}
	if _, _, err := walk(root, patCfg(config.Index{Ignore: []string{"!re:["}})); err == nil || !strings.Contains(err.Error(), "index.ignore") {
		t.Errorf("walk with an invalid ignore: err = %v", err)
	}
}

// Windows: relative paths are slash-separated whatever the host, so a config
// pattern with backslashes does not match across directories.
func TestWalkBackslashPatternsAreNotSeparators(t *testing.T) {
	root := tree(t, patTree)
	if got := walkRels(t, root, config.Index{Include: []string{`src\main.sh`}}); got != "" {
		t.Errorf("a backslash include matched %q", got)
	}
	if got := walkRels(t, root, config.Index{Include: []string{`re:^src\\main\.sh$`}}); got != "" {
		t.Errorf("a regex with an escaped backslash matched %q", got)
	}
	if got := walkRels(t, root, config.Index{Include: []string{`re:^src/main\.sh$`}}); got != "src/main.sh" {
		t.Errorf("a slash regex = %q", got)
	}
	got := walkRels(t, root, config.Index{Ignore: []string{`re:src\\`, `src\main.sh`, "vendor", "build", "third_party"}})
	if !strings.Contains(got, "src/main.sh") || !strings.Contains(got, "src/deep/inner.sh") {
		t.Errorf("backslash ignore patterns must not match slash paths: %s", got)
	}
}

func TestHasCandidateHonorsInclude(t *testing.T) {
	root := t.TempDir()
	put(t, root, "lib/a.go", "package a")
	cfg := candCfg()
	if !HasCandidate(root, cfg, 0) {
		t.Fatal("no candidate without include")
	}
	cfg.Index.Include = []string{"src/**"}
	if HasCandidate(root, cfg, 0) {
		t.Error("lib/a.go is outside include")
	}
	cfg.Index.Include = []string{`re:^lib/`}
	if !HasCandidate(root, cfg, 0) {
		t.Error("lib/a.go matches the regex include")
	}
	cfg.Index.Include = nil
	cfg.Index.Ignore = []string{`re:^lib$`}
	if HasCandidate(root, cfg, 0) {
		t.Error("lib is ignored by a regex")
	}
}
