package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Scenarios of features/project_identity.feature that go through the binary.
// The scenarios of the plugin side are in plugins/code-index/hooks/register.test.ts.

// ---- steps ----

func givenGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
}

// givenTwoRepositories is repository A (the session's, indexed) and repository B
// (indexed unless noIndexB), each with a new function that no index knows yet.
func givenTwoRepositories(t *testing.T, indexB bool) (e env, a, b string) {
	t.Helper()
	givenGit(t)
	e = setupOpts(t, "", "")
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1}})
	a = givenGitRepoWithSources(t)
	b = givenGitRepoWithSources(t)
	givenIndexed(t, a)
	if indexB {
		givenIndexed(t, b)
	}
	addFuncAt(t, a, "Get-Ay")
	addFuncAt(t, b, "Get-Bee")
	t.Chdir(a)
	return e, a, b
}

func moduleOf(root string) string { return filepath.Join(root, "Widgets", "Widgets.psm1") }

func thenSkippedQuietly(t *testing.T, code int, out, errw string) {
	t.Helper()
	if code != 0 || !strings.Contains(out, "skipped") {
		t.Errorf("exit %d, stdout %q: want a quiet skip", code, out)
	}
	if errw != "" {
		t.Errorf("stderr is not empty: %q", errw)
	}
}

// ---- scenarios ----

func TestBDDProjectIdentity(t *testing.T) {
	t.Run("S-project-01 A session start in a repository with no index builds it", func(t *testing.T) {
		e := gitEnv(t)
		srcBefore := snapshot(t, e.root, ".git", ".index")
		gitBefore := snapshot(t, filepath.Join(e.root, ".git"))
		code, out, errw := whenAutomaticRunStarts(t, "--event", "session")
		if code != 0 || !strings.Contains(out, "building the first index") {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errw)
		}
		thenRepoIndexHolds(t, e.root, "Get-Widget")
		if d := changed(srcBefore, snapshot(t, e.root, ".git", ".index")); len(d) != 0 {
			t.Errorf("files outside .git and .index changed: %v", d)
		}
		if d := changed(gitBefore, snapshot(t, filepath.Join(e.root, ".git"))); strings.Join(d, ",") != "info/exclude" {
			t.Errorf("inside .git only info/exclude may change, got %v", d)
		}
	})

	t.Run("S-project-02 An edit in another repository updates that repository and not the session's", func(t *testing.T) {
		_, a, b := givenTwoRepositories(t, true)
		code, out, errw := whenHookIsToldOf(t, fileEditJSON(t, a, moduleOf(b)))
		if code != 0 {
			t.Fatalf("exit %d %q %q", code, out, errw)
		}
		thenRepoIndexHolds(t, b, "Get-Bee")
		thenRepoIndexLacks(t, a, "Get-Ay")
	})

	t.Run("S-project-03 An edit in a repository still works when the session folder is not a repository", func(t *testing.T) {
		_, _, b := givenTwoRepositories(t, true)
		elsewhere := realDir(t)
		t.Chdir(elsewhere)
		code, out, errw := whenHookIsToldOf(t, fileEditJSON(t, elsewhere, moduleOf(b)))
		if code != 0 {
			t.Fatalf("exit %d %q %q", code, out, errw)
		}
		thenRepoIndexHolds(t, b, "Get-Bee")
		thenNoIndexAt(t, elsewhere)
	})

	t.Run("S-project-04 An edit in a repository that has no index yet builds that repository's index", func(t *testing.T) {
		_, a, b := givenTwoRepositories(t, false)
		code, out, errw := whenHookIsToldOf(t, fileEditJSON(t, a, moduleOf(b)))
		if code != 0 || !strings.Contains(out, "building the first index of "+b) {
			t.Fatalf("exit %d %q %q", code, out, errw)
		}
		thenRepoIndexHolds(t, b, "Get-Bee")
		thenRepoIndexLacks(t, a, "Get-Ay")
	})

	t.Run("S-project-05 An edit of a file outside every repository is skipped quietly", func(t *testing.T) {
		_, a, _ := givenTwoRepositories(t, true)
		outside := realDir(t)
		file := filepath.Join(outside, "loose.ps1")
		os.WriteFile(file, []byte("function Get-Loose {}\n"), 0o644)
		code, out, errw := whenHookIsToldOf(t, fileEditJSON(t, a, file))
		thenSkippedQuietly(t, code, out, errw)
		thenNoIndexAt(t, outside)
	})

	t.Run("S-project-06 The nearest repository owns the file when repositories are nested", func(t *testing.T) {
		_, a, _ := givenTwoRepositories(t, true)
		nested := filepath.Join(a, "vendor", "inner")
		os.MkdirAll(nested, 0o755)
		os.WriteFile(filepath.Join(nested, "inner.ps1"), []byte("function Get-Inner {\n    'x'\n}\n"), 0o644)
		gitRun(t, nested, "init", "-q")
		t.Chdir(a)
		code, out, errw := whenHookIsToldOf(t, fileEditJSON(t, a, filepath.Join(nested, "inner.ps1")))
		if code != 0 || !strings.Contains(out, "building the first index of "+nested) {
			t.Fatalf("exit %d %q %q", code, out, errw)
		}
		thenRepoIndexHolds(t, nested, "Get-Inner")
		thenRepoIndexLacks(t, a, "Get-Inner")
		thenRepoIndexLacks(t, a, "Get-Ay")
	})

	t.Run("S-project-07 A session started in a subfolder uses the repository's index", func(t *testing.T) {
		_, a, _ := givenTwoRepositories(t, false)
		sub := filepath.Join(a, "Widgets")
		code, out, errw := whenHookIsToldOf(t, sessionStartJSON(t, sub))
		if code != 0 {
			t.Fatalf("exit %d %q %q", code, out, errw)
		}
		thenRepoIndexHolds(t, a, "Get-Ay")
		thenNoIndexAt(t, sub)
	})

	t.Run("S-project-08 The home directory is never the project", func(t *testing.T) {
		e := gitEnv(t)
		t.Setenv("HOME", e.root)
		t.Setenv("USERPROFILE", e.root)
		code, out, _ := whenAutomaticRunStarts(t)
		if code != 0 || !strings.Contains(out, "skipped") || !strings.Contains(out, "the repo root is the home directory") {
			t.Errorf("exit %d, stdout %q", code, out)
		}
		thenNoIndexAt(t, e.root)
	})

	t.Run("S-project-09 A first index is not built where the hook must not create one", func(t *testing.T) {
		for _, tc := range []struct{ situation, reason string }{
			{"index.auto is off", "index.auto is off"},
			{"index.auto_create is off", "index.auto_create is off"},
			{"the folder is not a git repository", "not a git repository"},
			{"no file has a configured language", "no file of a configured language"},
		} {
			t.Run(tc.situation, func(t *testing.T) {
				var e env
				if tc.situation == "the folder is not a git repository" {
					e = setupOpts(t, "", "")
					givenAutoKeys(t, e, nil)
				} else {
					e = gitEnv(t)
				}
				switch tc.situation {
				case "index.auto is off":
					givenAutoKeys(t, e, map[string]any{"auto": "off"})
				case "index.auto_create is off":
					givenAutoKeys(t, e, map[string]any{"auto_create": false})
				case "no file has a configured language":
					filepath.WalkDir(e.root, func(p string, d os.DirEntry, err error) error {
						if err == nil && !d.IsDir() && strings.Contains(p, ".ps") && !strings.Contains(p, ".git") {
							os.Remove(p)
						}
						return nil
					})
					os.WriteFile(filepath.Join(e.root, "notes.txt"), []byte("x"), 0o644)
				}
				code, out, _ := whenAutomaticRunStarts(t, "--event", "session")
				if code != 0 || !strings.Contains(out, "skipped") || !strings.Contains(out, tc.reason) {
					t.Errorf("exit %d, stdout %q, want a skip that says %q", code, out, tc.reason)
				}
				thenNoIndexAt(t, e.root)
			})
		}
	})

	t.Run("S-project-10 In session mode an edit starts no run", func(t *testing.T) {
		e := hookEnv(t, map[string]any{"auto": "session", "auto_debounce_ms": 1})
		addFunc(t, e, "Get-Lever")
		code, out, errw := whenHookIsToldOf(t, fileEditJSON(t, e.root, moduleOf(e.root)))
		if code != 0 || !strings.Contains(out, "edits start no run") {
			t.Errorf("exit %d, stdout %q, stderr %q", code, out, errw)
		}
		if isIndexed(t, "Get-Lever") {
			t.Error("the edit was indexed")
		}
	})

	t.Run("S-project-11 A file that does not exist yet is resolved through its nearest existing folder", func(t *testing.T) {
		root := realDir(t)
		var in hookInput
		in.CWD = root
		in.ToolInput.FilePath = filepath.Join("new", "deep", "f.ps1")
		if got := hookDir(in, "."); got != root {
			t.Errorf("a relative path in folders that do not exist: %q, want the hook's directory %q", got, root)
		}
		os.MkdirAll(filepath.Join(root, "new"), 0o755)
		if got := hookDir(in, "."); got != filepath.Join(root, "new") {
			t.Errorf("a path whose first folder exists: %q, want %q", got, filepath.Join(root, "new"))
		}
	})
}
