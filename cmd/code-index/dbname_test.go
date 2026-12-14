package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarizetest"
	"github.com/wamra/code-index/internal/workspace"
)

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
}

// statusLines is `git status --short` without the untracked fixture sources.
func statusOf(t *testing.T, root string) string {
	return gitRun(t, root, "status", "--short", "-uall")
}

// countsOf is the stats output without the lines a move or an index run may change (location, time of the last run).
func countsOf(t *testing.T) string {
	t.Helper()
	out := mustOK(t, "stats")
	return regexp.MustCompile(`(?m)^(database|workspace|last index):.*\n`).ReplaceAllString(out, "")
}

// Scenario A: a bare name in the central file is a file in .index/, and git status stays clean.
func TestBareNameLandsInWammyAndGitStaysClean(t *testing.T) {
	needGit(t)
	e := setup(t, "")
	gitRun(t, e.root, "init", "-q")
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "myindex.sqlite"}})
	mustOK(t, "index", e.root, "--quiet")
	want := filepath.Join(e.root, ".index", "myindex.sqlite")
	if !exists(want) || exists(filepath.Join(e.root, "myindex.sqlite")) || exists(filepath.Join(e.root, "index.lock")) || exists(e.dbPath) {
		t.Fatalf("database: %s=%v root file=%v lock in root=%v default=%v", want, exists(want), exists(filepath.Join(e.root, "myindex.sqlite")), exists(filepath.Join(e.root, "index.lock")), exists(e.dbPath))
	}
	if st := statusOf(t, e.root); strings.Contains(st, "myindex") || strings.Contains(st, "lock") || strings.Contains(st, ".index") {
		t.Errorf("git status:\n%s", st)
	}
	if out := mustOK(t, "config"); !strings.Contains(out, `"_db": `+jsonQuoted(want)) {
		t.Errorf("config _db:\n%s", out)
	}
	// from a subdirectory
	os.Chdir(filepath.Join(e.root, "Widgets"))
	if out := mustOK(t, "search", "Get-Widget"); !strings.Contains(out, "Get-Widget") {
		t.Errorf("search from a subdirectory:\n%s", out)
	}
	// CODE_INDEX_DB keeps its meaning: a name is a path relative to the working directory
	t.Setenv("CODE_INDEX_DB", "envrel.sqlite")
	if out := mustOK(t, "config"); !strings.Contains(out, `"_db": `+jsonQuoted(filepath.Join(e.root, "Widgets", "envrel.sqlite"))) && !strings.Contains(out, `"_db": "envrel.sqlite"`) {
		t.Errorf("CODE_INDEX_DB must stay as given:\n%s", out)
	}
}

func TestBadBareNameIsAnError(t *testing.T) {
	e := setup(t, "")
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": ".."}})
	if code, _, errw := cli(t, "index", e.root, "--quiet"); code == 0 || !strings.Contains(errw, "paths.db") {
		t.Errorf("index with db \"..\": %d %s", code, errw)
	}
	if code, _, errw := cli(t, "config"); code == 0 || !strings.Contains(errw, "paths.db") {
		t.Errorf("config with db \"..\": %d %s", code, errw)
	}
}

// Scenario B stays as it was.
func TestCentralPathInWammyWorks(t *testing.T) {
	e := setup(t, "")
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": ".index/other.sqlite"}})
	mustOK(t, "index", e.root, "--quiet")
	if !exists(filepath.Join(e.root, ".index", "other.sqlite")) || exists(e.dbPath) {
		t.Error("a path with a separator keeps its meaning (relative to the repo root)")
	}
}

// Scenario C: the repo's own file may choose the name without a trust entry, and a path is still refused,
// loudly: the note reaches stats --brief and the probe, not only stderr.
func TestRepoFileNameWorksAndPathNoteIsSurfaced(t *testing.T) {
	e := setup(t, "")
	writeRepoFile(t, e.root, map[string]any{"paths": map[string]any{"db": "renamed.sqlite"}})
	code, _, errw := cli(t, "index", e.root, "--quiet")
	if code != 0 || strings.Contains(errw, "ignored") {
		t.Fatalf("index: %d %s", code, errw)
	}
	if !exists(filepath.Join(e.root, ".index", "renamed.sqlite")) || exists(e.dbPath) {
		t.Fatal("the repo file's bare name must name the database")
	}
	// the central file now names the same database, and the repo file asks for a path: dropped with a note
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "renamed.sqlite"}})
	writeRepoFile(t, e.root, map[string]any{"paths": map[string]any{"db": ".index/elsewhere.sqlite"}})
	_, out, errw := cli(t, "stats", "--brief")
	if !strings.Contains(out, "note:") || !strings.Contains(out, "ignored paths.db") {
		t.Errorf("stats --brief hides the note:\n%s", out)
	}
	if !strings.Contains(errw, "note: ") {
		t.Errorf("stderr lacks the note:\n%s", errw)
	}
	_, pout, _, _ := reexec(t, "", "index", "--hook", "--probe")
	var probe struct {
		State string
		Notes []string
	}
	if err := json.Unmarshal([]byte(pout), &probe); err != nil || len(probe.Notes) != 1 || !strings.Contains(probe.Notes[0], "ignored paths.db") {
		t.Errorf("probe: %q %v", pout, err)
	}
	_, sout, _, _ := reexec(t, "", "index", "--hook", "--status", "--event", "edit")
	if !strings.Contains(sout, "code-index: note: ") || !strings.Contains(sout, "ignored paths.db") {
		t.Errorf("--status lacks the note:\n%s", sout)
	}
}

// Scenario D: a central file with only paths does not switch discovery off.
func TestCentralFileWithOnlyPathsStillDiscovers(t *testing.T) {
	tmp := realDir(t)
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	cfg := filepath.Join(tmp, "config.json")
	os.WriteFile(cfg, []byte(`{"paths":{"db":"myindex.sqlite"}}`), 0o644)
	t.Setenv("CODE_INDEX_CONFIG", cfg)
	t.Setenv("CODE_INDEX_DB", "")
	t.Setenv("CODE_INDEX_TEST_FOUND", "gopls")
	repo := filepath.Join(tmp, "proj")
	os.MkdirAll(repo, 0o755)
	t.Chdir(repo)
	out := mustOK(t, "config")
	if !strings.Contains(out, `"_languages": "discovered:`) || !strings.Contains(out, `"gopls"`) || !strings.Contains(out, "myindex.sqlite") {
		t.Errorf("config:\n%s", out)
	}
	if _, out, _ := cli(t, "doctor", "--no-index"); !strings.Contains(out, "discovered") {
		t.Errorf("doctor:\n%s", out)
	}
	if code, _, errw := cli(t, "index", repo, "--quiet"); strings.Contains(errw, "no languages configured") {
		t.Errorf("index says no languages (%d): %s", code, errw)
	}
}

// Scenario F: a changed paths.db keeps the data, once, and says so.
func TestChangedDBSettingMovesTheIndex(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	st.SetMeta(context.Background(), "marker", "kept")
	st.Close()
	before := countsOf(t)
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "other.sqlite"}})
	// a read command does not move the index: it says there is none, and leaves the old one alone
	if code, _, errw := cli(t, "stats"); code != 1 || !strings.Contains(errw, "no index for") || strings.Contains(errw, "moved") || !exists(e.dbPath) {
		t.Fatalf("stats must not move the index: %d %s", code, errw)
	}
	code, out, errw := cli(t, "index", e.root, "--quiet")
	target := filepath.Join(e.root, ".index", "other.sqlite")
	if code != 0 || !strings.Contains(errw, "moved the index from "+e.dbPath+" to "+target) {
		t.Fatalf("stats: %d\n%s\n%s", code, out, errw)
	}
	if exists(e.dbPath) || exists(e.dbPath+"-wal") || exists(e.dbPath+"-shm") || !exists(target) {
		t.Fatalf("old=%v new=%v", exists(e.dbPath), exists(target))
	}
	if after := countsOf(t); after != before {
		t.Errorf("counts changed by the move:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	st, _ = store.Open(target)
	if v, _ := st.Meta(context.Background(), "marker"); v != "kept" {
		t.Errorf("marker = %q", v)
	}
	st.Close()
	if o := mustOK(t, "search", "Get-Widget"); !strings.Contains(o, "Get-Widget") {
		t.Errorf("search after the move:\n%s", o)
	}
	// once: a second run says nothing about it
	if _, _, errw := cli(t, "stats"); strings.Contains(errw, "moved") {
		t.Errorf("second run: %s", errw)
	}
}

func TestMoveIntoANewDirectoryAndWithSideFiles(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	os.WriteFile(e.dbPath+"-wal", nil, 0o600)
	os.WriteFile(e.dbPath+"-shm", nil, 0o600)
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "cache/deep/idx.sqlite"}})
	mustOK(t, "index", e.root, "--quiet")
	target := filepath.Join(e.root, "cache", "deep", "idx.sqlite")
	if !exists(target) || exists(e.dbPath) || exists(e.dbPath+"-wal") {
		t.Fatalf("moved=%v old=%v oldwal=%v", exists(target), exists(e.dbPath), exists(e.dbPath+"-wal"))
	}
	// the lock and state files follow the new directory as before
	mustOK(t, "index", e.root, "--quiet")
	if !exists(filepath.Join(e.root, "cache", "deep", "index.lock")) {
		t.Error("index.lock must sit next to the database")
	}
}

func TestMoveRefusals(t *testing.T) {
	setupMoved := func(t *testing.T) (env, string) {
		e := setup(t, "")
		mustOK(t, "index", e.root, "--quiet")
		patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "other.sqlite"}})
		return e, filepath.Join(e.root, ".index", "other.sqlite")
	}
	untouched := func(t *testing.T, e env, target string, wantNote string) {
		t.Helper()
		before, _ := os.ReadFile(e.dbPath)
		_, _, errw := cli(t, "index", e.root, "--quiet") // the move belongs to the index run, not to a read command
		if !strings.Contains(errw, "was not moved") || !strings.Contains(errw, wantNote) {
			t.Errorf("note: %s", errw)
		}
		if after, err := os.ReadFile(e.dbPath); err != nil || string(after) != string(before) {
			t.Errorf("the old database changed or moved (err %v)", err)
		}
	}
	t.Run("lock held", func(t *testing.T) {
		e, target := setupMoved(t)
		l, err := filelock.Try(filepath.Join(filepath.Dir(e.dbPath), "index.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer l.Release()
		untouched(t, e, target, "index.lock is held")
	})
	t.Run("target exists", func(t *testing.T) {
		e, target := setupMoved(t)
		os.WriteFile(target, []byte("not yours"), 0o644)
		before, _ := os.ReadFile(e.dbPath)
		cli(t, "index", e.root, "--quiet")
		if b, _ := os.ReadFile(target); string(b) != "not yours" {
			t.Error("an existing target was overwritten")
		}
		if after, _ := os.ReadFile(e.dbPath); string(after) != string(before) {
			t.Error("the old database changed")
		}
	})
	t.Run("target directory is a file", func(t *testing.T) {
		e := setup(t, "")
		mustOK(t, "index", e.root, "--quiet")
		os.WriteFile(filepath.Join(e.root, "afile"), []byte("x"), 0o644)
		patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "afile/idx.sqlite"}})
		untouched(t, e, filepath.Join(e.root, "afile", "idx.sqlite"), "is a file")
	})
	t.Run("built for another repo", func(t *testing.T) {
		e, target := setupMoved(t)
		st, _ := store.Open(e.dbPath)
		st.SetMeta(context.Background(), "root", filepath.Join(realDir(t), "elsewhere"))
		st.Close()
		untouched(t, e, target, "built for another repo")
	})
	t.Run("not a database", func(t *testing.T) {
		e, target := setupMoved(t)
		os.WriteFile(e.dbPath, []byte("garbage, not sqlite"), 0o644)
		untouched(t, e, target, "was not moved")
	})
	t.Run("CODE_INDEX_DB set", func(t *testing.T) {
		e, target := setupMoved(t)
		t.Setenv("CODE_INDEX_DB", filepath.Join(realDir(t), "env.sqlite"))
		if _, _, errw := cli(t, "stats"); strings.Contains(errw, "moved") || strings.Contains(errw, "not moved") {
			t.Errorf("a per-process override must not move the repo's index: %s", errw)
		}
		if !exists(e.dbPath) || exists(target) {
			t.Error("moved")
		}
	})
}

// Both databases exist: nothing is moved, doctor reports the old one.
func TestDoctorReportsAnOrphanedDefaultDatabase(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "other.sqlite"}})
	os.WriteFile(filepath.Join(e.root, ".index", "other.sqlite"), nil, 0o644) // an empty database
	st, err := store.Open(filepath.Join(e.root, ".index", "other.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	_, out, _ := cli(t, "doctor")
	if !strings.Contains(out, "WARN  orphaned database") || !strings.Contains(out, e.dbPath) {
		t.Errorf("doctor:\n%s", out)
	}
	if !exists(e.dbPath) {
		t.Error("the old database was moved or deleted")
	}
	if _, out, _ := cli(t, "stats", "--brief"); !strings.Contains(out, "an older index is left at") {
		t.Errorf("stats --brief:\n%s", out)
	}
}

// Rule 5: a database elsewhere in the repo keeps git status clean; .gitignore is untouched.
func TestInRepoDatabaseIsExcluded(t *testing.T) {
	needGit(t)
	e := setup(t, "")
	gitRun(t, e.root, "init", "-q")
	os.WriteFile(filepath.Join(e.root, ".gitignore"), []byte("*.log\n"), 0o644)
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "cache/idx.sqlite"}})
	_, out, errw := cli(t, "index", e.root, "--quiet")
	if !strings.Contains(out, "added the database and its lock files") {
		t.Errorf("index output: %q %q", out, errw)
	}
	st := statusOf(t, e.root)
	for _, bad := range []string{"cache/", "idx.sqlite", "index.lock", ".index"} {
		if strings.Contains(st, bad) {
			t.Errorf("git status shows %s:\n%s", bad, st)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(e.root, ".gitignore")); string(b) != "*.log\n" {
		t.Errorf(".gitignore changed: %q", b)
	}
	if out := mustOK(t, "doctor"); !strings.Contains(out, "inside the repo and ignored by git") {
		t.Errorf("doctor:\n%s", out)
	}
	// a second run adds nothing
	if _, out, _ := cli(t, "index", e.root, "--quiet"); strings.Contains(out, "added the database") {
		t.Errorf("second run: %q", out)
	}
}

// The hook's first index also excludes it.
func TestAutoCreateExcludesAnInRepoDatabase(t *testing.T) {
	e := gitEnv(t)
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "cache/idx.sqlite"}})
	if code, out, errw, _ := reexec(t, "", "index", "--hook", "--status"); code != 0 || !exists(filepath.Join(e.root, "cache", "idx.sqlite")) {
		t.Fatalf("hook: %d %q %q", code, out, errw)
	}
	if st := gitRun(t, e.root, "status", "--short", "-uall"); strings.Contains(st, "cache/") || strings.Contains(st, "lock") {
		t.Errorf("git status:\n%s", st)
	}
}

// F with real vectors and summaries (fake embedder and summarizer servers): they travel with the file.
func TestMoveKeepsVectorsAndSummaries(t *testing.T) {
	emb := embedtest.New(64, "fake")
	defer emb.Close()
	sum := summarizetest.New("sum-model")
	defer sum.Close()
	e := setup(t, emb.URL)
	writeSummarize(t, e, sum.URL, nil)
	mustOK(t, "index", e.root, "--embed", "--summarize", "--quiet")
	before := countsOf(t)
	if !regexp.MustCompile(`embedded [1-9]\d*, pending 0`).MatchString(before) || !regexp.MustCompile(`summaries:   done [1-9]\d*, pending 0`).MatchString(before) || !strings.Contains(before, "(64 dims)") {
		t.Fatalf("the fixture has no vectors and summaries to carry:\n%s", before)
	}
	t.Logf("stats before the move:\n%s", before)
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "other.sqlite"}})
	_, _, errw := cli(t, "index", e.root, "--quiet")
	if !strings.Contains(errw, "moved the index") {
		t.Fatalf("no move note: %s", errw)
	}
	after := countsOf(t)
	t.Logf("stats after the move:\n%s", after)
	if after != before {
		t.Errorf("vectors, summaries or counts changed")
	}
	if out := mustOK(t, "search", "function that returns a widget by name", "--k", "3"); !strings.HasSuffix(strings.TrimSpace(out), "route: vector+body") {
		t.Errorf("vector search after the move:\n%s", out)
	}
	if sum.Calls.Load() == 0 {
		t.Error("the fixture never summarized")
	}
}

// doctor lists the files it read, and nothing else.
func TestDoctorFilesReadAreFiles(t *testing.T) {
	e := setup(t, "")
	_, out, _ := cli(t, "doctor", "--no-index")
	want := "1 language(s), nothing discovered; files read: " + e.cfgPath
	if !strings.Contains(out, want) {
		t.Errorf("doctor config line, want %q in:\n%s", want, out)
	}
}

// A move by the index run into the repo keeps git status clean (a read command moves nothing).
func TestMoveByIndexExcludesTheNewLocation(t *testing.T) {
	needGit(t)
	e := setup(t, "")
	gitRun(t, e.root, "init", "-q")
	mustOK(t, "index", e.root, "--quiet")
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "cache/idx.sqlite"}})
	_, _, errw := cli(t, "index", e.root, "--quiet")
	if !strings.Contains(errw, "moved the index") {
		t.Fatalf("no move: %s", errw)
	}
	mustOK(t, "stats") // creates the lock files next to the moved database
	if st := statusOf(t, e.root); strings.Contains(st, "cache/") || strings.Contains(st, ".index") {
		t.Errorf("git status after a move by search:\n%s", st)
	}
}

// --probe decides only: it moves nothing, and an adoptable default counts as an index.
func TestProbeDoesNotMoveAndCountsTheDefaultIndex(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "other.sqlite"}})
	_, out, _, _ := reexec(t, "", "index", "--hook", "--probe")
	if !strings.Contains(out, `"state":"indexed"`) {
		t.Errorf("probe: %s", out)
	}
	if !exists(e.dbPath) || exists(filepath.Join(e.root, ".index", "other.sqlite")) {
		t.Error("the probe moved the database")
	}
}

// A refusal that may pass by itself (a lock) must not be followed by a fresh database at the target.
func TestBusyOldIndexBlocksANewOneAtTheTarget(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": "other.sqlite"}})
	target := filepath.Join(e.root, ".index", "other.sqlite")
	l, err := filelock.Try(filepath.Join(e.root, ".index", "embed.lock"))
	if err != nil {
		t.Fatal(err)
	}
	code, out, errw, _ := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "skipped") || !strings.Contains(out, "not creating a new one") || !strings.Contains(out, "embed.lock is held") {
		t.Errorf("hook: %d %q %q", code, out, errw)
	}
	if code, _, errw := cli(t, "index", e.root, "--quiet"); code != 1 || !strings.Contains(errw, "not creating") {
		t.Errorf("manual index: %d %s", code, errw)
	}
	if exists(target) || !exists(e.dbPath) {
		t.Fatalf("target=%v old=%v", exists(target), exists(e.dbPath))
	}
	l.Release()
	// once the lock is gone the next run moves the index and refreshes it
	code, out, errw, _ = reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !exists(target) || exists(e.dbPath) || !strings.Contains(errw+out, "moved the index") {
		t.Errorf("after the lock: %d %q %q target=%v old=%v", code, out, errw, exists(target), exists(e.dbPath))
	}
}

// An index under the name releases up to v0.5.0 used is renamed to the new default
// once, with its side files, and nothing is left behind.
func TestLegacyDefaultNameIsRenamedOnce(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, workspace.DirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, workspace.LegacyDBName))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	db := defaultDB(root)
	if !adoptable(root, db) {
		t.Fatal("legacy index not adoptable")
	}
	a := adoptDefaultDB(root, db)
	if len(a.Notes) != 1 || !strings.Contains(a.Notes[0], "default database is now code.db") {
		t.Fatalf("notes = %v", a.Notes)
	}
	if _, err := os.Stat(db); err != nil {
		t.Fatalf("code.db missing: %v", err)
	}
	if _, err := os.Stat(legacyDB(root)); err == nil {
		t.Fatal("legacy file left behind")
	}
	if again := adoptDefaultDB(root, db); len(again.Notes) != 0 || adoptable(root, db) {
		t.Fatalf("second run acted: %v", again.Notes)
	}
}

// The legacy .Wammy directory is renamed to .index once with everything in it
// (database under either name, config.json); a database path inside it is left alone.
func TestLegacyDirIsRenamedOnce(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, workspace.LegacyDirName)
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(old, workspace.LegacyDBName))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	os.WriteFile(filepath.Join(old, "config.json"), []byte(`{}`), 0o600)
	a := adoptDefaultDB(root, defaultDB(root))
	if len(a.Notes) != 2 || !strings.Contains(a.Notes[0], "index directory is now .index") || !strings.Contains(a.Notes[1], "default database is now code.db") {
		t.Fatalf("notes = %v", a.Notes)
	}
	for _, f := range []string{"code.db", "config.json"} {
		if _, err := os.Stat(filepath.Join(root, workspace.DirName, f)); err != nil {
			t.Errorf("%s missing: %v", f, err)
		}
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("legacy directory left behind")
	}
	if again := adoptDefaultDB(root, defaultDB(root)); len(again.Notes) != 0 {
		t.Errorf("second run acted: %v", again.Notes)
	}
}

func TestLegacyDirStaysWhenDBPathIsInsideIt(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, workspace.LegacyDirName)
	os.MkdirAll(old, 0o700)
	mine := filepath.Join(old, "mine.sqlite")
	os.WriteFile(mine, nil, 0o600)
	if a := migrateDir(root, mine); len(a.Notes) != 0 || a.Transient {
		t.Fatalf("moved the user's own path: %v", a.Notes)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Fatal(err)
	}
}
