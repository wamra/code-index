package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/summarizetest"
)

// gitEnv is a fresh git repository holding the PowerShell fixture, with a
// central config file (fake language server) that has never been used to index it.
func gitEnv(t *testing.T) env {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	e := setupOpts(t, "", "")
	gitRun(t, e.root, "init", "-q")
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1}})
	return e
}

// snapshot maps every file under dir to its content hash; skip names top-level
// directories left out.
func snapshot(t *testing.T, dir string, skip ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		for _, s := range skip {
			if rel == s {
				return fs.SkipDir
			}
		}
		if !d.IsDir() {
			b, _ := os.ReadFile(p)
			h := sha256.Sum256(b)
			out[filepath.ToSlash(rel)] = hex.EncodeToString(h[:])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func changed(before, after map[string]string) []string {
	var d []string
	for k, v := range after {
		if before[k] != v {
			d = append(d, k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			d = append(d, k)
		}
	}
	sort.Strings(d)
	return d
}

func TestAutoCreateBuildsTheFirstIndexAndTouchesOnlyTheExcludeFile(t *testing.T) {
	e := gitEnv(t)
	srcBefore := snapshot(t, e.root, ".git", ".Wammy")
	gitBefore := snapshot(t, filepath.Join(e.root, ".git"))
	code, out, errw, _ := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "building the first index") || !strings.Contains(out, "indexed 5 file(s)") {
		t.Fatalf("first run: %d %q %q", code, out, errw)
	}
	if !exists(e.dbPath) || !isIndexed(t, "Get-Widget") {
		t.Fatal("the first automatic run did not create a usable index")
	}
	if d := changed(srcBefore, snapshot(t, e.root, ".git", ".Wammy")); len(d) != 0 {
		t.Errorf("files outside .git and .Wammy changed: %v", d)
	}
	if d := changed(gitBefore, snapshot(t, filepath.Join(e.root, ".git"))); strings.Join(d, ",") != "info/exclude" {
		t.Errorf("inside .git only info/exclude may change, got %v", d)
	}
	if st := gitRun(t, e.root, "status", "--short"); strings.Contains(st, ".Wammy") {
		t.Errorf("git status lists .Wammy:\n%s", st)
	}
	// a second call is a quiet no-op
	code, out, _, _ = reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "indexed 0 file(s)") || strings.Contains(out, "first index") {
		t.Errorf("second run: %d %q", code, out)
	}
}

func TestAutoCreateGuardRails(t *testing.T) {
	skipped := func(t *testing.T, root, wantReason string, extraEnv ...string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "index", "--hook", "--status")
		cmd.Dir = root
		cmd.Env = append(append(os.Environ(), "CODE_INDEX_TEST_CLI=1"), extraEnv...)
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("hook: %v", err)
		}
		if !strings.Contains(string(b), "skipped") || !strings.Contains(string(b), wantReason) {
			t.Errorf("want a skip mentioning %q, got %q", wantReason, b)
		}
		if exists(filepath.Join(root, ".Wammy")) || exists(e2db(root)) {
			t.Error("an index directory was created")
		}
	}
	t.Run("not a git repository", func(t *testing.T) {
		e := setupOpts(t, "", "")
		patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1}})
		skipped(t, e.root, "not a git repository")
	})
	t.Run("no candidate files", func(t *testing.T) {
		e := gitEnv(t)
		for _, f := range []string{"lib.ps1", "Widgets"} {
			os.RemoveAll(filepath.Join(e.root, f))
		}
		filepath.WalkDir(e.root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && (strings.HasSuffix(p, ".ps1") || strings.HasSuffix(p, ".psm1") || strings.HasSuffix(p, ".psd1")) {
				os.Remove(p)
			}
			return nil
		})
		os.WriteFile(filepath.Join(e.root, "notes.txt"), []byte("x"), 0o644)
		skipped(t, e.root, "no file of a configured language")
	})
	t.Run("auto_create false", func(t *testing.T) {
		e := gitEnv(t)
		patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_create": false}})
		skipped(t, e.root, "index.auto_create is off")
	})
	t.Run("CODE_INDEX_AUTO_CREATE=0", func(t *testing.T) {
		e := gitEnv(t)
		skipped(t, e.root, "index.auto_create is off", "CODE_INDEX_AUTO_CREATE=0")
	})
	t.Run("auto off", func(t *testing.T) {
		e := gitEnv(t)
		patchConfig(t, e, map[string]any{"index": map[string]any{"auto": "off", "auto_debounce_ms": 1}})
		skipped(t, e.root, "index.auto is off")
	})
	t.Run("repo root is HOME", func(t *testing.T) {
		e := gitEnv(t)
		t.Setenv("HOME", e.root)
		t.Setenv("USERPROFILE", e.root)
		skipped(t, e.root, "the repo root is the home directory")
	})
	t.Run("a directory inside a non-git HOME is not a repo", func(t *testing.T) {
		e := setupOpts(t, "", "")
		sub := filepath.Join(e.root, "sub")
		os.MkdirAll(sub, 0o755)
		os.WriteFile(filepath.Join(sub, "a.ps1"), []byte("function A {}\n"), 0o644)
		skipped(t, sub, "not a git repository")
	})
}

// e2db is the default database path for root (a guard against a created index in the repo).
func e2db(root string) string { return filepath.Join(root, ".Wammy", "code.sqlite") }

func TestAutoCreateDeadlineLeavesAUsableIndexTheNextRunCompletes(t *testing.T) {
	e := gitEnv(t)
	slow := map[string]any{"powershell": map[string]any{
		"command": os.Args[0], "args": []string{"-test.run=^$"},
		"env":        map[string]string{"CODE_INDEX_FAKE_LSP_SERVE": "1", "CODE_INDEX_FAKE_LSP": "initdelay=2500"},
		"extensions": []string{".ps1", ".psm1", ".psd1"}, "language_id": "powershell",
		"startup_timeout_s": 20, "request_timeout_s": 10,
	}}
	fast := map[string]any{"powershell": map[string]any{
		"command": os.Args[0], "args": []string{"-test.run=^$"},
		"env":        map[string]string{"CODE_INDEX_FAKE_LSP_SERVE": "1", "CODE_INDEX_FAKE_LSP": ""},
		"extensions": []string{".ps1", ".psm1", ".psd1"}, "language_id": "powershell",
		"startup_timeout_s": 20, "request_timeout_s": 10,
	}}
	patchConfig(t, e, map[string]any{"languages": slow, "index": map[string]any{"auto_debounce_ms": 1, "auto_deadline_s": 1}})
	code, out, errw, took := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "deadline of 1s reached") {
		t.Fatalf("deadline: %d %q %q", code, out, errw)
	}
	if took > 30e9 {
		t.Errorf("a 1s deadline took %s", took)
	}
	// the interrupted run left a database that opens and answers
	if !exists(e.dbPath) {
		t.Fatal("no database after the interrupted first run")
	}
	if c, _, errw := cli(t, "stats", "--brief"); c != 0 {
		t.Fatalf("stats on the partial index: %d %q", c, errw)
	}
	if isIndexed(t, "Get-Widget") {
		t.Error("nothing should be indexed yet")
	}
	if st, _ := readAutoState(e.dbPath); st.Outcome != "deadline" {
		t.Errorf("state: %+v", st)
	}
	patchConfig(t, e, map[string]any{"languages": fast, "index": map[string]any{"auto_debounce_ms": 1}})
	code, out, errw, _ = reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "indexed 5 file(s)") || strings.Contains(out, "first index") || !isIndexed(t, "Get-Widget") {
		t.Fatalf("the next run must complete the index: %d %q %q", code, out, errw)
	}
}

func TestAutoCreateTrustRule(t *testing.T) {
	t.Run("an untrusted repo file cannot force it on", func(t *testing.T) {
		e := gitEnv(t)
		patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_create": false}})
		writeRepoFile(t, e.root, map[string]any{"index": map[string]any{"auto_create": true}})
		code, out, errw, _ := reexec(t, "", "index", "--hook", "--status")
		if code != 0 || !strings.Contains(out, "index.auto_create is off") || !strings.Contains(errw, "ignored index.auto_create true") || exists(e.dbPath) {
			t.Fatalf("%d %q %q", code, out, errw)
		}
	})
	t.Run("an untrusted repo file can switch it off", func(t *testing.T) {
		e := gitEnv(t)
		writeRepoFile(t, e.root, map[string]any{"index": map[string]any{"auto_create": false}})
		code, out, _, _ := reexec(t, "", "index", "--hook", "--status")
		if code != 0 || !strings.Contains(out, "index.auto_create is off") || exists(e.dbPath) {
			t.Fatalf("%d %q", code, out)
		}
	})
	t.Run("an untrusted repo file that sets only index.ignore keeps it on", func(t *testing.T) {
		e := gitEnv(t)
		writeRepoFile(t, e.root, map[string]any{"index": map[string]any{"ignore": []string{"zzz"}}})
		code, out, _, _ := reexec(t, "", "index", "--hook", "--status")
		if code != 0 || !strings.Contains(out, "indexed 5 file(s)") || !exists(e.dbPath) {
			t.Fatalf("%d %q", code, out)
		}
	})
	t.Run("a trusted repo file can switch it off", func(t *testing.T) {
		e := gitEnv(t)
		trustRepo(t, e)
		writeRepoFile(t, e.root, map[string]any{"index": map[string]any{"auto_create": false}})
		code, out, _, _ := reexec(t, "", "index", "--hook", "--status")
		if code != 0 || !strings.Contains(out, "index.auto_create is off") || exists(e.dbPath) {
			t.Fatalf("%d %q", code, out)
		}
	})
}

func TestAutoCreateNeverEmbedsOrSummarizesUnlessConfigured(t *testing.T) {
	emb := embedtest.New(64, "fake")
	defer emb.Close()
	sum := summarizetest.New("sum-model")
	defer sum.Close()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	e := setupOpts(t, emb.URL, "")
	writeSummarize(t, e, sum.URL, nil)
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1}})
	gitRun(t, e.root, "init", "-q")
	code, out, errw, _ := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "indexed 5 file(s)") || !exists(e.dbPath) {
		t.Fatalf("%d %q %q", code, out, errw)
	}
	if emb.Requests.Load() != 0 || sum.Calls.Load() != 0 {
		t.Fatalf("the first automatic index reached a provider: embed %d summarize %d", emb.Requests.Load(), sum.Calls.Load())
	}
}

func TestHookProbe(t *testing.T) {
	probe := func(t *testing.T, dir string) (state, reason string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "index", "--hook", "--probe")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CODE_INDEX_TEST_CLI=1")
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("probe: %v", err)
		}
		var r struct{ State, Reason string }
		if err := json.Unmarshal([]byte(strings.ToLower(strings.TrimSpace(string(b)))), &r); err != nil {
			t.Fatalf("probe output %q: %v", b, err)
		}
		return r.State, r.Reason
	}
	e := gitEnv(t)
	if s, _ := probe(t, e.root); s != "will_index" {
		t.Errorf("fresh repo with candidates: %q", s)
	}
	if exists(filepath.Join(e.root, ".Wammy")) {
		t.Fatal("a probe created the index directory")
	}
	mustOK(t, "index", e.root, "--quiet")
	if s, _ := probe(t, e.root); s != "indexed" {
		t.Errorf("indexed repo: %q", s)
	}
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto": "off"}})
	if s, _ := probe(t, e.root); s != "indexed" {
		t.Errorf("an index exists, so tools work whatever index.auto says: %q", s)
	}
	plain := realDir(t)
	if s, why := probe(t, plain); s != "none" || why == "" {
		t.Errorf("directory outside a repo: %q %q", s, why)
	}
	// without --hook the flag is a usage error
	if c, _, _ := cli(t, "index", "--probe"); c != 2 {
		t.Errorf("--probe without --hook: %d", c)
	}
}

func TestZeroConfigDiscoversForTheHookAndTheConfigCommand(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	tmp := realDir(t)
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("CODE_INDEX_CONFIG", filepath.Join(tmp, "cfg", "config.json"))
	t.Setenv("CODE_INDEX_DB", "")
	t.Setenv("CODE_INDEX_TEST_FOUND", "gopls")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(tmp, "claude"))
	repo := filepath.Join(tmp, "proj")
	os.MkdirAll(repo, 0o755)
	gitRun(t, repo, "init", "-q")
	os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	t.Chdir(repo)

	out := mustOK(t, "config")
	if !strings.Contains(out, "discovered on this machine") || !strings.Contains(out, `"languages.go": "discovered"`) || !strings.Contains(out, `"gopls"`) {
		t.Errorf("config output:\n%s", out)
	}
	if exists(filepath.Join(tmp, "cfg")) {
		t.Error("the config command wrote a config file")
	}
	if _, out, _ := cli(t, "doctor", "--no-index"); !strings.Contains(out, "no config file at") || !strings.Contains(out, "discovered") {
		t.Errorf("doctor does not say the config is discovered:\n%s", out)
	}
	cmd := exec.Command(os.Args[0], "index", "--hook", "--probe")
	cmd.Env = append(os.Environ(), "CODE_INDEX_TEST_CLI=1")
	b, _ := cmd.Output()
	if !strings.Contains(string(b), `"will_index"`) {
		t.Errorf("probe with a discovered language: %q", b)
	}
	// a file without a languages section still discovers; "languages": {} switches discovery off
	os.MkdirAll(filepath.Join(tmp, "cfg"), 0o755)
	os.WriteFile(filepath.Join(tmp, "cfg", "config.json"), []byte("{}"), 0o644)
	if out := mustOK(t, "config"); !strings.Contains(out, `"_languages": "discovered:`) || !strings.Contains(out, `"gopls"`) {
		t.Errorf("config with a file that has no languages section does not discover:\n%s", out)
	}
	os.WriteFile(filepath.Join(tmp, "cfg", "config.json"), []byte(`{"languages":{}}`), 0o644)
	if out := mustOK(t, "config"); strings.Contains(out, `"languages.go": "discovered"`) || strings.Contains(out, `"gopls"`) || !strings.Contains(out, `"_languages": "off:`) {
		t.Errorf("config with an empty languages section still shows discovery:\n%s", out)
	}
	if _, out, _ := cli(t, "doctor", "--no-index"); !strings.Contains(out, "no language is indexed") {
		t.Errorf("doctor does not say discovery is off:\n%s", out)
	}
	cmd = exec.Command(os.Args[0], "index", "--hook", "--probe")
	cmd.Env = append(os.Environ(), "CODE_INDEX_TEST_CLI=1")
	b, _ = cmd.Output()
	if !strings.Contains(string(b), `"state":"none"`) || !strings.Contains(string(b), "no languages configured") {
		t.Errorf("probe with languages switched off: %q", b)
	}
}

func TestAutoCreateUntrustedRepoFileCannotRaiseAutoOverCentralOff(t *testing.T) {
	e := gitEnv(t)
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto": "off", "auto_debounce_ms": 1}})
	writeRepoFile(t, e.root, map[string]any{"index": map[string]any{"auto": "edit"}})
	code, out, errw, _ := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "index.auto is off") || !strings.Contains(errw, "ignored index.auto") || exists(e.dbPath) {
		t.Fatalf("%d %q %q", code, out, errw)
	}
}

func TestAutoCreateRespectsTheDebounceAndTheLock(t *testing.T) {
	t.Run("debounce on a first run", func(t *testing.T) {
		e := gitEnv(t)
		patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 600000}})
		os.MkdirAll(filepath.Dir(e.dbPath), 0o700)
		if err := writeAutoState(e.dbPath, autoState{StartedMS: time.Now().UnixMilli(), FinishedMS: time.Now().UnixMilli(), Outcome: "deadline"}); err != nil {
			t.Fatal(err)
		}
		code, out, _, _ := reexec(t, "", "index", "--hook", "--status")
		if code != 0 || !strings.Contains(out, "auto_debounce_ms") || exists(e.dbPath) {
			t.Fatalf("%d %q", code, out)
		}
	})
	t.Run("auto.lock held", func(t *testing.T) {
		e := gitEnv(t)
		os.MkdirAll(filepath.Dir(e.dbPath), 0o700)
		l, err := filelock.Try(filepath.Join(filepath.Dir(e.dbPath), "auto.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer l.Release()
		code, out, _, _ := reexec(t, "", "index", "--hook", "--status")
		if code != 0 || !strings.Contains(out, "another automatic run is in progress") || exists(e.dbPath) {
			t.Fatalf("%d %q", code, out)
		}
	})
}

func TestAutoCreateWithPathsDBOutsideTheRepoLeavesTheRepoUntouched(t *testing.T) {
	e := gitEnv(t)
	elsewhere := realDir(t)
	db := filepath.Join(elsewhere, "idx", "c.sqlite")
	patchConfig(t, e, map[string]any{"paths": map[string]any{"db": db}})
	before := snapshot(t, e.root)
	code, out, errw, _ := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "indexed 5 file(s)") || !exists(db) {
		t.Fatalf("%d %q %q", code, out, errw)
	}
	if d := changed(before, snapshot(t, e.root)); len(d) != 0 || exists(filepath.Join(e.root, ".Wammy")) {
		t.Errorf("the repo changed although the database is elsewhere: %v", d)
	}
}
