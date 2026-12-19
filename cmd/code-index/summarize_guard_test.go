package main

import (
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/summarizetest"
)

func TestSummarizeBudgetStopsBetweenItemsAndExitsZero(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	srv.OnCall = func() { time.Sleep(80 * time.Millisecond) }
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	total := pending(t, mustOK(t, "summarize", "--dry-run"), "function") + pending(t, mustOK(t, "summarize", "--dry-run"), "chunk")

	out := mustOK(t, "summarize", "--budget", "200ms", "--quiet")
	want := "summarize: stopped at the budget of 200ms; remaining items stay pending (run again, or --budget 0 for no limit)"
	if !strings.Contains(out, want) {
		t.Fatalf("budget message missing:\n%s", out)
	}
	if n := int(srv.Calls.Load()); n < 1 || n >= total {
		t.Fatalf("calls = %d of %d", n, total)
	}

	// no limit: the rest finishes and nothing is reported as stopped
	srv.OnCall = nil
	if out := mustOK(t, "summarize", "--budget", "0", "--quiet"); strings.Contains(out, "stopped at the budget") {
		t.Fatalf("--budget 0 stopped:\n%s", out)
	}
	if int(srv.Calls.Load()) != total {
		t.Fatalf("calls = %d, want %d", srv.Calls.Load(), total)
	}
}

func TestSummarizeBudgetRejectsNegative(t *testing.T) {
	setupSummarize(t, "http://127.0.0.1:1", nil)
	if code, _, _ := cli(t, "summarize", "--budget", "-1s"); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
}

// backlogEnv is an indexed workspace with an explicit embedder that has not embedded anything yet.
func backlogEnv(t *testing.T) (env, *summarizetest.Server, *embedtest.Server) {
	t.Helper()
	emb := embedtest.New(64, "fake")
	t.Cleanup(emb.Close)
	sum := summarizetest.New("sum-model")
	t.Cleanup(sum.Close)
	e := setupOpts(t, emb.URL, "")
	writeSummarize(t, e, sum.URL, nil)
	mustOK(t, "index", e.root, "--quiet") // a configured embedder embeds only with --embed
	return e, sum, emb
}

func TestSummarizeWaitsForTheEmbedBacklog(t *testing.T) {
	e, sum, _ := backlogEnv(t)
	_ = e
	out := mustOK(t, "summarize", "--quiet")
	if !strings.Contains(out, "summarize: stopped, ") || !strings.Contains(out, " chunks are waiting to be embedded; embedding comes first (run `code-index index --embed`, or pass --ignore-backlog)") {
		t.Fatalf("backlog message missing:\n%s", out)
	}
	if sum.Calls.Load() != 0 {
		t.Fatalf("the model was called %d time(s) while chunks waited", sum.Calls.Load())
	}
	// a dry run reports what is pending whatever the backlog
	if d := mustOK(t, "summarize", "--dry-run"); !strings.Contains(d, "no model call was made") {
		t.Fatalf("dry run:\n%s", d)
	}
	// the override
	mustOK(t, "summarize", "--ignore-backlog", "--limit", "2", "--quiet")
	if sum.Calls.Load() != 2 {
		t.Fatalf("--ignore-backlog: calls = %d", sum.Calls.Load())
	}
	// once embedded, it runs without the flag
	mustOK(t, "index", "--embed", "--quiet")
	mustOK(t, "summarize", "--limit", "1", "--quiet")
	if sum.Calls.Load() != 3 {
		t.Fatalf("after embedding: calls = %d", sum.Calls.Load())
	}
}

func TestSummarizeDoesNotWaitWhenEmbeddingIsOff(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil) // the test binary turns the built-in embedder off
	mustOK(t, "index", e.root, "--quiet")
	out := mustOK(t, "summarize", "--limit", "1", "--quiet")
	if strings.Contains(out, "waiting to be embedded") || srv.Calls.Load() != 1 {
		t.Fatalf("blocked without an embedder (calls %d):\n%s", srv.Calls.Load(), out)
	}
}

func TestHookSummarizeWaitsForTheBacklogAndSaysSo(t *testing.T) {
	e, sum, _ := backlogEnv(t)
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_summarize": true}})
	addFunc(t, e, "Get-Nut")
	if code, _, errw, _ := reexec(t, "", "index", "--hook"); code != 0 {
		t.Fatalf("hook: %d %q", code, errw)
	}
	if sum.Calls.Load() != 0 {
		t.Fatalf("the automatic run summarized %d item(s) with chunks waiting", sum.Calls.Load())
	}
	st, ok := readAutoState(e.dbPath)
	if !ok || st.Outcome != "ok" || !strings.Contains(st.Summary, "summarize skipped: ") || !strings.Contains(st.Summary, "waiting to be embedded") {
		t.Fatalf("auto state = %+v", st)
	}
}

func TestHookSummarizeCutByTheDeadlineIsRecorded(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	srv.OnCall = func() { time.Sleep(800 * time.Millisecond) }
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_summarize": true, "auto_deadline_s": 2}})
	addFunc(t, e, "Get-Washer")
	if code, _, errw, _ := reexec(t, "", "index", "--hook"); code != 0 {
		t.Fatalf("hook: %d %q", code, errw)
	}
	st, ok := readAutoState(e.dbPath)
	if !ok || st.Outcome != "deadline" || !strings.Contains(st.Summary, "summarize paused at the deadline") {
		t.Fatalf("auto state = %+v", st)
	}
}
