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
	// EmbedProbe is what the last run found out about the built-in default
	// embedder (provider.Probe*; "" = never asked) and EmbedProbeMS when.
	EmbedProbe   string `json:"embed_probe,omitempty"`
	EmbedProbeMS int64  `json:"embed_probe_ms,omitempty"`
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
func cmdIndexHook(pos []string, stdinHook bool, event string, status, probe bool, out, errw io.Writer) (code int) {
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
	dbPath := workspace.DBPath(root, homeDir(), cfg.Paths.DB, os.Getenv)
	// --probe decides only and runs nothing: it never moves a database, it only counts an adoptable default as an index
	var mv adoption
	if !probe {
		mv = adoptDefaultDB(root, dbPath)
		notes = append(notes, mv.Notes...)
	}
	for _, n := range notes {
		fmt.Fprintf(errw, "index --hook: note: %s\n", n)
		say("note: %s", n)
	}
	_, statErr := os.Stat(dbPath)
	hasIndex := statErr == nil || (probe && adoptable(root, dbPath))
	if probe {
		return hookProbe(root, cfg, hasIndex, notes, out)
	}
	switch {
	case cfg.Index.Auto == config.AutoOff:
		return skip("index.auto is off")
	case cfg.Index.Auto == config.AutoSession && event == eventEdit:
		return skip("index.auto is %q: edits start no run", config.AutoSession)
	case len(cfg.Languages) == 0:
		return skip("no languages configured")
	case mv.Transient:
		return skip("the index at the default location could not be moved to %s yet (it is in use); not creating a new one next to it", dbPath)
	}
	creating := false
	if !hasIndex {
		if why := noAutoCreate(root, cfg); why != "" {
			return skip("%s has no index yet (%s; run `code-index index` there to build it)", root, why)
		}
		// the one place an automatic run makes a directory in a repo: the database's
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			fmt.Fprintf(errw, "index --hook: %v\n", err)
			return 0
		}
		creating = true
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
	prev, hadPrev := readAutoState(dbPath)
	if hadPrev {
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
	st := autoState{StartedMS: now.UnixMilli(), Outcome: "running", EmbedProbe: prev.EmbedProbe, EmbedProbeMS: prev.EmbedProbeMS}
	_ = writeAutoState(dbPath, st)
	finish := func(outcome, summary string) {
		st.Outcome, st.Summary, st.FinishedMS = outcome, summary, time.Now().UnixMilli()
		_ = writeAutoState(dbPath, st)
	}

	deadline := time.Duration(cfg.Index.AutoDeadlineS) * time.Second
	sigCtx, stop := signal.NotifyContext(context.Background(), stopSignals()...)
	defer stop()
	ctx, cancel := context.WithTimeout(sigCtx, deadline)
	defer cancel()

	store1, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintf(errw, "index --hook: open database: %v\n", err)
		finish("failed", err.Error())
		return 0
	}
	defer store1.Close()
	if creating {
		// same as a manual `index`: keep .index/ (or a database elsewhere in the repo) out of git (only .git/info/exclude is written)
		if workspace.InWorkspaceDir(root, dbPath) {
			if p, err := workspace.EnsureExcluded(root); err != nil {
				fmt.Fprintf(errw, "index --hook: could not exclude %s/ from git: %v\n", workspace.DirName, err)
			} else if p != "" {
				fmt.Fprintf(errw, "index --hook: note: added %s/ to %s\n", workspace.DirName, p)
			}
		} else if p, added, err := workspace.EnsureDBExcluded(root, dbPath); err != nil {
			fmt.Fprintf(errw, "index --hook: could not exclude the database from git: %v\n", err)
		} else if p != "" {
			fmt.Fprintf(errw, "index --hook: note: added the database and its lock files (%d entries) to %s\n", len(added), p)
		}
		say("building the first index of %s", root)
	}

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
	registerRepo(root, dbPath, "index --hook", errw)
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
	if res.BodyFilled > 0 {
		summary += fmt.Sprintf("; body text added for %d unchanged file(s)", res.BodyFilled)
	}
	outcome := "ok"
	if res.Failed > 0 || len(res.LangErrors) > 0 {
		outcome = "partial"
	}
	// The summary cache step calls no model, so it runs before the model check and
	// outside both limits: summaries other folders already paid for are reused even
	// when the model is cold or absent. It has a bound of its own.
	cctx, ccancel := context.WithTimeout(sigCtx, cacheStepLimit)
	clause, cerr := indexSummaryCache(cctx, store1, cfg, errw)
	ccancel()
	if cerr != nil {
		fmt.Fprintf(errw, "index --hook: summaries: %v\n", cerr)
		outcome = "partial"
	} else if clause != "" {
		summary += "; " + clause
	}
	// The model of the first stage that has something to send is checked, and loaded
	// when it is cold, before the clock below starts, so a load is not charged to
	// the limit. The stages then find the outcome and do not ask the server again.
	prepareModelStages(sigCtx, store1, cfg)
	// The model stages get their own limit (index.auto_model_s), started now: the
	// re-read above finished inside index.auto_deadline_s and does not use it up.
	mctx, mcancel := context.WithTimeout(sigCtx, time.Duration(cfg.Index.AutoModelS)*time.Second)
	defer mcancel()
	// Embedding (by default with the local embedder, when it is available) and
	// summarizing (only when config.json says so) come after the index, so a
	// first index of a big repo has its symbols and full text before any vector.
	// The daily caps, per-run caps and locks of the manual commands apply unchanged.
	if clause, cut := autoEmbed(mctx, store1, cfg, event, &st, "index --hook", errw); clause != "" {
		summary += "; " + clause
		if cut && outcome == "ok" {
			outcome = "deadline"
		}
	}
	if *cfg.Index.AutoSummarize {
		// the model-stage limit bounds it; a cut or skipped summarize is said in the summary
		if _, _, note := runSummarize(mctx, store1, root, cfg, sumOpts{quiet: true, label: "the whole index"}, io.Discard, errw); note != "" {
			summary += "; " + note
			if mctx.Err() != nil && outcome == "ok" {
				outcome = "deadline"
			}
		}
	}
	if outcome == "deadline" && errors.Is(mctx.Err(), context.DeadlineExceeded) {
		summary += fmt.Sprintf("; the embed and summarize stages reached their limit of %ds (index.auto_model_s)", cfg.Index.AutoModelS)
	}
	finish(outcome, summary)
	say("%s", summary)
	return 0
}

// noAutoCreate says why an automatic run must not build the first index of the
// repo at root, or "" when it may: index.auto_create is on, root is a git
// repo that is neither the home directory nor a filesystem root, and the repo
// holds at least one file of a configured language (a bounded walk that stops
// at the first one, see indexer.HasCandidate).
func noAutoCreate(root string, cfg config.Config) string {
	switch {
	case !*cfg.Index.AutoCreate:
		return "index.auto_create is off"
	case !workspace.IsGitRepo(root):
		return "not a git repository"
	case filepath.Dir(root) == root:
		return "the repo root is a filesystem root"
	case sameDir(root, homeDir()):
		return "the repo root is the home directory"
	case !indexer.HasCandidate(root, cfg, 0):
		return "no file of a configured language"
	}
	return ""
}

// sameDir reports whether a and b are the same directory.
func sameDir(a, b string) bool {
	ca, cb := a, b
	if r, err := filepath.EvalSymlinks(a); err == nil {
		ca = r
	}
	if r, err := filepath.EvalSymlinks(b); err == nil {
		cb = r
	}
	return filepath.Clean(ca) == filepath.Clean(cb)
}

// hookProbe is `index --hook --probe`: it prints whether the repo has an index
// or an automatic run would build one, and runs nothing. notes are the config
// notes (what the trust rule ignored, a database move), so that a caller that
// drops stderr still sees them.
func hookProbe(root string, cfg config.Config, hasIndex bool, notes []string, out io.Writer) int {
	state, reason := "none", ""
	switch {
	case hasIndex:
		state = "indexed"
	case cfg.Index.Auto == config.AutoOff:
		reason = "index.auto is off and the repo has no index"
	case len(cfg.Languages) == 0:
		reason = "no languages configured"
	default:
		if why := noAutoCreate(root, cfg); why != "" {
			reason = why
		} else {
			state = "will_index"
		}
	}
	b, _ := json.Marshal(struct {
		State  string   `json:"state"`
		Reason string   `json:"reason,omitempty"`
		Root   string   `json:"root"`
		Notes  []string `json:"notes,omitempty"`
	}{state, reason, root, notes})
	fmt.Fprintf(out, "%s\n", b)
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
