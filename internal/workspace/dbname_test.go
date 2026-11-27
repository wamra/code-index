package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBareNameMeansAFileInWammy(t *testing.T) {
	root, home := realTemp(t), realTemp(t)
	in := func(n string) string { return filepath.Join(root, ".Wammy", n) }
	for v, want := range map[string]string{
		"myindex.sqlite":  in("myindex.sqlite"),
		"code":            in("code"),
		"~foo.sqlite":     in("~foo.sqlite"), // a tilde is only the home directory alone or before a separator
		"{x}.sqlite":      in("{x}.sqlite"),  // only {root} is a placeholder
		"cache/i.sqlite":  filepath.Join(root, "cache", "i.sqlite"),
		"./i.sqlite":      filepath.Join(root, "i.sqlite"),
		"{root}":          root,
		"~":               home,
		"~/idx/i.sqlite":  filepath.Join(home, "idx", "i.sqlite"),
		"{root}/i.sqlite": filepath.Join(root, "i.sqlite"),
	} {
		if got := DBPath(root, home, v, noenv); got != want {
			t.Errorf("DBPath(%q) = %s, want %s", v, got, want)
		}
	}
	// the environment variable is not read as a name: used as given
	env := func(k string) string {
		if k == "CODE_INDEX_DB" {
			return "myindex.sqlite"
		}
		return ""
	}
	if got := DBPath(root, home, "", env); got != "myindex.sqlite" {
		t.Errorf("CODE_INDEX_DB=myindex.sqlite gave %s, want it as given", got)
	}
}

func TestCheckDBName(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a:b", "a<b", "a>b", `a"b`, "a|b", "a?b", "a*b", "a\x01b", "name.", "name ", "NUL", "con.sqlite", "Lpt1.db", "a/b", `a\b`} {
		if err := CheckDBName(bad); err == nil {
			t.Errorf("CheckDBName(%q) accepted", bad)
		}
	}
	for _, ok := range []string{"x.sqlite", "my index.sqlite", "idx", ".hidden.sqlite", "a-b_c.1.db", "console.db", "~x"} {
		if err := CheckDBName(ok); err != nil {
			t.Errorf("CheckDBName(%q): %v", ok, err)
		}
	}
	// ValidateDB speaks only about bare names; a path is the caller's business
	for _, v := range []string{"", "a/b.sqlite", "../x", "~", "{root}/x"} {
		if err := ValidateDB(v); err != nil {
			t.Errorf("ValidateDB(%q): %v", v, err)
		}
	}
	for _, v := range []string{".", "..", "a:b", "NUL"} {
		if err := ValidateDB(v); err == nil || !strings.Contains(err.Error(), "paths.db") {
			t.Errorf("ValidateDB(%q) = %v", v, err)
		}
	}
	// DBPath never turns a bad bare name into a path outside .Wammy/
	root := realTemp(t)
	for _, v := range []string{".", "..", "a:b"} {
		if got := DBPath(root, "/h", v, noenv); got != filepath.Join(root, ".Wammy", "code.sqlite") {
			t.Errorf("DBPath(%q) = %s", v, got)
		}
	}
}

func TestIsBareName(t *testing.T) {
	for v, want := range map[string]bool{"x.sqlite": true, "": false, "~": false, "a/b": false, `a\b`: false, "{root}": false, "{root}x": false, "..": true} {
		if got := IsBareName(v); got != want {
			t.Errorf("IsBareName(%q) = %v", v, got)
		}
	}
}

func excludeLines(t *testing.T, repo string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	return string(b)
}

func gitStatus(t *testing.T, repo string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "status", "--short", "-uall").CombinedOutput()
	if err != nil {
		t.Fatalf("git status: %v %s", err, out)
	}
	return string(out)
}

func TestEnsureDBExcluded(t *testing.T) {
	repo := realTemp(t)
	gitInit(t, repo)
	gi := filepath.Join(repo, ".gitignore")
	os.WriteFile(gi, []byte("*.log\n"), 0o644)
	db := filepath.Join(repo, "cache", "idx.sqlite")
	os.MkdirAll(filepath.Dir(db), 0o755)
	for _, n := range []string{"idx.sqlite", "idx.sqlite-wal", "idx.sqlite-shm", "index.lock", "auto.lock", "auto.json", "embed.lock", "summarize.lock"} {
		os.WriteFile(filepath.Join(repo, "cache", n), []byte("x"), 0o644)
	}
	os.WriteFile(filepath.Join(repo, "cache", "keep.txt"), []byte("x"), 0o644)
	p, added, err := EnsureDBExcluded(repo, db)
	if err != nil || p == "" || len(added) != 9 {
		t.Fatalf("EnsureDBExcluded = %q %v %v", p, added, err)
	}
	if st := gitStatus(t, repo); strings.Contains(st, "idx.sqlite") || strings.Contains(st, ".lock") || strings.Contains(st, "auto.json") || !strings.Contains(st, "cache/keep.txt") {
		t.Errorf("git status after the exclusion:\n%s", st)
	}
	// only .git/info/exclude is written
	if b, _ := os.ReadFile(gi); string(b) != "*.log\n" {
		t.Errorf(".gitignore changed: %q", b)
	}
	// idempotent
	before := excludeLines(t, repo)
	if p2, a2, _ := EnsureDBExcluded(repo, db); p2 != "" || len(a2) != 0 {
		t.Errorf("second call wrote %q %v", p2, a2)
	}
	if excludeLines(t, repo) != before {
		t.Error("the exclude file changed on the second call")
	}
}

func TestEnsureDBExcludedScope(t *testing.T) {
	repo := realTemp(t)
	gitInit(t, repo)
	for name, db := range map[string]string{
		"under .Wammy":       filepath.Join(repo, ".Wammy", "x.sqlite"),
		"outside the repo":   filepath.Join(realTemp(t), "x.sqlite"),
		"the repo directory": repo,
	} {
		if p, a, err := EnsureDBExcluded(repo, db); p != "" || len(a) != 0 || err != nil {
			t.Errorf("%s: %q %v %v", name, p, a, err)
		}
	}
	if b := excludeLines(t, repo); strings.Contains(b, "x.sqlite") {
		t.Errorf("exclude: %q", b)
	}
	if runtime.GOOS == "windows" {
		return // the names below are not file names there
	}
	// a name git would read as a pattern
	db := filepath.Join(repo, "[a]#b *.sqlite")
	os.WriteFile(db, []byte("x"), 0o644)
	os.WriteFile(filepath.Join(repo, "ax#b x.sqlite"), []byte("x"), 0o644)
	if _, a, err := EnsureDBExcluded(repo, db); err != nil || len(a) == 0 {
		t.Fatalf("%v %v", a, err)
	}
	st := gitStatus(t, repo)
	if strings.Contains(st, "[a]#b") || !strings.Contains(st, "ax#b x.sqlite") {
		t.Errorf("a pattern character in the name must match literally:\n%s", st)
	}
	// a non-git directory is left alone
	if p, a, err := EnsureDBExcluded(realTemp(t), filepath.Join(repo, "q")); p != "" || a != nil || err != nil {
		t.Errorf("non-repo: %q %v %v", p, a, err)
	}
}
