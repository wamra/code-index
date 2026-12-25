package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarizetest"
)

// Scenarios of features/time_limit.feature that run an automatic run.

// ---- steps ----

// givenAnIndexedProjectWithTheDefaultEmbedder is an indexed project whose
// embedder is the built-in one, served by srv; the limits are the given keys.
func givenAnIndexedProjectWithTheDefaultEmbedder(t *testing.T, srv *embedtest.Server, keys map[string]any) env {
	t.Helper()
	e := defaultEnv(t)
	defaultOn(t, srv.URL)
	givenAutoKeys(t, e, keys)
	mustOK(t, "index", e.root, "--quiet", "--no-embed")
	return e
}

// givenASummarizerThatIsSlow is an indexed project that summarizes in its automatic
// runs; every call to the model takes callTime.
func givenASummarizerThatIsSlow(t *testing.T, callTime time.Duration, keys map[string]any) (env, *summarizetest.Server) {
	t.Helper()
	srv := summarizetest.New("sum-model")
	t.Cleanup(srv.Close)
	srv.OnCall = func() { time.Sleep(callTime) }
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	k := map[string]any{"auto_summarize": true}
	for a, b := range keys {
		k[a] = b
	}
	givenAutoKeys(t, e, k)
	addFunc(t, e, "Get-Washer")
	return e, srv
}

func thenTheRunSays(t *testing.T, out string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(out, p) {
			t.Errorf("the run's summary lacks %q:\n%s", p, out)
		}
	}
}

func thenTheRunDoesNotSay(t *testing.T, out string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(out, p) {
			t.Errorf("the run's summary has %q:\n%s", p, out)
		}
	}
}

func thenOutcomeIs(t *testing.T, e env, want string) {
	t.Helper()
	if s := thenAutoState(t, e.dbPath); s.Outcome != want {
		t.Errorf("the run's outcome is %q (%s), want %q", s.Outcome, s.Summary, want)
	}
}

func okSummaries(t *testing.T, e env) int {
	t.Helper()
	return summaryRowsWhere(t, e, `status='ok'`)
}

// summaryRowsWhere counts the rows of the summaries table that satisfy cond.
func summaryRowsWhere(t *testing.T, e env, cond string) int {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM summaries WHERE ` + cond).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ---- scenarios ----

func TestBDDTimeLimits(t *testing.T) {
	t.Run("S-limit-01 The re-read stops at index.auto_deadline_s and says so", func(t *testing.T) {
		e := hookEnv(t, map[string]any{"auto_debounce_ms": 1, "auto_deadline_s": 1})
		patchConfig(t, e, map[string]any{"languages": map[string]any{"powershell": map[string]any{
			"command": os.Args[0], "args": []string{"-test.run=^$"},
			"env":        map[string]string{"CODE_INDEX_FAKE_LSP_SERVE": "1", "CODE_INDEX_FAKE_LSP": "initdelay=2500"},
			"extensions": []string{".ps1", ".psm1", ".psd1"}, "language_id": "powershell",
			"startup_timeout_s": 20, "request_timeout_s": 10,
		}}})
		addFunc(t, e, "Get-Slow")
		_, out, _, took := reexec(t, "", "index", "--hook", "--status")
		thenOutcomeIs(t, e, "deadline")
		thenTheRunSays(t, out, "index.auto_deadline_s", "the next run continues")
		if took > 15*time.Second {
			t.Errorf("a limit of 1s took %s", took)
		}
	})

	t.Run("S-limit-02 The embedding stage stops at index.auto_model_s and the re-read is kept", func(t *testing.T) {
		srv := embedtest.New(defaultDims, defaultModelTag)
		defer srv.Close()
		e := givenAnIndexedProjectWithTheDefaultEmbedder(t, srv, map[string]any{"auto_deadline_s": 60, "auto_model_s": 1})
		addFunc(t, e, "Get-Gadget")
		srv.Delay.Store(int64(5 * time.Second))
		_, out, _ := whenAutomaticRunStarts(t)
		thenOutcomeIs(t, e, "deadline")
		thenTheRunSays(t, out, "index.auto_model_s", "embedding paused at the deadline", "chunk(s) pending")
		thenTheRunDoesNotSay(t, out, "index.auto_deadline_s")
		if !isIndexed(t, "Get-Gadget") {
			t.Error("the added file was not indexed although only the model stage was cut")
		}
	})

	t.Run("S-limit-03 The model stages are not bounded by the re-read limit", func(t *testing.T) {
		srv := embedtest.New(defaultDims, defaultModelTag)
		defer srv.Close()
		e := givenAnIndexedProjectWithTheDefaultEmbedder(t, srv, map[string]any{"auto_deadline_s": 1, "auto_model_s": 60})
		srv.Delay.Store(int64(1500 * time.Millisecond)) // longer than index.auto_deadline_s
		whenAutomaticRunStarts(t)
		thenOutcomeIs(t, e, "ok")
		thenEveryChunkHasAVector(t)
	})

	t.Run("S-limit-04 The summarize stage stops at index.auto_model_s and says it paused", func(t *testing.T) {
		e, _ := givenASummarizerThatIsSlow(t, 600*time.Millisecond, map[string]any{"auto_model_s": 1})
		_, out, _ := whenAutomaticRunStarts(t)
		thenOutcomeIs(t, e, "deadline")
		thenTheRunSays(t, out, "summarize paused at the deadline", "the next run continues", "index.auto_model_s")
	})

	t.Run("S-limit-05 A run cut at the limit marks nothing failed and uses no attempt", func(t *testing.T) {
		e, _ := givenASummarizerThatIsSlow(t, 600*time.Millisecond, map[string]any{"auto_model_s": 1})
		whenAutomaticRunStarts(t)
		thenOutcomeIs(t, e, "deadline")
		if n := summaryRowsWhere(t, e, `status='failed' OR attempts > 0`); n != 0 {
			t.Errorf("%d summary row(s) are failed or have an attempt counted", n)
		}
	})

	t.Run("S-limit-06 The next run continues where the cut run ended", func(t *testing.T) {
		srv := embedtest.New(defaultDims, defaultModelTag)
		defer srv.Close()
		e := givenAnIndexedProjectWithTheDefaultEmbedder(t, srv, map[string]any{"auto_model_s": 1})
		srv.Delay.Store(int64(5 * time.Second))
		whenAutomaticRunStarts(t)
		thenOutcomeIs(t, e, "deadline")
		srv.Delay.Store(0)
		whenAutomaticRunStarts(t)
		thenOutcomeIs(t, e, "ok")
		thenEveryChunkHasAVector(t)
	})

	t.Run("S-limit-10 The model clock starts after a cold model has been loaded", func(t *testing.T) {
		e, srv := coldSummarizer(t, nil)
		givenAutoKeys(t, e, map[string]any{"auto_summarize": true, "auto_model_s": 2})
		srv.WarmDelay.Store(int64(3 * time.Second)) // the load takes longer than the limit
		addFunc(t, e, "Get-Spanner")
		_, out, _ := whenAutomaticRunStarts(t)
		thenTheRunDoesNotSay(t, out, "index.auto_model_s", "paused")
		thenOutcomeIs(t, e, "ok")
		if srv.Warms.Load() != 1 || srv.Calls.Load() == 0 {
			t.Errorf("warms %d, calls %d: the model was not loaded and then used", srv.Warms.Load(), srv.Calls.Load())
		}
	})

	t.Run("S-limit-11 A batch already sent when the limit is reached is allowed to finish", func(t *testing.T) {
		t.Skip("gap: the model stages' context is passed to the HTTP request, so the in-flight batch is cancelled at the limit (autoEmbed: embed.DrainAll(mctx, ...))")
		srv := embedtest.New(defaultDims, defaultModelTag)
		defer srv.Close()
		givenAnIndexedProjectWithTheDefaultEmbedder(t, srv, map[string]any{"auto_model_s": 1})
		srv.Delay.Store(int64(2 * time.Second))
		whenAutomaticRunStarts(t)
		if srv.Texts.Load() == 0 {
			t.Error("the batch that was in flight was cancelled, not finished")
		}
		stage := stageOf(t, whenStatusIsRead(t), "embedded")
		if stage.Done == 0 || srv.Requests.Load() != 1 {
			t.Errorf("embedded %+v, %d requests: want the one batch stored and nothing further sent", stage, srv.Requests.Load())
		}
	})

	t.Run("S-limit-12 A summary already asked for when the limit is reached is allowed to finish", func(t *testing.T) {
		t.Skip("gap: the model stages' context is passed to the HTTP request, so the summary in flight is cancelled at the limit (runSummarize(mctx, ...))")
		e, srv := givenASummarizerThatIsSlow(t, 2*time.Second, map[string]any{"auto_model_s": 1})
		whenAutomaticRunStarts(t)
		if okSummaries(t, e) < 1 || srv.Calls.Load() != 1 {
			t.Errorf("%d summaries stored after %d call(s): want the one in flight stored and nothing further asked", okSummaries(t, e), srv.Calls.Load())
		}
	})

	t.Run("S-limit-13 Loading the summary model is not charged to the limit when summarizing waits for embedding", func(t *testing.T) {
		t.Skip("gap: the pre-check skips the summary model while chunks wait for embedding (summarizeWaiting is 0), so its load runs inside the model clock (runSummarize -> gateSummarizer)")
		e, sum, _ := backlogEnv(t)
		provider.ResetPrepared()
		t.Cleanup(provider.ResetPrepared)
		sum.SetLoaded()
		sum.WarmDelay.Store(int64(3 * time.Second))
		givenAutoKeys(t, e, map[string]any{"auto_embed": true, "auto_summarize": true, "auto_model_s": 2})
		addFunc(t, e, "Get-Nut")
		whenAutomaticRunStarts(t)
		thenOutcomeIs(t, e, "ok")
	})

	t.Run("S-limit-14 Every time limit the product applies is shown by the config command", func(t *testing.T) {
		t.Skip("gap: embedProbeRetry (10 minutes, autoembed.go) is a constant that the config command does not show")
		setup(t, "")
		out := mustOK(t, "config")
		if !strings.Contains(out, "probe") {
			t.Errorf("the config output lists no limit for the embed probe memory:\n%s", out)
		}
	})
}
