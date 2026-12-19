package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/summarizetest"
)

// reexec runs the CLI as a separate process (the test binary re-exec'd as
// code-index) with stdin, in the current directory and environment.
func reexec(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string, took time.Duration) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "CODE_INDEX_TEST_CLI=1")
	cmd.Stdin = strings.NewReader(stdin)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	start := time.Now()
	err := cmd.Run()
	took = time.Since(start)
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, o.String(), e.String(), took
}

func hookJSON(t *testing.T, m map[string]any) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// addFunc appends a new function to a fixture file, so an index run has work.
func addFunc(t *testing.T, e env, name string) {
	t.Helper()
	p := filepath.Join(e.root, "Widgets", "Widgets.psm1")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("\nfunction " + name + " {\n    'x'\n}\n"); err != nil {
		t.Fatal(err)
	}
}

func isIndexed(t *testing.T, name string) bool {
	t.Helper()
	code, out, _ := cli(t, "show", name)
	return code == 0 && strings.Contains(out, name)
}

// hookEnv is an indexed workspace whose automatic runs are not debounced.
func hookEnv(t *testing.T, index map[string]any) env {
	t.Helper()
	e := setupOpts(t, "", "")
	if index == nil {
		index = map[string]any{"auto_debounce_ms": 1}
	}
	patchConfig(t, e, map[string]any{"index": index})
	mustOK(t, "index", e.root, "--quiet")
	return e
}

func TestHookIndexesAChangeQuietlyAndNoOpsWhenNothingChanged(t *testing.T) {
	e := hookEnv(t, nil)
	addFunc(t, e, "Get-Gizmo")
	code, out, errw, _ := reexec(t, "", "index", "--hook")
	if code != 0 || out != "" {
		t.Fatalf("--hook must be silent on stdout: code %d out %q err %q", code, out, errw)
	}
	if !isIndexed(t, "Get-Gizmo") {
		t.Fatal("the new function was not indexed by the hook run")
	}
	// --status prints one line; a run with nothing to do indexes nothing
	time.Sleep(5 * time.Millisecond)
	code, out, _, _ = reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "indexed 0 file(s)") || strings.Count(out, "\n") != 1 {
		t.Fatalf("no-op status: %d %q", code, out)
	}
	st, ok := readAutoState(e.dbPath)
	if !ok || st.Outcome != "ok" || st.FinishedMS == 0 {
		t.Errorf("state: %+v %v", st, ok)
	}
}

func TestHookStdinReadsCwdAndTheEditedFile(t *testing.T) {
	e := hookEnv(t, nil)
	other := realDir(t) // the process runs elsewhere; the hook JSON names the repo
	t.Chdir(other)
	addFunc(t, e, "Get-Sprocket")
	edit := hookJSON(t, map[string]any{"cwd": other, "hook_event_name": "PostToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(e.root, "Widgets", "Widgets.psm1")}})
	if code, out, errw, _ := reexec(t, edit, "index", "--hook", "--stdin-hook"); code != 0 || out != "" {
		t.Fatalf("code %d out %q err %q", code, out, errw)
	}
	t.Chdir(e.root)
	if !isIndexed(t, "Get-Sprocket") {
		t.Fatal("the repo of the edited file was not indexed")
	}
	// a file the tool is about to create under a folder that does not exist yet
	if got := hookDir(hookInput{CWD: e.root, ToolInput: struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
	}{FilePath: filepath.Join("new", "deep", "f.ps1")}}, "."); got != e.root {
		t.Errorf("hookDir for a new path = %q, want %q", got, e.root)
	}
	// a tool that edits nothing starts nothing
	addFunc(t, e, "Get-Cog")
	read := hookJSON(t, map[string]any{"cwd": e.root, "hook_event_name": "PostToolUse", "tool_name": "Read"})
	if code, out, _, _ := reexec(t, read, "index", "--hook", "--stdin-hook", "--status"); code != 0 || !strings.Contains(out, "not a file-editing tool") || isIndexed(t, "Get-Cog") {
		t.Errorf("Read tool: %d %q", code, out)
	}
	// SessionStart carries no tool; garbage on stdin falls back to the working directory
	start := hookJSON(t, map[string]any{"cwd": e.root, "hook_event_name": "SessionStart", "source": "startup"})
	if code, _, _, _ := reexec(t, start, "index", "--hook", "--stdin-hook"); code != 0 || !isIndexed(t, "Get-Cog") {
		t.Errorf("SessionStart did not index")
	}
	addFunc(t, e, "Get-Axle")
	if code, _, errw, _ := reexec(t, "{not json", "index", "--hook", "--stdin-hook"); code != 0 || !strings.Contains(errw, "using the working directory") || !isIndexed(t, "Get-Axle") {
		t.Errorf("bad stdin: %d %q", code, errw)
	}
}

func TestHookOutsideARepoDoesNothing(t *testing.T) {
	hookEnv(t, nil)
	elsewhere := realDir(t)
	t.Chdir(elsewhere)
	code, out, _, _ := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "skipped") || !strings.Contains(out, "no index yet") {
		t.Fatalf("outside: %d %q", code, out)
	}
	if exists(filepath.Join(elsewhere, ".index")) {
		t.Error("a hook run outside a repo created an index directory")
	}
	// a never-indexed repo with no file of a configured language is left alone too
	// (one with such files gets its first index: hook_autocreate_test.go)
	repo := realDir(t)
	os.MkdirAll(filepath.Join(repo, ".git"), 0o755)
	os.WriteFile(filepath.Join(repo, "a.txt"), []byte("text\n"), 0o644)
	t.Chdir(repo)
	if code, out, _, _ := reexec(t, "", "index", "--hook", "--status"); code != 0 || !strings.Contains(out, "no index yet") || exists(filepath.Join(repo, ".index")) {
		t.Errorf("unindexed repo: %d %q", code, out)
	}
}

func TestHookAutoOffAndSessionModes(t *testing.T) {
	e := hookEnv(t, map[string]any{"auto": "off", "auto_debounce_ms": 1})
	addFunc(t, e, "Get-Lever")
	if code, out, _, _ := reexec(t, "", "index", "--hook", "--status"); code != 0 || !strings.Contains(out, "index.auto is off") || isIndexed(t, "Get-Lever") {
		t.Fatalf("auto off: %d %q", code, out)
	}
	// the environment overrides the file
	t.Setenv("CODE_INDEX_AUTO", "edit")
	if code, _, _, _ := reexec(t, "", "index", "--hook"); code != 0 || !isIndexed(t, "Get-Lever") {
		t.Fatal("CODE_INDEX_AUTO=edit did not switch the runs on")
	}
	t.Setenv("CODE_INDEX_AUTO", "")

	patchConfig(t, e, map[string]any{"index": map[string]any{"auto": "session", "auto_debounce_ms": 1}})
	addFunc(t, e, "Get-Pulley")
	if code, out, _, _ := reexec(t, "", "index", "--hook", "--event", "edit", "--status"); code != 0 || !strings.Contains(out, "edits start no run") || isIndexed(t, "Get-Pulley") {
		t.Fatalf("session mode, edit event: %d %q", code, out)
	}
	edit := hookJSON(t, map[string]any{"cwd": e.root, "hook_event_name": "PostToolUse", "tool_name": "Write", "tool_input": map[string]any{"file_path": "Widgets/Widgets.psm1"}})
	if code, _, _, _ := reexec(t, edit, "index", "--hook", "--stdin-hook"); code != 0 || isIndexed(t, "Get-Pulley") {
		t.Fatal("session mode ran for a PostToolUse hook")
	}
	if code, _, _, _ := reexec(t, "", "index", "--hook", "--event", "session"); code != 0 || !isIndexed(t, "Get-Pulley") {
		t.Fatal("session mode did not run for a session start")
	}
}

func TestHookDebounceHoldsAcrossProcesses(t *testing.T) {
	e := hookEnv(t, map[string]any{"auto_debounce_ms": 600000})
	addFunc(t, e, "Get-Valve")
	if code, _, _, _ := reexec(t, "", "index", "--hook"); code != 0 || !isIndexed(t, "Get-Valve") {
		t.Fatal("the first run did not index")
	}
	addFunc(t, e, "Get-Piston")
	code, out, _, _ := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "auto_debounce_ms") || isIndexed(t, "Get-Piston") {
		t.Fatalf("second process inside the debounce window: %d %q", code, out)
	}
	// a manual run is unaffected
	mustOK(t, "index", e.root, "--quiet")
	if !isIndexed(t, "Get-Piston") {
		t.Error("manual index did not run")
	}
	// the state is on disk next to the database, so a new process sees it; an
	// old timestamp lets a run through
	st, _ := readAutoState(e.dbPath)
	st.StartedMS, st.FinishedMS = 1, 1
	if err := writeAutoState(e.dbPath, st); err != nil {
		t.Fatal(err)
	}
	addFunc(t, e, "Get-Crank")
	if code, _, _, _ := reexec(t, "", "index", "--hook"); code != 0 || !isIndexed(t, "Get-Crank") {
		t.Error("an expired debounce still blocked the run")
	}
}

func TestHookWaitsOutTheDebounceWindowSoNoEditIsLost(t *testing.T) {
	e := hookEnv(t, map[string]any{"auto_debounce_ms": 1500})
	addFunc(t, e, "Get-Valve")
	if code, _, _, _ := reexec(t, "", "index", "--hook"); code != 0 || !isIndexed(t, "Get-Valve") {
		t.Fatal("the first run did not index")
	}
	addFunc(t, e, "Get-Piston")
	code, out, errw, _ := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "indexed 1 file(s)") || !isIndexed(t, "Get-Piston") {
		t.Fatalf("a call inside the window must run when it ends: %d %q", code, out)
	}
	if !strings.Contains(errw, "waiting") || !strings.Contains(errw, "debounce window") {
		t.Errorf("the call did not say it waited: %q", errw)
	}
}

func TestHookLockHeldReturnsAtOnceWithoutWork(t *testing.T) {
	e := hookEnv(t, nil)
	addFunc(t, e, "Get-Bolt")
	for _, c := range []struct{ name, lockFile string }{{"another hook run", "auto.lock"}, {"a manual index run", "index.lock"}} {
		name, lockFile := c.name, c.lockFile
		t.Run(name, func(t *testing.T) {
			l, err := filelock.Try(filepath.Join(filepath.Dir(e.dbPath), lockFile))
			if err != nil {
				t.Fatal(err)
			}
			defer l.Release()
			code, out, errw, took := reexec(t, "", "index", "--hook", "--status")
			if code != 0 || !strings.Contains(out, "skipped") {
				t.Fatalf("lock held: %d %q %q", code, out, errw)
			}
			t.Logf("lock held (%s): took %s, out %q stderr %q", name, took, out, errw)
			if took > 30*time.Second { // only catches a hang; the text and the untouched index are the assertions
				t.Errorf("took %s with the lock held", took)
			}
			if isIndexed(t, "Get-Bolt") {
				t.Error("work was done although the lock was held")
			}
		})
	}
	if code, _, _, _ := reexec(t, "", "index", "--hook"); code != 0 || !isIndexed(t, "Get-Bolt") {
		t.Error("the run after the locks were released did not index")
	}
}

func TestHookConcurrentCallsRunOnce(t *testing.T) {
	e := setupOpts(t, "", "initdelay=1500")
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1}})
	mustOK(t, "index", e.root, "--quiet")
	addFunc(t, e, "Get-Spring")
	type r struct {
		code int
		out  string
	}
	ch := make(chan r, 2)
	go func() { c, o, _, _ := reexec(t, "", "index", "--hook", "--status"); ch <- r{c, o} }()
	time.Sleep(400 * time.Millisecond)
	c, o, _, took := reexec(t, "", "index", "--hook", "--status")
	if c != 0 || !strings.Contains(o, "another automatic run is in progress") {
		t.Errorf("second concurrent call: %d %q after %s", c, o, took)
	}
	first := <-ch
	if first.code != 0 || !strings.Contains(first.out, "indexed 1 file(s)") {
		t.Errorf("first call: %+v", first)
	}
}

func TestHookDeadlineBoundsTheRun(t *testing.T) {
	e := hookEnv(t, map[string]any{"auto_debounce_ms": 1, "auto_deadline_s": 1})
	// from now on the language server takes 2.5 s to start
	patchConfig(t, e, map[string]any{"languages": map[string]any{"powershell": map[string]any{
		"command": os.Args[0], "args": []string{"-test.run=^$"},
		"env":        map[string]string{"CODE_INDEX_FAKE_LSP_SERVE": "1", "CODE_INDEX_FAKE_LSP": "initdelay=2500"},
		"extensions": []string{".ps1", ".psm1", ".psd1"}, "language_id": "powershell",
		"startup_timeout_s": 20, "request_timeout_s": 10,
	}}})
	addFunc(t, e, "Get-Slow")
	code, out, errw, took := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "deadline of 1s reached") {
		t.Fatalf("deadline: %d %q %q", code, out, errw)
	}
	if took > 30*time.Second {
		t.Errorf("a 1s deadline took %s", took)
	}
	if isIndexed(t, "Get-Slow") {
		t.Error("the file was indexed although the deadline fired first")
	}
	if st, _ := readAutoState(e.dbPath); st.Outcome != "deadline" {
		t.Errorf("state: %+v", st)
	}
}

func TestHookInvalidConfigIsTheOnlyFailure(t *testing.T) {
	e := hookEnv(t, nil)
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto": "always"}})
	code, _, errw, _ := reexec(t, "", "index", "--hook")
	if code != 1 || !strings.Contains(errw, "index.auto must be") {
		t.Errorf("invalid value: %d %q", code, errw)
	}
	os.WriteFile(e.cfgPath, []byte("{not json"), 0o644)
	if code, _, errw, _ := reexec(t, "", "index", "--hook"); code != 1 || errw == "" {
		t.Errorf("broken file: %d %q", code, errw)
	}
	// a flag error on a hook command line still exits 0
	if code, _, _, _ := reexec(t, "", "index", "--hook", "--no-such-flag"); code != 0 {
		t.Errorf("bad flag in hook mode: %d", code)
	}
	if code, _, _, _ := reexec(t, "", "index", "--hook", "--event", "bogus"); code != 0 {
		t.Errorf("bad --event in hook mode: %d", code)
	}
	if code, _, _, _ := reexec(t, "", "index", "--hook", "a", "b"); code != 0 {
		t.Errorf("two paths in hook mode: %d", code)
	}
	if code, _, _, _ := reexec(t, "", "index", "--status"); code != 2 {
		t.Errorf("--status without --hook: %d", code)
	}
}

func TestHookEmbedsAndSummarizesOnlyWhenConfigured(t *testing.T) {
	emb := embedtest.New(64, "fake")
	defer emb.Close()
	sum := summarizetest.New("sum-model")
	defer sum.Close()
	e := setupOpts(t, emb.URL, "")
	writeSummarize(t, e, sum.URL, nil)
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1}})
	mustOK(t, "index", e.root, "--quiet")
	embedded, summarized := emb.Requests.Load(), sum.Calls.Load()

	// default: neither (the fake servers count every hit)
	patchConfigEmbed(t, e)
	addFunc(t, e, "Get-Washer")
	if code, _, _, _ := reexec(t, "", "index", "--hook"); code != 0 || !isIndexed(t, "Get-Washer") {
		t.Fatal("hook run failed")
	}
	if emb.Requests.Load() != embedded || sum.Calls.Load() != summarized {
		t.Fatalf("the default hook run reached a provider: embed %d->%d summarize %d->%d", embedded, emb.Requests.Load(), summarized, sum.Calls.Load())
	}

	// an untrusted repo file cannot switch them on
	writeRepoFile(t, e.root, map[string]any{"index": map[string]any{"auto_embed": true, "auto_summarize": true}})
	addFunc(t, e, "Get-Nut")
	code, _, errw, _ := reexec(t, "", "index", "--hook")
	if code != 0 || !strings.Contains(errw, "ignored index.auto_embed") || emb.Requests.Load() != embedded || sum.Calls.Load() != summarized {
		t.Fatalf("untrusted repo file: %d %q embed %d summarize %d", code, errw, emb.Requests.Load(), sum.Calls.Load())
	}
	os.Remove(filepath.Join(e.root, ".index", "config.json"))

	// the central file can
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_embed": true}})
	addFunc(t, e, "Get-Rivet")
	if code, _, errw, _ := reexec(t, "", "index", "--hook"); code != 0 || emb.Requests.Load() == embedded || sum.Calls.Load() != summarized {
		t.Fatalf("auto_embed: %d %q embed %d->%d summarize %d->%d", code, errw, embedded, emb.Requests.Load(), summarized, sum.Calls.Load())
	}
	// auto_embed stays on: summarizing waits while chunks are waiting to be embedded
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_embed": true, "auto_summarize": true}})
	addFunc(t, e, "Get-Pin")
	if code, _, errw, _ := reexec(t, "", "index", "--hook"); code != 0 || sum.Calls.Load() == summarized {
		t.Fatalf("auto_summarize: %d %q summarize %d->%d", code, errw, summarized, sum.Calls.Load())
	}
}

// patchConfigEmbed is a no-op marker that the embed section written by setup is kept.
func patchConfigEmbed(t *testing.T, e env) {
	t.Helper()
	b, _ := os.ReadFile(e.cfgPath)
	if !strings.Contains(string(b), `"embed"`) || !strings.Contains(string(b), `"summarize"`) {
		t.Fatal("the config lacks the embed or summarize section")
	}
}
