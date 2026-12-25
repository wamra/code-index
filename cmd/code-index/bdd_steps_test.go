package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

// Steps shared by the scenario tests of features/*.feature (bdd_*_test.go).
// The scenarios change the working directory and the environment, so none of
// them runs in parallel.

// whenAutomaticRunStarts runs `index --hook --status` as its own process, the
// way the plugin starts it, and returns what it printed.
func whenAutomaticRunStarts(t *testing.T, args ...string) (code int, out, errw string) {
	t.Helper()
	code, out, errw, _ = reexec(t, "", append([]string{"index", "--hook", "--status"}, args...)...)
	return code, out, errw
}

// whenHookIsToldOf runs the hook with the JSON Claude Code sends on stdin.
func whenHookIsToldOf(t *testing.T, stdin string) (code int, out, errw string) {
	t.Helper()
	code, out, errw, _ = reexec(t, stdin, "index", "--hook", "--stdin-hook", "--status")
	return code, out, errw
}

func sessionStartJSON(t *testing.T, cwd string) string {
	t.Helper()
	return hookJSON(t, map[string]any{"cwd": cwd, "hook_event_name": "SessionStart", "source": "startup"})
}

func fileEditJSON(t *testing.T, cwd, file string) string {
	t.Helper()
	return hookJSON(t, map[string]any{"cwd": cwd, "hook_event_name": "PostToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": file}})
}

// givenGitRepoWithSources is a git repository that holds the PowerShell fixture
// and no index. The central config of the scenario (fake language server) is the one set up by the caller.
func givenGitRepoWithSources(t *testing.T) string {
	t.Helper()
	root := realDir(t)
	_, thisFile, _, _ := runtime.Caller(0)
	src := filepath.Join(filepath.Dir(thisFile), "..", "..", "testdata", "fixture-ps")
	filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(root, rel), 0o755)
		}
		b, _ := os.ReadFile(p)
		return os.WriteFile(filepath.Join(root, rel), b, 0o644)
	})
	gitRun(t, root, "init", "-q")
	return root
}

// givenIndexed builds the index of the repository at root (a manual run).
func givenIndexed(t *testing.T, root string) {
	t.Helper()
	t.Chdir(root)
	mustOK(t, "index", root, "--quiet")
}

// addFuncAt appends a function to the module file of the repository at root.
func addFuncAt(t *testing.T, root, name string) {
	t.Helper()
	addFunc(t, env{root: root}, name)
}

// thenRepoIndexHolds says whether the index of the repository at root knows name.
func repoIndexHolds(t *testing.T, root, name string) bool {
	t.Helper()
	t.Chdir(root)
	return isIndexed(t, name)
}

func thenRepoIndexHolds(t *testing.T, root, name string) {
	t.Helper()
	if !repoIndexHolds(t, root, name) {
		t.Errorf("the index of %s does not hold %s", root, name)
	}
}

func thenRepoIndexLacks(t *testing.T, root, name string) {
	t.Helper()
	if !exists(filepath.Join(root, ".index", "code.db")) {
		return // no index at all: it holds nothing
	}
	if repoIndexHolds(t, root, name) {
		t.Errorf("the index of %s holds %s, but it should not have been updated", root, name)
	}
}

func thenNoIndexAt(t *testing.T, dir string) {
	t.Helper()
	if exists(filepath.Join(dir, ".index")) {
		t.Errorf("%s has an index directory", dir)
	}
}

// thenAutoState reads auto.json of the index at dbPath.
func thenAutoState(t *testing.T, dbPath string) autoState {
	t.Helper()
	s, ok := readAutoState(dbPath)
	if !ok {
		t.Fatalf("no auto.json next to %s", dbPath)
	}
	return s
}

// whenStatusIsRead returns the index entry of `status --json` for the repository of the working directory.
func whenStatusIsRead(t *testing.T) statusIndex {
	t.Helper()
	var doc statusDoc
	if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc); err != nil || len(doc.Indexes) != 1 {
		t.Fatalf("status --json: %v %+v", err, doc)
	}
	return doc.Indexes[0]
}

func stageOf(t *testing.T, ix statusIndex, id string) statusStage {
	t.Helper()
	for _, s := range ix.Stages {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("no %q stage in the status", id)
	return statusStage{}
}

var chunksLine = regexp.MustCompile(`chunks:\s+(\d+) \(embedded (\d+), pending (\d+), failed (\d+)\)`)

// thenChunksAreAllEmbedded and friends read the status stage "embedded".
func thenEveryChunkHasAVector(t *testing.T) {
	t.Helper()
	s := stageOf(t, whenStatusIsRead(t), "embedded")
	if s.Total == 0 || s.Pending != 0 || s.Failed != 0 || s.Done != s.Total {
		t.Errorf("embedded stage %+v: want every chunk embedded and none pending or failed", s)
	}
}

func thenNoChunkIsFailedInTheIndex(t *testing.T) {
	t.Helper()
	if s := stageOf(t, whenStatusIsRead(t), "embedded"); s.Failed != 0 {
		t.Errorf("%d chunk(s) are marked failed", s.Failed)
	}
}

// givenAutoKeys sets index keys in the central config (the debounce is 1 ms so
// that runs do not wait for each other).
func givenAutoKeys(t *testing.T, e env, keys map[string]any) {
	t.Helper()
	index := map[string]any{"auto_debounce_ms": 1}
	for k, v := range keys {
		index[k] = v
	}
	patchConfig(t, e, map[string]any{"index": index})
}

func contains(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

// openIndexForTest opens the database of e for reading its rows.
func openIndexForTest(t *testing.T, e env) *store.Store {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	return st
}
