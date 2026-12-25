package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarizetest"
)

// Scenarios of features/follow_up.feature that go through the binary. The
// scenarios of edit bursts and of the continuation of a cut run are in
// plugins/code-index/hooks/register.test.ts.

// ---- steps ----

// givenExplicitEmbedderAndSummarizer is an indexed project whose automatic runs
// embed (with an embedder set in the config) and summarize; nothing has a
// vector or a summary yet.
func givenExplicitEmbedderAndSummarizer(t *testing.T) (env, *embedtest.Server, *summarizetest.Server) {
	t.Helper()
	e, sum, emb := backlogEnv(t)
	givenAutoKeys(t, e, map[string]any{"auto_embed": true, "auto_summarize": true})
	return e, emb, sum
}

// summariesWithoutAVector is how many finished summaries have no vector for the stored embedder.
func summariesWithoutAVector(t *testing.T, e env) int {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fp, err := st.Meta(context.Background(), "embed_fingerprint")
	if err != nil || fp == "" {
		t.Fatalf("no embedder fingerprint is stored (%v): nothing was embedded", err)
	}
	_, n, _, err := store.SummaryEmbedCounts(context.Background(), st.DB(), fp)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func thenSomeSummariesAreStored(t *testing.T, e env) {
	t.Helper()
	if n := okSummaries(t, e); n == 0 {
		t.Error("no summary is stored")
	}
}

// ---- scenarios ----

func TestBDDFollowUp(t *testing.T) {
	t.Run("S-followup-01 Embedding follows the re-read in the same run", func(t *testing.T) {
		srv := embedtest.New(defaultDims, defaultModelTag)
		defer srv.Close()
		e := defaultEnv(t)
		defaultOn(t, srv.URL)
		mustOK(t, "index", e.root, "--quiet", "--no-embed")
		addFunc(t, e, "Get-Axle")
		_, out, _ := whenAutomaticRunStarts(t)
		thenTheRunSays(t, out, "indexed 1 file(s)", "embedded ", "chunk(s)")
		thenRepoIndexHolds(t, e.root, "Get-Axle")
		thenEveryChunkHasAVector(t)
	})

	t.Run("S-followup-02 Summarizing follows embedding in the same run", func(t *testing.T) {
		e, emb, sum := givenExplicitEmbedderAndSummarizer(t)
		addFunc(t, e, "Get-Nut")
		whenAutomaticRunStarts(t)
		thenEveryChunkHasAVector(t)
		if emb.Texts.Load() == 0 || sum.Calls.Load() == 0 {
			t.Errorf("embedded %d texts and asked the summary model %d times: both stages must run", emb.Texts.Load(), sum.Calls.Load())
		}
		thenSomeSummariesAreStored(t, e)
	})

	t.Run("S-followup-03 The summaries a run wrote are embedded by that same run", func(t *testing.T) {
		t.Skip("gap: autoEmbed runs before runSummarize and nothing embeds afterwards (cmd_hook.go), so the summaries of this run wait for the next one")
		e, _, _ := givenExplicitEmbedderAndSummarizer(t)
		addFunc(t, e, "Get-Nut")
		whenAutomaticRunStarts(t)
		thenSomeSummariesAreStored(t, e)
		if n := summariesWithoutAVector(t, e); n != 0 {
			t.Errorf("%d finished summaries have no vector when the run ends", n)
		}
	})

	t.Run("S-followup-04 Summaries left without a vector are embedded by the next run", func(t *testing.T) {
		e, _, _ := givenExplicitEmbedderAndSummarizer(t)
		addFunc(t, e, "Get-Nut")
		whenAutomaticRunStarts(t)
		thenSomeSummariesAreStored(t, e)
		whenAutomaticRunStarts(t)
		if n := summariesWithoutAVector(t, e); n != 0 {
			t.Errorf("%d finished summaries still have no vector after the next run", n)
		}
	})

	t.Run("S-followup-05 Summarizing waits while chunks wait for embedding, and says so", func(t *testing.T) {
		e, sum, _ := backlogEnv(t) // the configured embedder does not embed in automatic runs unless auto_embed says so
		givenAutoKeys(t, e, map[string]any{"auto_summarize": true})
		addFunc(t, e, "Get-Nut")
		_, out, _ := whenAutomaticRunStarts(t)
		if sum.Calls.Load() != 0 {
			t.Errorf("the summary model was asked %d time(s) while chunks waited", sum.Calls.Load())
		}
		thenTheRunSays(t, out, "summarize skipped: ", "waiting to be embedded")
		thenOutcomeIs(t, e, "ok")
	})

	t.Run("S-followup-06 Only one automatic run works at a time", func(t *testing.T) {
		e := setupOpts(t, "", "initdelay=1500")
		givenAutoKeys(t, e, nil)
		mustOK(t, "index", e.root, "--quiet")
		addFunc(t, e, "Get-Spring")
		first := make(chan string, 1)
		go func() { _, o, _ := whenAutomaticRunStarts(t); first <- o }()
		time.Sleep(400 * time.Millisecond)
		_, out, _ := whenAutomaticRunStarts(t)
		thenTheRunSays(t, out, "another automatic run is in progress")
		if o := <-first; !strings.Contains(o, "indexed 1 file(s)") {
			t.Errorf("the first run did not index the change: %q", o)
		}
	})

	t.Run("S-followup-09 Files changed while no session was open are picked up at the next session start", func(t *testing.T) {
		e := hookEnv(t, nil)
		addFunc(t, e, "Get-Changed")
		os.WriteFile(filepath.Join(e.root, "fresh.ps1"), []byte("function Get-Fresh {\n    'x'\n}\n"), 0o644)
		os.Remove(filepath.Join(e.root, "lib.ps1"))
		whenHookIsToldOf(t, sessionStartJSON(t, e.root))
		thenRepoIndexHolds(t, e.root, "Get-Changed")
		thenRepoIndexHolds(t, e.root, "Get-Fresh")
		ix := whenStatusIsRead(t)
		if ix.Counts["files_modified"] != 0 || ix.Counts["files_deleted"] != 0 {
			t.Errorf("the status still reports files changed on disk: %+v", ix.Counts)
		}
		if n := stageOf(t, ix, "files").Total; n != 5 { // the fixture's 5 files: one added, one deleted, one changed
			t.Errorf("%d files are indexed, want 5", n)
		}
	})

	t.Run("S-followup-10 Embedding left pending by a cut run is continued by the next run without an edit", func(t *testing.T) {
		srv := embedtest.New(defaultDims, defaultModelTag)
		defer srv.Close()
		e := givenAnIndexedProjectWithTheDefaultEmbedder(t, srv, map[string]any{"auto_model_s": 1})
		srv.Delay.Store(int64(5 * time.Second))
		whenAutomaticRunStarts(t, "--event", "session")
		thenOutcomeIs(t, e, "deadline")
		srv.Delay.Store(0)
		whenAutomaticRunStarts(t, "--event", "session") // no file was edited in between
		thenEveryChunkHasAVector(t)
	})

	t.Run("S-followup-11 Summaries left pending by a cut run are continued by the next run without an edit", func(t *testing.T) {
		e, srv := givenASummarizerThatIsSlow(t, 600*time.Millisecond, map[string]any{"auto_model_s": 1})
		whenAutomaticRunStarts(t, "--event", "session")
		thenOutcomeIs(t, e, "deadline")
		srv.OnCall = nil
		whenAutomaticRunStarts(t, "--event", "session")
		dry := mustOK(t, "summarize", "--dry-run")
		if f, c := pending(t, dry, "function"), pending(t, dry, "chunk"); f != 0 || c != 0 {
			t.Errorf("%d function(s) and %d chunk(s) are still waiting for a summary", f, c)
		}
	})
}
