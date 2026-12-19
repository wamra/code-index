package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/summarizetest"
)

// summaryCounts is "done" and "pending" of the summarized stage of status.
func summaryCounts(t *testing.T) (done, pend int64) {
	t.Helper()
	var doc statusDoc
	if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	for _, s := range doc.Indexes[0].Stages {
		if s.ID == "summarized" {
			return s.Done, s.Pending
		}
	}
	t.Fatal("no summarized stage")
	return
}

func TestForcedRunCutShortKeepsTheOldSummaries(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	mustOK(t, "summarize", "--quiet")
	done0, pend0 := summaryCounts(t)
	if done0 == 0 || pend0 != 0 {
		t.Fatalf("before: done %d pending %d", done0, pend0)
	}
	// cut by the budget before any item
	out := mustOK(t, "summarize", "--force", "--budget", "1ns", "--quiet")
	t.Log(out)
	if d, p := summaryCounts(t); d != done0 || p != 0 {
		t.Fatalf("after a forced run cut by the budget: done %d pending %d, was %d/0", d, p, done0)
	}
	// cut by the limit
	mustOK(t, "summarize", "--force", "--limit", "1", "--quiet")
	if d, p := summaryCounts(t); d != done0 || p != 0 {
		t.Fatalf("after --force --limit 1: done %d pending %d, was %d/0", d, p, done0)
	}
	// a forced run in which the model refuses every item keeps the old summaries
	srv.Reply = func(system, user string) (string, int) { return "", 400 }
	cli(t, "summarize", "--force", "--quiet") // the breaker ends it with exit 1
	if d, p := summaryCounts(t); d != done0 || p != 0 {
		t.Fatalf("after a forced run whose items all failed: done %d pending %d", d, p)
	}
	// the budget message is printed for a forced run too
	srv.Reply = nil
	out = mustOK(t, "summarize", "--force", "--budget", "1ns", "--quiet")
	if !strings.Contains(out, "stopped at the budget") {
		t.Fatalf("no budget message under --force:\n%s", out)
	}
	// a complete forced run replaces every summary
	before := srv.Calls.Load()
	srv.Reply = func(system, user string) (string, int) { return "Replaced text.", 0 }
	mustOK(t, "summarize", "--force", "--quiet")
	if n := srv.Calls.Load() - before; n < done0 {
		t.Fatalf("forced run made %d calls for %d items", n, done0)
	}
	if !strings.Contains(mustOK(t, "show", "Get-Widget"), "summary:   Replaced text.") {
		t.Fatal("summary not replaced")
	}
	if d, p := summaryCounts(t); d != done0 || p != 0 {
		t.Fatalf("after a full forced run: done %d pending %d", d, p)
	}
}
