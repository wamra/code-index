package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func reposJSON(t *testing.T) []repoEntry {
	t.Helper()
	var got struct {
		Schema string      `json:"schema"`
		Repos  []repoEntry `json:"repos"`
	}
	out := mustOK(t, "repos", "--json")
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got.Schema != "repos/1" || got.Repos == nil {
		t.Fatalf("bad document: %s", out)
	}
	return got.Repos
}

func TestRepoFileName(t *testing.T) {
	// printf '%s' /some/path | shasum -a 256 | cut -c1-16
	if got := repoFileName("/some/path"); got != "eda6cf0b63f1a1d2.json" {
		t.Fatalf("repoFileName: %s", got)
	}
}

func TestReposRegistry(t *testing.T) {
	e := setup(t, "")
	if r := reposJSON(t); len(r) != 0 {
		t.Fatalf("empty registry: %+v", r)
	}
	if _, err := os.Stat(registryDir()); !os.IsNotExist(err) {
		t.Fatalf("repos must not create the registry: %v", err)
	}
	t.Chdir(e.root)
	file := filepath.Join(filepath.Dir(e.cfgPath), "repos.d", repoFileName(e.root))
	for _, args := range [][]string{{"index", e.root, "--quiet"}, {"sweep", "--quiet"}, {"index", "--hook", e.root}} {
		os.Remove(file)
		if args[1] == "--hook" {
			os.Remove(autoStatePath(e.dbPath)) // no debounce wait
		}
		mustOK(t, args...)
		r := reposJSON(t)
		if len(r) != 1 || r[0].Root != e.root || r[0].DB != e.dbPath {
			t.Fatalf("after %v: %+v", args, r)
		}
		if ts, err := time.Parse(time.RFC3339, r[0].IndexedAt); err != nil || ts.Location() != time.UTC {
			t.Fatalf("indexed_at %q: %v", r[0].IndexedAt, err)
		}
	}
	if runtime.GOOS != "windows" {
		for p, want := range map[string]os.FileMode{file: 0o600, filepath.Dir(file): 0o700} {
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
				t.Fatalf("%s: %v %v", p, fi, err)
			}
		}
	}

	// sorted by root; unreadable entries and entries without a database are left out
	dir := filepath.Dir(file)
	write := func(name, root, db string) {
		b, _ := json.Marshal(repoEntry{Root: root, DB: db, IndexedAt: "2026-01-02T03:04:05Z"})
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(repoFileName("/aaa"), "/aaa", e.dbPath)
	write(repoFileName("/gone"), "/gone", filepath.Join(t.TempDir(), "no.db"))
	os.WriteFile(filepath.Join(dir, repoFileName("/bad")), []byte("{"), 0o600)
	t.Chdir(t.TempDir())
	if r := reposJSON(t); len(r) != 2 || r[0].Root != "/aaa" || r[1].Root != e.root {
		t.Fatalf("listing: %+v", r)
	}
	if out := mustOK(t, "repos"); !strings.Contains(out, e.root+"\t"+e.dbPath+"\t") {
		t.Fatalf("text output: %q", out)
	}
}

func TestReposRegistryFailureOnlyWarns(t *testing.T) {
	e := setup(t, "")
	if err := os.WriteFile(filepath.Join(filepath.Dir(e.cfgPath), "repos.d"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errw := cli(t, "index", e.root, "--quiet")
	if code != 0 || !strings.Contains(errw, "could not record the repo") {
		t.Fatalf("exit %d: %s", code, errw)
	}
}
