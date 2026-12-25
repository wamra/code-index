package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarizetest"
)

// What a run does about its model before it sends anything: check it, load it
// when it is cold, and stop with every item pending when it is not there.

func summaryRows(t *testing.T, e env) int {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM summaries`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// coldSummarizer is an indexed workspace whose summary model is installed but not loaded.
func coldSummarizer(t *testing.T, warmup map[string]any) (env, *summarizetest.Server) {
	t.Helper()
	provider.ResetPrepared()
	t.Cleanup(provider.ResetPrepared)
	srv := summarizetest.New("sum-model")
	t.Cleanup(srv.Close)
	srv.SetLoaded()
	e := setupSummarize(t, srv.URL, nil)
	if warmup != nil {
		patchConfig(t, e, map[string]any{"warmup": warmup})
	}
	mustOK(t, "index", e.root, "--quiet")
	return e, srv
}

func TestSummarizeLoadsAColdModelOnceBeforeTheFirstItem(t *testing.T) {
	_, srv := coldSummarizer(t, nil)
	var warmsAtFirstCall atomic.Int64
	srv.OnCall = func() { warmsAtFirstCall.CompareAndSwap(0, srv.Warms.Load()+1000) }
	mustOK(t, "summarize", "--limit", "3", "--quiet")
	if srv.Warms.Load() != 1 || srv.Calls.Load() != 3 {
		t.Fatalf("warms %d, calls %d; want 1 and 3", srv.Warms.Load(), srv.Calls.Load())
	}
	if warmsAtFirstCall.Load() != 1001 {
		t.Errorf("the first summary was sent with %d warm-up(s) done, want 1", warmsAtFirstCall.Load()-1000)
	}
	// the model is loaded and found ready: later runs of this process ask nothing
	ps := srv.Ps.Load()
	mustOK(t, "summarize", "--limit", "3", "--quiet")
	if srv.Warms.Load() != 1 || srv.Ps.Load() != ps {
		t.Errorf("a second run asked again: warms %d, ps %d (was %d)", srv.Warms.Load(), srv.Ps.Load(), ps)
	}
}

func TestSummarizeWarmupModes(t *testing.T) {
	_, srv := coldSummarizer(t, nil)
	for _, tc := range []struct {
		name, mode string
		loaded     bool
		warms      int64
	}{
		{"auto, cold", "auto", false, 1},
		{"auto, already loaded", "auto", true, 0},
		{"on, cold", "on", false, 1},
		{"on, already loaded", "on", true, 1},
		{"off, cold", "off", false, 0},
		{"off, already loaded", "off", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patchConfig(t, env{cfgPath: os.Getenv("CODE_INDEX_CONFIG")}, map[string]any{"warmup": map[string]any{"mode": tc.mode}})
			provider.ResetPrepared()
			srv.SetLoaded()
			if tc.loaded {
				srv.SetLoaded("sum-model")
			}
			warms, calls := srv.Warms.Load(), srv.Calls.Load()
			mustOK(t, "summarize", "--limit", "1", "--quiet")
			if got := srv.Warms.Load() - warms; got != tc.warms || srv.Calls.Load()-calls != 1 {
				t.Fatalf("warms %d (want %d), calls %d (want 1)", got, tc.warms, srv.Calls.Load()-calls)
			}
		})
	}
}

func TestSummarizeMissingModelStopsBeforeAnyRequestAndKeepsItemsPending(t *testing.T) {
	provider.ResetPrepared()
	t.Cleanup(provider.ResetPrepared)
	srv := summarizetest.New("another-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	before := pending(t, mustOK(t, "summarize", "--dry-run"), "function")

	code, out, errw := cli(t, "summarize", "--quiet")
	want := "summarize: model sum-model is not installed at " + srv.URL + "; items stay pending"
	if code != 1 || strings.Count(errw, want) != 1 || strings.Contains(out, "summarized") {
		t.Fatalf("missing: exit %d\nstdout: %q\nstderr: %q", code, out, errw)
	}
	if srv.Calls.Load() != 0 || srv.Warms.Load() != 0 {
		t.Errorf("requests were sent: calls %d, warms %d", srv.Calls.Load(), srv.Warms.Load())
	}
	if n := summaryRows(t, e); n != 0 {
		t.Errorf("%d summary row(s) written: an attempt was used", n)
	}
	if got := pending(t, mustOK(t, "summarize", "--dry-run"), "function"); got != before {
		t.Errorf("pending %d, was %d", got, before)
	}
}

func TestSummarizeUnreachableServerIsTheUnreachableMessage(t *testing.T) {
	provider.ResetPrepared()
	t.Cleanup(provider.ResetPrepared)
	url := closedURL(t)
	e := setupSummarize(t, url, nil)
	mustOK(t, "index", e.root, "--quiet")
	code, _, errw := cli(t, "summarize", "--quiet")
	if code != 1 || !strings.Contains(errw, "ollama unreachable at "+url+"; items stay pending") || strings.Contains(errw, "not installed") {
		t.Fatalf("down: %d %q", code, errw)
	}
	if n := summaryRows(t, e); n != 0 {
		t.Errorf("%d summary row(s) written", n)
	}
}

func TestSummarizeLoadThatDoesNotFinishLeavesItemsPending(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the shortest warm-up limit, 10 s")
	}
	e, srv := coldSummarizer(t, map[string]any{"timeout_s": 10})
	srv.WarmDelay.Store(int64(time.Minute))
	start := time.Now()
	code, _, errw := cli(t, "summarize", "--quiet")
	if code != 1 || strings.Count(errw, "model sum-model did not finish loading in 10s (server reachable, warmup.timeout_s is 10); items stay pending") != 1 {
		t.Fatalf("warm timeout: exit %d, stderr %q", code, errw)
	}
	if took := time.Since(start); took < 9*time.Second || took > 30*time.Second {
		t.Errorf("took %s, want about 10 s", took)
	}
	if srv.Calls.Load() != 0 || summaryRows(t, e) != 0 {
		t.Errorf("work was done: calls %d, rows %d", srv.Calls.Load(), summaryRows(t, e))
	}
}

func TestSummarizeWithNothingPendingLoadsNothing(t *testing.T) {
	_, srv := coldSummarizer(t, nil)
	mustOK(t, "summarize", "--quiet")
	srv.SetLoaded() // cold again
	provider.ResetPrepared()
	srv.Warms.Store(0)
	srv.Ps.Store(0)
	if out := mustOK(t, "summarize"); !strings.Contains(out, "nothing to summarize") {
		t.Fatalf("expected an empty queue:\n%s", out)
	}
	if srv.Warms.Load() != 0 || srv.Ps.Load() != 0 {
		t.Errorf("an empty queue asked the server: warms %d, ps %d", srv.Warms.Load(), srv.Ps.Load())
	}
	// a dry run asks nothing either
	mustOK(t, "summarize", "--dry-run", "--force")
	if srv.Warms.Load() != 0 || srv.Ps.Load() != 0 {
		t.Errorf("a dry run asked the server: warms %d, ps %d", srv.Warms.Load(), srv.Ps.Load())
	}
}

func TestSummarizeWaitingForEmbeddingLoadsNothing(t *testing.T) {
	e, sum, _ := backlogEnv(t)
	_ = e
	provider.ResetPrepared()
	t.Cleanup(provider.ResetPrepared)
	sum.SetLoaded()
	mustOK(t, "summarize", "--quiet")
	if sum.Warms.Load() != 0 || sum.Ps.Load() != 0 || sum.Calls.Load() != 0 {
		t.Errorf("the summary model was touched while chunks waited: warms %d, ps %d, calls %d", sum.Warms.Load(), sum.Ps.Load(), sum.Calls.Load())
	}
}

// The model-stage clock (index.auto_model_s) starts after the model is loaded:
// a load that takes longer than the limit does not use the limit up.
func TestAutomaticRunStartsTheModelClockAfterTheWarmup(t *testing.T) {
	e, srv := coldSummarizer(t, nil)
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_summarize": true, "auto_model_s": 2}})
	srv.WarmDelay.Store(int64(3 * time.Second)) // longer than the limit
	addFunc(t, e, "Get-Spanner")
	code, out, errw, took := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || strings.Contains(out+errw, "auto_model_s") || strings.Contains(out, "paused") {
		t.Fatalf("hook: %d %q %q after %s", code, out, errw, took)
	}
	if srv.Warms.Load() != 1 || srv.Calls.Load() == 0 {
		t.Fatalf("warms %d, calls %d: the work did not run after the load", srv.Warms.Load(), srv.Calls.Load())
	}
	if s, _ := readAutoState(e.dbPath); s.Outcome != "ok" {
		t.Errorf("outcome %q (%s)", s.Outcome, s.Summary)
	}
}

func TestAutomaticRunReportsAMissingSummaryModelOnceAndSendsNothing(t *testing.T) {
	provider.ResetPrepared()
	t.Cleanup(provider.ResetPrepared)
	srv := summarizetest.New("another-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_summarize": true}})
	addFunc(t, e, "Get-Bolt")
	code, out, errw, _ := reexec(t, "", "index", "--hook", "--status")
	if code != 0 {
		t.Fatalf("hook: %d %q %q", code, out, errw)
	}
	s, _ := readAutoState(e.dbPath)
	if strings.Count(s.Summary, "summarize skipped: model sum-model is not installed at "+srv.URL) != 1 {
		t.Errorf("summary %q", s.Summary)
	}
	if srv.Calls.Load() != 0 || srv.Warms.Load() != 0 || summaryRows(t, e) != 0 {
		t.Errorf("calls %d, warms %d, rows %d", srv.Calls.Load(), srv.Warms.Load(), summaryRows(t, e))
	}
}

// A configured embedder is checked before its first batch.
func TestConfiguredEmbedderMissingModelSendsNothing(t *testing.T) {
	provider.ResetPrepared()
	t.Cleanup(provider.ResetPrepared)
	emb := embedtest.New(64, "another")
	defer emb.Close()
	e := setupOpts(t, emb.URL, "")
	mustOK(t, "index", e.root, "--quiet")

	code, _, errw := cli(t, "index", "--embed", "--quiet")
	want := "embed: model fake is not installed at " + emb.URL
	if code != 1 || strings.Count(errw, want) != 1 || !strings.Contains(errw, "chunk(s) stay pending") {
		t.Fatalf("manual embed: %d %q", code, errw)
	}
	if emb.Requests.Load() != 0 {
		t.Errorf("%d embed request(s) were sent", emb.Requests.Load())
	}

	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_embed": true}})
	provider.ResetPrepared()
	addFunc(t, e, "Get-Rivet")
	if code, out, errw, _ := reexec(t, "", "index", "--hook", "--status"); code != 0 {
		t.Fatalf("hook: %d %q %q", code, out, errw)
	}
	s, _ := readAutoState(e.dbPath)
	if strings.Count(s.Summary, "embedding skipped: model fake is not installed at "+emb.URL) != 1 {
		t.Errorf("summary %q", s.Summary)
	}
	if emb.Requests.Load() != 0 {
		t.Errorf("%d embed request(s) were sent by the automatic run", emb.Requests.Load())
	}
	if out := mustOK(t, "stats"); !regexp.MustCompile(`chunks:\s+\d+ \(embedded 0, pending [1-9]`).MatchString(out) {
		t.Errorf("chunks are no longer pending:\n%s", out)
	}
}

func TestConfiguredEmbedderUnreachableIsOneClause(t *testing.T) {
	provider.ResetPrepared()
	t.Cleanup(provider.ResetPrepared)
	url := closedURL(t)
	e := setupOpts(t, url, "")
	mustOK(t, "index", e.root, "--quiet")
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_embed": true}})
	addFunc(t, e, "Get-Washer2")
	if code, out, errw, _ := reexec(t, "", "index", "--hook", "--status"); code != 0 {
		t.Fatalf("hook: %d %q %q", code, out, errw)
	}
	s, _ := readAutoState(e.dbPath)
	if strings.Count(s.Summary, "embedding skipped: no answer from "+url) != 1 {
		t.Errorf("summary %q", s.Summary)
	}
}

func TestConfiguredEmbedderIsCheckedOnlyWhenChunksWait(t *testing.T) {
	provider.ResetPrepared()
	t.Cleanup(provider.ResetPrepared)
	emb := embedtest.New(64, "fake")
	defer emb.Close()
	emb.SetLoaded() // installed, not loaded
	e := setupOpts(t, emb.URL, "")
	mustOK(t, "index", e.root, "--quiet")
	mustOK(t, "index", "--embed", "--quiet") // embeds; the Ollama embedder has no load-only request, the batch loads it
	if emb.Requests.Load() == 0 || emb.Ps.Load() == 0 {
		t.Fatalf("requests %d, ps %d: the first embed was not checked", emb.Requests.Load(), emb.Ps.Load())
	}
	ps := emb.Ps.Load()
	provider.ResetPrepared()
	mustOK(t, "index", "--embed", "--quiet") // nothing left
	if emb.Ps.Load() != ps {
		t.Errorf("an empty queue asked what is loaded (%d -> %d)", ps, emb.Ps.Load())
	}
}

// The built-in default embedder keeps its quiet probe: it is not asked what is loaded.
func TestDefaultEmbedderStaysOnItsOwnQuietProbe(t *testing.T) {
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	srv.SetLoaded()
	e := defaultEnv(t)
	defaultOn(t, srv.URL)
	mustOK(t, "index", e.root, "--quiet", "--no-embed")
	addFunc(t, e, "Get-Gasket")
	hookRun(t)
	if srv.Requests.Load() == 0 {
		t.Fatal("the default embedder did not embed")
	}
	if srv.Ps.Load() != 0 {
		t.Errorf("the default embedder's run asked what is loaded %d time(s)", srv.Ps.Load())
	}
	// without the model it stays silent and remembers, as before
	srv2 := embedtest.New(defaultDims, "other-model")
	defer srv2.Close()
	defaultOn(t, srv2.URL)
	addFunc(t, e, "Get-Shim")
	hookRun(t)
	if srv2.Requests.Load() != 0 || srv2.Ps.Load() != 0 {
		t.Errorf("requests %d, ps %d", srv2.Requests.Load(), srv2.Ps.Load())
	}
}

func TestPluginWarmupOptionsFromSettingsFiles(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "settings.json")
	proj := filepath.Join(dir, "proj.json")
	if modWarmupOption(user, proj) != "" || modWarmupTimeoutOption(user, proj) != "" {
		t.Error("no files: an option was found")
	}
	writeSettings(t, user, `{"pluginConfigs":{"code-index":{"options":{"model_warmup":"on","model_warmup_timeout_seconds":300}}}}`)
	if got := modWarmupOption(user, proj); got != "on" {
		t.Errorf("mode: %q", got)
	}
	if got := modWarmupTimeoutOption(user, proj); got != "300" {
		t.Errorf("timeout: %q", got)
	}
	writeSettings(t, proj, `{"pluginConfigs":{"other":{"options":{"model_warmup":"off"}},"code-index":{"options":{"model_warmup":3,"model_warmup_timeout_seconds":"x"}}}}`)
	if modWarmupOption(user, proj) != "on" || modWarmupTimeoutOption(user, proj) != "300" {
		t.Error("another plugin's option or a value of the wrong type was used")
	}
}

// Precedence of the three sources, end to end through the binary's own loader:
// a config key, then the plugin option (the variable, else the saved option), then the default.
func TestWarmupSettingsPrecedence(t *testing.T) {
	e := setup(t, "")
	show := func() (mode string, timeout float64) {
		var got struct {
			Warmup struct {
				Mode     string  `json:"mode"`
				TimeoutS float64 `json:"timeout_s"`
			} `json:"warmup"`
		}
		if err := json.Unmarshal([]byte(mustOK(t, "config")), &got); err != nil {
			t.Fatal(err)
		}
		return got.Warmup.Mode, got.Warmup.TimeoutS
	}
	t.Setenv(config.PluginWarmupEnv, "")
	t.Setenv(config.PluginWarmupTimeoutEnv, "")
	if m, s := show(); m != "auto" || s != 120 {
		t.Fatalf("defaults: %q %v", m, s)
	}
	writeSettings(t, filepath.Join(claudeDir(), "settings.json"), `{"pluginConfigs":{"code-index":{"options":{"model_warmup":"off","model_warmup_timeout_seconds":200}}}}`)
	if m, s := show(); m != "off" || s != 200 {
		t.Fatalf("saved options: %q %v", m, s)
	}
	t.Setenv(config.PluginWarmupEnv, "on")
	t.Setenv(config.PluginWarmupTimeoutEnv, "40")
	if m, s := show(); m != "on" || s != 40 {
		t.Fatalf("variables win over saved options: %q %v", m, s)
	}
	patchConfig(t, e, map[string]any{"warmup": map[string]any{"mode": "auto", "timeout_s": 77}})
	if m, s := show(); m != "auto" || s != 77 {
		t.Fatalf("config keys win: %q %v", m, s)
	}
	// bad option values are ignored
	patchConfig(t, e, map[string]any{"warmup": map[string]any{}})
	t.Setenv(config.PluginWarmupEnv, "sometimes")
	t.Setenv(config.PluginWarmupTimeoutEnv, "5")
	if m, s := show(); m != "auto" || s != 120 {
		t.Fatalf("bad options: %q %v", m, s)
	}
}
