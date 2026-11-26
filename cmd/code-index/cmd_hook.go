package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/workspace"
)

// hookStdin is where --stdin-hook reads the hook JSON (replaced by tests).
var hookStdin io.Reader = os.Stdin

// hookStdinTimeout bounds the wait for the hook JSON: a hook started without a
// pipe must not hang the host.
const hookStdinTimeout = 300 * time.Millisecond

// The two kinds of automatic run: a session start and a file edit.
const (
	eventSession = "session"
	eventEdit    = "edit"
)

// editTools are the Claude Code tools whose PostToolUse starts an edit run.
var editTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

// hookInput is the subset of Claude Code's hook JSON that index --hook reads:
// every event carries cwd and hook_event_name; PostToolUse adds tool_name and
// tool_input (file_path for Edit, Write and MultiEdit, notebook_path for
// NotebookEdit).
type hookInput struct {
	CWD           string `json:"cwd"`
	HookEventName string `json:"hook_event_name"`
	ToolName      string `json:"tool_name"`
	ToolInput     struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
	} `json:"tool_input"`
}

// autoState is <db dir>/auto.json: what the last automatic run did. It is the
// debounce state, shared by every process that works on the repo, and what
// doctor reports.
type autoState struct {
	StartedMS  int64  `json:"started_ms"`
	FinishedMS int64  `json:"finished_ms"`
	Outcome    string `json:"outcome"` // running, ok, partial, deadline, failed
	Summary    string `json:"summary,omitempty"`
}

func autoStatePath(dbPath string) string { return filepath.Join(filepath.Dir(dbPath), "auto.json") }
func autoLockPath(dbPath string) string  { return filepath.Join(filepath.Dir(dbPath), "auto.lock") }

func readAutoState(dbPath string) (autoState, bool) {
	var s autoState
	b, err := os.ReadFile(autoStatePath(dbPath))
	if err != nil || json.Unmarshal(b, &s) != nil {
		return autoState{}, false
	}
	return s, true
}

func writeAutoState(dbPath string, s autoState) error {
	b, _ := json.Marshal(s)
	p := autoStatePath(dbPath)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// readHookInput reads one JSON value from r, giving up after hookStdinTimeout.
func readHookInput(r io.Reader) (hookInput, error) {
	type res struct {
		in  hookInput
		err error
	}
	ch := make(chan res, 1)
	go func() {
		var in hookInput
		err := json.NewDecoder(r).Decode(&in)
		ch <- res{in, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return hookInput{}, fmt.Errorf("hook input: %w", r.err)
		}
		return r.in, nil
	case <-time.After(hookStdinTimeout):
		return hookInput{}, errors.New("hook input: timed out waiting for stdin")
	}
}

// hookDir is the directory an automatic run is about: the directory of the
// edited file when the hook names one, else the hook's cwd, else dir.
func hookDir(in hookInput, dir string) string {
	if in.CWD != "" {
		dir = in.CWD
	}
	f := in.ToolInput.FilePath
	if f == "" {
		f = in.ToolInput.NotebookPath
	}
	if f == "" {
		return dir
	}
	if !filepath.IsAbs(f) {
		f = filepath.Join(dir, f)
	}
	// the nearest directory that exists: a Write may create new folders
	for d := filepath.Dir(f); ; d = filepath.Dir(d) {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			return d
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

// cmdIndexHook is `index --hook`: the entry point of the automatic runs. It is
// safe to fire often and from several sessions at once, prints nothing on
// stdout unless asked (--status), never prompts and exits 0 whatever happens,
// except for an invalid configuration (exit 1: the one failure the user must
// see; a run that merely failed or hit its deadline is a note on stderr).
func cmdIndexHook(pos []string, stdinHook bool, event string, status bool, out, errw io.Writer) (code int) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(errw, "index --hook: panic: %v\n%s", r, debug.Stack())
			code = 0
		}
	}()
	say := func(format string, a ...any) {
		if status {
			fmt.Fprintf(out, "code-index: "+format+"\n", a...)
		}
	}
	skip := func(format string, a ...any) int {
		say("skipped: "+format, a...)
		return 0
	}
	if event != eventSession && event != eventEdit {
		fmt.Fprintf(errw, "index --hook: --event must be %s or %s, got %q; nothing was done\n", eventSession, eventEdit, event)
		return 0 // a hook never fails the host over its own arguments
	}
	dir := "."
	if len(pos) == 1 {
		dir = pos[0]
	}
	if wd, err := os.Getwd(); err == nil && !filepath.IsAbs(dir) {
		dir = filepath.Join(wd, dir)
	}
	if stdinHook {
		in, err := readHookInput(hookStdin)
		if err != nil {
			fmt.Fprintf(errw, "index --hook: %v; using the working directory\n", err)
		} else {
			switch in.HookEventName {
			case "SessionStart":
				event = eventSession
			case "PostToolUse":
				event = eventEdit
				if in.ToolName != "" && !editTools[in.ToolName] {
					return skip("%s is not a file-editing tool", in.ToolName)
				}
			case "":
			default:
				return skip("hook event %s starts no run", in.HookEventName)
			}
			dir = hookDir(in, dir)
		}
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return skip("%s is not a directory", dir)
	}
	root := workspace.FindIndexed(dir)
	cfg, _, notes, err := loadConfig(root)
	if err != nil {
		fmt.Fprintf(errw, "index --hook: %v\n", err)
		return 1
	}
	for _, n := range notes {
		fmt.Fprintf(errw, "index --hook: note: %s\n", n)
	}
	switch {
	case cfg.Index.Auto == config.AutoOff:
		return skip("index.auto is off")
	case cfg.Index.Auto == config.AutoSession && event == eventEdit:
		return skip("index.auto is %q: edits start no run", config.AutoSession)
	case len(cfg.Languages) == 0:
		return skip("no languages configured")
	}
	dbPath := workspace.DBPath(root, homeDir(), cfg.Paths.DB, os.Getenv)
	if _, err := os.Stat(dbPath); err != nil {
		return skip("%s has no index yet (run `code-index index` there once)", root)
	}

	// auto.lock serializes the decision (debounce check and state write) and
	// the run across processes; a second caller returns at once.
	lock, err := filelock.Try(autoLockPath(dbPath))
	if errors.Is(err, filelock.ErrLocked) {
		return skip("another automatic run is in progress")
	}
	if err != nil {
		fmt.Fprintf(errw, "index --hook: %v\n", err)
		return 0
	}
	defer lock.Release()

	now := time.Now()
	debounce := time.Duration(cfg.Index.AutoDebounceMS) * time.Millisecond
	if prev, ok := readAutoState(dbPath); ok {
		last := max(prev.StartedMS, prev.FinishedMS)
		if since := now.Sub(time.UnixMilli(last)); since >= 0 && since < debounce {
			// Edits that land inside the window must not be lost: wait out the
			// rest of it, holding auto.lock (other callers still return at
			// once), then run once for all of them. A remainder longer than the
			// deadline is not waited for.
			wait := debounce - since
			if wait > time.Duration(cfg.Index.AutoDeadlineS)*time.Second {
				return skip("the last automatic run was %s ago (index.auto_debounce_ms %d)", since.Round(time.Millisecond), cfg.Index.AutoDebounceMS)
			}
			fmt.Fprintf(errw, "index --hook: note: waiting %s for the debounce window (index.auto_debounce_ms %d) to end\n", wait.Round(time.Millisecond), cfg.Index.AutoDebounceMS)
			wctx, wstop := signal.NotifyContext(context.Background(), stopSignals()...)
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-wctx.Done():
				t.Stop()
				wstop()
				return 0
			}
			wstop()
			now = time.Now()
		}
	}
	st := autoState{StartedMS: now.UnixMilli(), Outcome: "running"}
	_ = writeAutoState(dbPath, st)
	finish := func(outcome, summary string) {
		st.Outcome, st.Summary, st.FinishedMS = outcome, summary, time.Now().UnixMilli()
		_ = writeAutoState(dbPath, st)
	}

	deadline := time.Duration(cfg.Index.AutoDeadlineS) * time.Second
	ctx, stop := signal.NotifyContext(context.Background(), stopSignals()...)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	store1, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintf(errw, "index --hook: open database: %v\n", err)
		finish("failed", err.Error())
		return 0
	}
	defer store1.Close()

	res, err := indexer.Run(ctx, store1, cfg, indexer.Options{Root: root})
	switch {
	case errors.Is(err, indexer.ErrLocked):
		// a manual run is working: it makes this one unnecessary
		finish("skipped", "a manual index run holds the lock")
		return skip("an index run holds the lock")
	case errors.Is(err, context.DeadlineExceeded):
		msg := fmt.Sprintf("deadline of %ds reached (index.auto_deadline_s); the next run continues", cfg.Index.AutoDeadlineS)
		fmt.Fprintf(errw, "index --hook: %s\n", msg)
		finish("deadline", msg)
		say("%s", msg)
		return 0
	case err != nil:
		fmt.Fprintf(errw, "index --hook: %v\n", err)
		finish("failed", err.Error())
		say("failed: %v", err)
		return 0
	}
	for _, n := range res.Notes {
		fmt.Fprintf(errw, "index --hook: note: %s\n", n)
	}
	for _, l := range sortedKeys(res.LangErrors) {
		fmt.Fprintf(errw, "index --hook: language %s unusable: %s\n", l, res.LangErrors[l])
	}
	for _, fe := range res.FileErrors {
		fmt.Fprintf(errw, "index --hook: failed %s\n", fe)
	}
	summary := fmt.Sprintf("indexed %d file(s), %d unchanged, %d deleted, %d failed (%s)", res.Indexed, res.Unchanged, res.Deleted, res.Failed, res.Elapsed.Round(time.Millisecond))
	outcome := "ok"
	if res.Failed > 0 || len(res.LangErrors) > 0 {
		outcome = "partial"
	}
	// Embedding and summarizing only when config.json says so; the daily caps,
	// per-run caps and locks of the manual commands apply unchanged.
	if *cfg.Index.AutoEmbed && cfg.EmbedEnabled() {
		runEmbed(ctx, store1, cfg, io.Discard, errw)
	}
	if *cfg.Index.AutoSummarize {
		runSummarize(ctx, store1, root, cfg, sumOpts{quiet: true, label: "the whole index"}, io.Discard, errw)
	}
	finish(outcome, summary)
	say("%s", summary)
	return 0
}

// hookArgsPresent reports whether args ask for hook mode, so a flag error in a
// hook command line still exits 0.
func hookArgsPresent(args []string) bool {
	for _, a := range args {
		if a == "--hook" || a == "-hook" || strings.HasPrefix(a, "--hook=") {
			return true
		}
	}
	return false
}
