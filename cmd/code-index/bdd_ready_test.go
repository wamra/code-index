package main

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/summarizetest"
)

// Scenarios of features/model_readiness.feature that run a stage.

// ---- steps ----

func givenAFreshModelCheck(t *testing.T) {
	t.Helper()
	provider.ResetPrepared()
	t.Cleanup(provider.ResetPrepared)
}

// givenAnEmbedderTheAutomaticRunUses is an indexed project with an explicit
// embedder at url that the automatic run may use; no chunk has a vector yet.
func givenAnEmbedderTheAutomaticRunUses(t *testing.T, url string) env {
	t.Helper()
	e := setupOpts(t, url, "")
	mustOK(t, "index", e.root, "--quiet")
	givenAutoKeys(t, e, map[string]any{"auto_embed": true})
	addFunc(t, e, "Get-Rivet")
	return e
}

func thenTheSummaryHasOnce(t *testing.T, e env, part string) {
	t.Helper()
	if s := thenAutoState(t, e.dbPath); strings.Count(s.Summary, part) != 1 {
		t.Errorf("the run's summary has %q %d times, want once:\n%s", part, strings.Count(s.Summary, part), s.Summary)
	}
}

var pendingChunks = regexp.MustCompile(`pending [1-9]\d*, failed 0`)

func thenEveryChunkIsStillWaiting(t *testing.T) {
	t.Helper()
	if out := mustOK(t, "stats"); !pendingChunks.MatchString(out) {
		t.Errorf("the chunks are not all waiting, or one is marked failed:\n%s", out)
	}
}

func thenNoSummaryRowsExist(t *testing.T, e env) {
	t.Helper()
	if n := summaryRows(t, e); n != 0 {
		t.Errorf("%d summary row(s) written, want none", n)
	}
}

// ---- scenarios ----

func TestBDDStageReadiness(t *testing.T) {
	t.Run("S-ready-11 The embedding stage with a missing model sends no text and says so once", func(t *testing.T) {
		givenAFreshModelCheck(t)
		emb := embedtest.New(64, "another") // up, but without the model "fake"
		defer emb.Close()
		e := givenAnEmbedderTheAutomaticRunUses(t, emb.URL)
		whenAutomaticRunStarts(t)
		if emb.Requests.Load() != 0 {
			t.Errorf("%d text request(s) were sent", emb.Requests.Load())
		}
		thenTheSummaryHasOnce(t, e, "embedding skipped: model fake is not installed at "+emb.URL)
		thenEveryChunkIsStillWaiting(t)
	})

	t.Run("S-ready-12 The embedding stage with a server that is down says so once and stays pending", func(t *testing.T) {
		givenAFreshModelCheck(t)
		url := closedURL(t)
		e := givenAnEmbedderTheAutomaticRunUses(t, url)
		whenAutomaticRunStarts(t)
		thenTheSummaryHasOnce(t, e, "embedding skipped: no answer from "+url)
		thenNoChunkIsFailedInTheIndex(t)
		thenEveryChunkIsStillWaiting(t)
	})

	t.Run("S-ready-13 The summarize stage with a missing model sends nothing and exits with an error", func(t *testing.T) {
		givenAFreshModelCheck(t)
		srv := summarizetest.New("another-model")
		defer srv.Close()
		e := setupSummarize(t, srv.URL, nil)
		mustOK(t, "index", e.root, "--quiet")
		code, _, errw := cli(t, "summarize", "--quiet")
		want := "summarize: model sum-model is not installed at " + srv.URL + "; items stay pending"
		if code != 1 || strings.Count(errw, want) != 1 {
			t.Errorf("exit %d, stderr %q, want exit 1 and %q once", code, errw, want)
		}
		if srv.Calls.Load() != 0 || srv.Warms.Load() != 0 {
			t.Errorf("requests were sent: calls %d, warms %d", srv.Calls.Load(), srv.Warms.Load())
		}
		thenNoSummaryRowsExist(t, e)
	})

	t.Run("S-ready-14 A server that is down is told apart from a model that is not installed", func(t *testing.T) {
		givenAFreshModelCheck(t)
		url := closedURL(t)
		e := setupSummarize(t, url, nil)
		mustOK(t, "index", e.root, "--quiet")
		code, _, errw := cli(t, "summarize", "--quiet")
		if code != 1 || !strings.Contains(errw, "ollama unreachable at "+url+"; items stay pending") {
			t.Errorf("exit %d, stderr %q, want exit 1 and the server named as unreachable", code, errw)
		}
		if strings.Contains(errw, "not installed") {
			t.Errorf("a server that is down is reported as a missing model: %q", errw)
		}
		thenNoSummaryRowsExist(t, e)
	})

	t.Run("S-ready-15 The summarize stage warms by mode before its first summary", func(t *testing.T) {
		for _, tc := range []struct {
			name, mode string
			loaded     bool
			warms      int64
		}{
			{"cold, auto", "auto", false, 1},
			{"loaded, auto", "auto", true, 0},
			{"loaded, on", "on", true, 1},
			{"cold, off", "off", false, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, srv := coldSummarizer(t, map[string]any{"mode": tc.mode})
				if tc.loaded {
					srv.SetLoaded("sum-model")
				}
				mustOK(t, "summarize", "--limit", "1", "--quiet")
				if srv.Warms.Load() != tc.warms {
					t.Errorf("the model was warmed %d time(s), want %d", srv.Warms.Load(), tc.warms)
				}
				if srv.Calls.Load() != 1 {
					t.Errorf("%d summaries were asked for, want 1", srv.Calls.Load())
				}
			})
		}
	})

	t.Run("S-ready-16 A cold model is warmed once, before the first summary", func(t *testing.T) {
		_, srv := coldSummarizer(t, nil)
		var warmsAtFirstCall int64 = -1
		srv.OnCall = func() {
			if warmsAtFirstCall < 0 {
				warmsAtFirstCall = srv.Warms.Load()
			}
		}
		mustOK(t, "summarize", "--limit", "3", "--quiet")
		if warmsAtFirstCall != 1 || srv.Warms.Load() != 1 || srv.Calls.Load() != 3 {
			t.Errorf("%d warm-up(s) before the first summary, %d in all, %d summaries; want 1, 1 and 3", warmsAtFirstCall, srv.Warms.Load(), srv.Calls.Load())
		}
		ps := srv.Ps.Load()
		mustOK(t, "summarize", "--limit", "3", "--quiet")
		if srv.Warms.Load() != 1 || srv.Ps.Load() != ps {
			t.Errorf("the next run asked again: warms %d, ps %d (was %d)", srv.Warms.Load(), srv.Ps.Load(), ps)
		}
	})

	t.Run("S-ready-17 A load that does not finish leaves the items pending and says so once", func(t *testing.T) {
		// the shortest warmup.timeout_s is 10 s, so the stage's report is checked
		// on the error the check returns after that limit (the wait itself is S-ready-09)
		cfg := config.Config{Warmup: config.Warmup{Mode: "auto", TimeoutS: 10}}
		err := &provider.WarmError{Model: "sum-model", Timeout: 10 * time.Second, Err: context.DeadlineExceeded}
		var errw bytes.Buffer
		code, note := summarizeStopped(err, cfg, &errw)
		want := "summarize: model sum-model did not finish loading in 10s (server reachable, warmup.timeout_s is 10); items stay pending"
		if code != 1 || strings.Count(errw.String(), want) != 1 {
			t.Errorf("exit %d, stderr %q, want exit 1 and %q once", code, errw.String(), want)
		}
		if !strings.Contains(note, "did not finish loading") || !strings.Contains(note, "items stay pending") {
			t.Errorf("the run's clause is %q", note)
		}
	})

	t.Run("S-ready-18 Summarizing that waits for embedding loads nothing", func(t *testing.T) {
		givenAFreshModelCheck(t)
		_, sum, _ := backlogEnv(t)
		sum.SetLoaded()
		mustOK(t, "summarize", "--quiet")
		if sum.Warms.Load() != 0 || sum.Ps.Load() != 0 || sum.Calls.Load() != 0 {
			t.Errorf("the summary model was touched: warms %d, ps %d, calls %d", sum.Warms.Load(), sum.Ps.Load(), sum.Calls.Load())
		}
	})

	t.Run("S-ready-19 The built-in default embedder stays silent and is not asked what is loaded", func(t *testing.T) {
		srv := embedtest.New(defaultDims, defaultModelTag)
		defer srv.Close()
		srv.SetLoaded()
		e := defaultEnv(t)
		defaultOn(t, srv.URL)
		mustOK(t, "index", e.root, "--quiet", "--no-embed")
		addFunc(t, e, "Get-Gasket")
		hookRun(t) // fails when the run says anything about embeddings
		if srv.Requests.Load() == 0 || srv.Ps.Load() != 0 {
			t.Errorf("requests %d, ps %d: it must embed and not ask what is loaded", srv.Requests.Load(), srv.Ps.Load())
		}
		other := embedtest.New(defaultDims, "other-model")
		defer other.Close()
		defaultOn(t, other.URL)
		addFunc(t, e, "Get-Shim")
		hookRun(t)
		if other.Requests.Load() != 0 || other.Ps.Load() != 0 {
			t.Errorf("the server that lacks the model got %d requests and %d loaded-list asks", other.Requests.Load(), other.Ps.Load())
		}
	})

	t.Run("S-ready-20 The default embedder's probe result is remembered for ten minutes after an edit", func(t *testing.T) {
		srv := embedtest.New(defaultDims, defaultModelTag)
		defer srv.Close()
		e := defaultEnv(t)
		defaultOn(t, srv.URL)
		mustOK(t, "index", e.root, "--quiet", "--no-embed")
		writeAutoState(e.dbPath, autoState{StartedMS: 1, FinishedMS: 1, Outcome: "ok", EmbedProbe: provider.ProbeNoServer, EmbedProbeMS: time.Now().UnixMilli()})
		hookRun(t, "--event", "edit")
		if srv.Requests.Load() != 0 {
			t.Fatal("an edit run asked again within ten minutes")
		}
		hookRun(t, "--event", "session")
		if srv.Requests.Load() == 0 {
			t.Fatal("a session-start run did not ask")
		}
		s := thenAutoState(t, e.dbPath)
		if s.EmbedProbe != provider.ProbeOK || s.EmbedProbeMS == 0 {
			t.Errorf("auto.json keeps embed_probe %q at %d, want %q with a time", s.EmbedProbe, s.EmbedProbeMS, provider.ProbeOK)
		}
		addFunc(t, e, "Get-Cam")
		writeAutoState(e.dbPath, autoState{StartedMS: 1, FinishedMS: 1, Outcome: "ok", EmbedProbe: provider.ProbeNoServer, EmbedProbeMS: time.Now().Add(-time.Hour).UnixMilli()})
		before := srv.Requests.Load()
		hookRun(t, "--event", "edit")
		if srv.Requests.Load() == before {
			t.Error("an answer an hour old suppressed the embedding")
		}
	})
}
