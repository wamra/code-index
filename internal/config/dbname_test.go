package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/workspace"
)

func repoDB(db string) string {
	b, _ := json.Marshal(db)
	return `{"paths":{"db":` + string(b) + `}}`
}

// An untrusted repo file may choose the database NAME (it can only land in
// <root>/.Wammy/), and nothing else about where it lives.
func TestUntrustedRepoFileMayNameTheDatabase(t *testing.T) {
	cp, root := layeredSetup(t, `{}`, repoDB("mine.sqlite"))
	c, src, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil || len(notes) != 0 {
		t.Fatalf("err=%v notes=%v", err, notes)
	}
	if c.Paths.DB != "mine.sqlite" || src["paths"] != RepoPath(root) {
		t.Errorf("a bare name must apply: %+v %v", c.Paths, src)
	}
	if got := workspace.DBPath(root, "/h", c.Paths.DB, func(string) string { return "" }); got != filepath.Join(root, ".Wammy", "mine.sqlite") {
		t.Errorf("DBPath = %s", got)
	}
}

func TestUntrustedRepoFileCannotMoveTheDatabaseOutOfWammy(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "x.sqlite")
	attempts := []string{
		"../x", "a/../../x", "../../x.sqlite", "./x.sqlite", "sub/x.sqlite", ".Wammy/x.sqlite",
		outside, "/etc/x.sqlite", "~", "~/x.sqlite", "~/../x", "{root}/../x", "{root}/x.sqlite", "{root}",
		`..\x`, `a\x.sqlite`, `\x`, `C:\x.sqlite`, "C:x.sqlite", "..", ".", "", "a:b", "x*.sqlite", "NUL", "x.sqlite ", "x.",
	}
	for _, v := range attempts {
		cp, root := layeredSetup(t, `{"paths":{"db":"central.sqlite"}}`, repoDB(v))
		c, src, notes, err := LoadLayered(cp, root, env(nil))
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if c.Paths.DB != "central.sqlite" || src["paths"] != cp {
			t.Errorf("%q: the central value must stay: %+v %v", v, c.Paths, src)
		}
		if len(notes) != 1 || !strings.Contains(notes[0], "ignored paths.db") || !strings.Contains(notes[0], "bare file name") {
			t.Errorf("%q: notes %q", v, notes)
		}
		got := workspace.DBPath(root, "/h", c.Paths.DB, func(string) string { return "" })
		if !workspace.InWorkspaceDir(root, got) && got != filepath.Join(root, "central.sqlite") {
			t.Errorf("%q: database at %s", v, got)
		}
	}
	// when no central value exists the default stays
	for _, v := range []string{"../x", `a\x`} {
		cp, root := layeredSetup(t, `{}`, repoDB(v))
		c, _, _, _ := LoadLayered(cp, root, env(nil))
		if got := workspace.DBPath(root, "/h", c.Resolved().Paths.DB, func(string) string { return "" }); got != filepath.Join(root, ".Wammy", "code.sqlite") {
			t.Errorf("%q: database at %s", v, got)
		}
	}
}

func TestUntrustedBareNameIsDroppedWhenWammyIsASymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	root, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(root, ".Wammy")); err != nil {
		t.Skip(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "config.json"), []byte(repoDB("mine.sqlite")), 0o644); err != nil {
		t.Fatal(err)
	}
	cp, _ := layeredAt(t, root, `{}`, "")
	c, _, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Paths.DB != "" || len(notes) != 1 || !strings.Contains(notes[0], "symbolic link") {
		t.Errorf("db %q notes %q", c.Paths.DB, notes)
	}
}

// Trusted repos, repos entries and the central file are unchanged: paths work.
func TestTrustedLayersKeepPaths(t *testing.T) {
	for name, tc := range map[string]struct{ central, repo, want string }{
		"central path":   {`{"paths":{"db":"cache/i.sqlite"}}`, "", "cache/i.sqlite"},
		"central name":   {`{"paths":{"db":"mine.sqlite"}}`, "", "mine.sqlite"},
		"repos entry":    {`{"paths":{"db":"top.sqlite"},"repos":{"@ROOT@":{"paths":{"db":"entry.sqlite"}}}}`, "", "entry.sqlite"},
		"trusted repo":   {`{"repos":{"@ROOT@":{"trust_repo_config":true}}}`, repoDB("../x"), "../x"},
		"trusted escape": {`{"repos":{"@ROOT@":{"trust_repo_config":true}}}`, repoDB("{root}/../x"), "{root}/../x"},
	} {
		cp, root := layeredSetup(t, tc.central, tc.repo)
		c, _, notes, err := LoadLayered(cp, root, env(nil))
		if err != nil || len(notes) != 0 || c.Paths.DB != tc.want {
			t.Errorf("%s: db %q notes %q err %v, want %q", name, c.Paths.DB, notes, err, tc.want)
		}
	}
}

func TestValidateRejectsBadDatabaseNames(t *testing.T) {
	for _, bad := range []string{".", "..", "a:b", "x?", "NUL", "x."} {
		c, _, err := Load(write(t, repoDB(bad)), env(nil))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Resolved().Validate(); err == nil || !strings.Contains(err.Error(), "paths.db") {
			t.Errorf("%q: Validate = %v", bad, err)
		}
		c, _, err = Load(write(t, `{"repos":{"/r":`+repoDB(bad)+`}}`), env(nil))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Resolved().Validate(); err == nil || !strings.Contains(err.Error(), `repos."/r".paths.db`) {
			t.Errorf("repos entry %q: Validate = %v", bad, err)
		}
	}
	for _, ok := range []string{"", "mine.sqlite", "a/b.sqlite", "../x", "~/x", "{root}/x"} {
		c, _, _ := Load(write(t, repoDB(ok)), env(nil))
		if err := c.Resolved().Validate(); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}
