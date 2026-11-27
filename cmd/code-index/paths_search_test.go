package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// patchConfig adds the given top-level sections to the config setup wrote.
func patchConfig(t *testing.T, e env, extra map[string]any) {
	t.Helper()
	b, err := os.ReadFile(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for k, v := range extra {
		m[k] = v
	}
	b, _ = json.Marshal(m)
	if err := os.WriteFile(e.cfgPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func realDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func writeRepoFile(t *testing.T, root string, body map[string]any) {
	t.Helper()
	os.MkdirAll(filepath.Join(root, ".Wammy"), 0o700)
	b, _ := json.Marshal(body)
	if err := os.WriteFile(filepath.Join(root, ".Wammy", "config.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDBFromCentralTopLevel(t *testing.T) {
	e := setup(t, "")
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "{root}/idx/c.sqlite"}})
	want := filepath.Join(e.root, "idx", "c.sqlite")
	mustOK(t, "index", e.root, "--quiet")
	if !exists(want) || exists(e.dbPath) {
		t.Fatalf("db at %s: %v, default location used: %v", want, exists(want), exists(e.dbPath))
	}
	if out := mustOK(t, "search", "Get-Widget"); !strings.Contains(out, "Get-Widget") {
		t.Errorf("search through the configured db:\n%s", out)
	}
	if out := mustOK(t, "stats"); !strings.Contains(out, "Get-Widget") && !strings.Contains(out, "symbols") {
		t.Errorf("stats:\n%s", out)
	}
	if out := mustOK(t, "doctor"); !strings.Contains(out, "ok    index") || !strings.Contains(out, want) || !strings.Contains(out, "is inside the repo; git-ignore status not checked") {
		t.Errorf("doctor:\n%s", out)
	}
	if out := mustOK(t, "sweep", "--quiet"); !strings.Contains(out, "unchanged") {
		t.Errorf("sweep:\n%s", out)
	}
	// the lock files follow the database
	if exists(filepath.Join(e.root, ".Wammy", "index.lock")) {
		t.Error("index.lock was created in the default directory")
	}
}

func TestDBRelativeAndTilde(t *testing.T) {
	e := setup(t, "")
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "rel/i.sqlite"}})
	mustOK(t, "index", e.root, "--quiet")
	if !exists(filepath.Join(e.root, "rel", "i.sqlite")) {
		t.Error("a relative db must be relative to the repo root")
	}
	home := os.Getenv("HOME") // setup points HOME at a temp dir
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "~/home-idx/i.sqlite"}})
	mustOK(t, "index", e.root, "--quiet")
	if !exists(filepath.Join(home, "home-idx", "i.sqlite")) {
		t.Error("~ must be the home directory")
	}
}

func TestDBFromReposEntryAndEnvOverride(t *testing.T) {
	e := setup(t, "")
	top, entry, fromEnv := filepath.Join(realDir(t), "top.sqlite"), filepath.Join(realDir(t), "entry.sqlite"), filepath.Join(realDir(t), "env.sqlite")
	patchConfig(t, e, map[string]any{
		"paths": map[string]any{"db": top},
		"repos": map[string]any{e.root: map[string]any{"paths": map[string]any{"db": entry}}},
	})
	mustOK(t, "index", e.root, "--quiet")
	if !exists(entry) || exists(top) || exists(e.dbPath) {
		t.Fatalf("the repos entry must win over the top level: entry=%v top=%v default=%v", exists(entry), exists(top), exists(e.dbPath))
	}
	t.Setenv("CODE_INDEX_DB", fromEnv)
	mustOK(t, "index", e.root, "--quiet")
	if !exists(fromEnv) {
		t.Fatal("CODE_INDEX_DB must win over the file")
	}
	if out := mustOK(t, "config"); !strings.Contains(out, jsonQuoted(fromEnv)) {
		t.Errorf("config must show the env db as _db:\n%s", out)
	}
}

func jsonQuoted(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestUntrustedRepoFileCannotMoveTheDB(t *testing.T) {
	e := setup(t, "")
	chosen := filepath.Join(realDir(t), "repo-chosen.sqlite")
	writeRepoFile(t, e.root, map[string]any{"paths": map[string]any{"db": chosen}, "search": map[string]any{"default_k": 1}})
	code, _, errw := cli(t, "index", e.root, "--quiet")
	if code != 0 {
		t.Fatalf("index: %d %s", code, errw)
	}
	if exists(chosen) || !exists(e.dbPath) {
		t.Fatalf("an untrusted repo file moved the index: chosen=%v default=%v", exists(chosen), exists(e.dbPath))
	}
	if !strings.Contains(errw, "ignored paths.db "+jsonQuoted(chosen)+" (a repo file may only name the database with a bare file name") ||
		!strings.Contains(errw, `repos."`+e.root+`".trust_repo_config`) {
		t.Errorf("note missing:\n%s", errw)
	}
	if _, out, errw := cli(t, "config"); !strings.Contains(errw, "ignored paths.db") || !strings.Contains(out, `"_db": `+jsonQuoted(e.dbPath)) {
		t.Errorf("config:\n%s\n%s", out, errw)
	}
}

func TestTrustedRepoFileMovesTheDB(t *testing.T) {
	e := setup(t, "")
	chosen := filepath.Join(realDir(t), "repo-chosen.sqlite")
	patchConfig(t, e, map[string]any{"repos": map[string]any{e.root: map[string]any{"trust_repo_config": true}}})
	writeRepoFile(t, e.root, map[string]any{"paths": map[string]any{"db": chosen}})
	code, _, errw := cli(t, "index", e.root, "--quiet")
	if code != 0 || strings.Contains(errw, "ignored") {
		t.Fatalf("index: %d %s", code, errw)
	}
	if !exists(chosen) || exists(e.dbPath) {
		t.Fatalf("a trusted repo file must move the index: chosen=%v default=%v", exists(chosen), exists(e.dbPath))
	}
	if out := mustOK(t, "search", "Get-Widget"); !strings.Contains(out, "Get-Widget") {
		t.Errorf("search:\n%s", out)
	}
}

// .Wammy/ is excluded as a whole only for a database under it; a database elsewhere in the
// repo gets its own entries (TestInRepoDatabaseIsExcluded).
func TestGitExcludeOnlyForADBUnderWammy(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	exclude := func(root string) string {
		b, _ := os.ReadFile(filepath.Join(root, ".git", "info", "exclude"))
		return string(b)
	}
	e := setup(t, "")
	if out, err := exec.Command("git", "-C", e.root, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "{root}/other/i.sqlite"}})
	mustOK(t, "index", e.root, "--quiet")
	if strings.Contains(exclude(e.root), ".Wammy/") {
		t.Errorf("a db outside .Wammy/ must not exclude .Wammy/ as a whole:\n%s", exclude(e.root))
	}
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "{root}/.Wammy/sub/i.sqlite"}})
	mustOK(t, "index", e.root, "--quiet")
	if !strings.Contains(exclude(e.root), ".Wammy/") {
		t.Errorf("a db inside .Wammy/ must be excluded:\n%s", exclude(e.root))
	}
	if out := mustOK(t, "doctor"); !strings.Contains(out, ".Wammy/ is ignored by git") {
		t.Errorf("doctor:\n%s", out)
	}
}

func TestConfigShowsPathsAndSearch(t *testing.T) {
	e := setup(t, "")
	var got struct {
		Sources map[string]string `json:"_sources"`
		Paths   struct{ DB string }
		Search  map[string]int
		DB      string `json:"_db"`
	}
	run := func() {
		got = struct {
			Sources map[string]string `json:"_sources"`
			Paths   struct{ DB string }
			Search  map[string]int
			DB      string `json:"_db"`
		}{}
		if err := json.Unmarshal([]byte(mustOK(t, "config")), &got); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if got.Paths.DB != "{root}/.Wammy/code.sqlite" || got.DB != e.dbPath || got.Sources["paths"] != "default" || got.Sources["search"] != "default" {
		t.Errorf("defaults: %+v", got)
	}
	for k, v := range map[string]int{"default_k": 10, "rrf_k": 60, "candidate_multiplier": 3, "min_candidates": 30, "path_filter_multiplier": 5, "path_filter_max": 1000} {
		if got.Search[k] != v {
			t.Errorf("search.%s = %d, want %d", k, got.Search[k], v)
		}
	}
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "x/y.sqlite"}, "search": map[string]any{"default_k": 4}})
	run()
	if got.Paths.DB != "x/y.sqlite" || got.DB != filepath.Join(e.root, "x", "y.sqlite") || got.Search["default_k"] != 4 || got.Search["rrf_k"] != 60 ||
		got.Sources["paths"] != e.cfgPath || got.Sources["search"] != e.cfgPath {
		t.Errorf("configured: %+v", got)
	}
	patchConfig(t, e, map[string]any{"search": map[string]any{"default_k": -1}})
	if code, _, errw := cli(t, "config"); code != 1 || !strings.Contains(errw, "search.default_k must not be negative") {
		t.Errorf("negative: %d %s", code, errw)
	}
}

func TestConfigInitWritesPathsAndSearch(t *testing.T) {
	e := setup(t, "")
	os.Remove(e.cfgPath)
	mustOK(t, "config", "init")
	b, _ := os.ReadFile(e.cfgPath)
	var got struct {
		Comment string         `json:"_comment"`
		Paths   map[string]any `json:"paths"`
		Search  map[string]int `json:"search"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Paths["db"] != "{root}/.Wammy/code.sqlite" || got.Search["default_k"] != 10 || !strings.Contains(got.Comment, "paths.db") || !strings.Contains(got.Comment, "default_k") {
		t.Errorf("config init:\n%s", b)
	}
}
