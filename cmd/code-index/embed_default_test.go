package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
)

// The default embedder is a local Ollama with the model embeddinggemma. None of
// these tests touches the real one: the test binary switches it off globally
// (TestMain) and each test turns it back on at a fake server through
// CODE_INDEX_OLLAMA.

const defaultModelTag = provider.DefaultEmbedModel + ":latest" // how Ollama lists a pulled model

var defaultDims = func() int { k, _ := provider.KnownEmbedModel(provider.DefaultEmbedModel); return k.Dims }()

// defaultOn switches the built-in embedder on, at url.
func defaultOn(t *testing.T, url string) {
	t.Helper()
	t.Setenv("CODE_INDEX_EMBED", "")
	t.Setenv("CODE_INDEX_OLLAMA", url)
	resetProbeCache()
	t.Cleanup(resetProbeCache)
}

// closedURL is the address of a server that is gone.
func closedURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(nil)
	u := srv.URL
	srv.Close()
	return u
}

const meaningQuery = "function that returns a widget by name"

// hookRun runs one automatic run as its own process and requires it to say
// nothing about embeddings (the fake language server's own note is not ours).
func hookRun(t *testing.T, args ...string) {
	t.Helper()
	code, out, errw, _ := reexec(t, "", append([]string{"index", "--hook"}, args...)...)
	if code != 0 || out != "" || strings.Contains(strings.ToLower(errw), "embed") || strings.Contains(strings.ToLower(errw), "ollama") {
		t.Fatalf("index --hook %v: code %d, stdout %q, stderr %q (it must be silent about embeddings)", args, code, out, errw)
	}
}

func defaultEnv(t *testing.T) env {
	t.Helper()
	e := setupOpts(t, "", "")
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1}})
	return e
}

func TestDefaultEmbedderUsedWhenOllamaAnswers(t *testing.T) {
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	e := defaultEnv(t)
	defaultOn(t, srv.URL)

	mustOK(t, "index", e.root, "--quiet", "--no-embed")
	if srv.Texts.Load() != 0 {
		t.Fatalf("a manual `index --no-embed` embedded %d texts", srv.Texts.Load())
	}
	// no vectors yet: a query is silent and uses full text
	code, out, errw := cli(t, "search", meaningQuery)
	if code != 0 || errw != "" || !strings.HasSuffix(strings.TrimSpace(out), "route: fts+body") {
		t.Fatalf("search before the first embed: %d %q\n%s", code, errw, out)
	}

	// the automatic run embeds without being asked
	hookRun(t)
	first := srv.Texts.Load()
	if first == 0 {
		t.Fatal("the automatic run embedded nothing")
	}
	st := mustOK(t, "stats")
	if !strings.Contains(st, "pending 0, failed 0") || !strings.Contains(st, "ollama|embeddinggemma|") || !strings.Contains(st, "semantic:    on") {
		t.Errorf("stats after the automatic embed:\n%s", st)
	}

	// by meaning: the doc comment of Get-Widget is what the query describes
	out = mustOK(t, "search", meaningQuery, "--k", "3")
	if !strings.HasSuffix(strings.TrimSpace(out), "route: vector+body") || !strings.Contains(strings.Split(out, "\n")[0], "function Get-Widget") {
		t.Fatalf("search by meaning:\n%s", out)
	}
	// the exact name still ranks first, through the name leg
	out = mustOK(t, "search", "Get-Widget")
	if !strings.HasSuffix(strings.TrimSpace(out), "route: name") || !strings.Contains(strings.Split(out, "\n")[0], "function Get-Widget") {
		t.Fatalf("search by name:\n%s", out)
	}
	// --kind filters keep working on the vector leg
	out = mustOK(t, "search", meaningQuery, "--kind", "function", "--k", "5")
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.HasPrefix(l, "[") && !strings.Contains(l, "] function ") {
			t.Errorf("--kind function returned %q", l)
		}
	}
	if out = mustOK(t, "search", "Get-Widget", "--mode", "hybrid"); !strings.Contains(out, "route: hybrid (fts") || !strings.Contains(out, "+vector") {
		t.Errorf("hybrid route:\n%s", out)
	}

	// incremental: a new function embeds only its own chunks
	addFunc(t, e, "Get-Gizmo")
	hookRun(t)
	if delta := srv.Texts.Load() - first; delta == 0 || delta >= first {
		t.Errorf("the second run embedded %d texts after %d on the first (only new chunks should)", delta, first)
	}
	if out = mustOK(t, "search", "Get-Gizmo"); !strings.Contains(out, "function Get-Gizmo") {
		t.Errorf("new function:\n%s", out)
	}
	// nothing pending: an automatic run asks nothing of the server
	reqs := srv.Requests.Load()
	hookRun(t)
	if srv.Requests.Load() != reqs {
		t.Error("a run with nothing to embed sent a request")
	}

	// a partly embedded index (a first embed the deadline cut) is searched by full text,
	// silently, until it is complete: the vector legs alone would see only part of it
	ws, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.DB().Exec(`UPDATE chunks SET embedded_at = NULL WHERE id > (SELECT min(id) FROM chunks)`); err != nil {
		t.Fatal(err)
	}
	ws.Close()
	code, out, errw = cli(t, "search", meaningQuery)
	if code != 0 || errw != "" || !strings.HasSuffix(strings.TrimSpace(out), "route: fts+body") {
		t.Errorf("search of a partly embedded index: %d %q\n%s", code, errw, out)
	}
	if out = mustOK(t, "stats"); !strings.Contains(out, "semantic:    on (1 of ") {
		t.Errorf("stats of a partly embedded index:\n%s", out)
	}
}

func TestDefaultEmbedderQuietWithoutOllama(t *testing.T) {
	e := defaultEnv(t)
	defaultOn(t, closedURL(t))

	mustOK(t, "index", e.root, "--quiet")
	started := time.Now()
	hookRun(t)
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("the run took %s", took)
	}
	if s, ok := readAutoState(e.dbPath); !ok || s.Outcome != "ok" || s.EmbedProbe != provider.ProbeNoServer || strings.Contains(s.Summary, "embed") {
		t.Errorf("auto state: %+v %v", s, ok)
	}
	// everything works through full text, silently
	code, out, errw := cli(t, "search", meaningQuery)
	if code != 0 || errw != "" || !strings.HasSuffix(strings.TrimSpace(out), "route: fts+body") {
		t.Fatalf("search: %d %q\n%s", code, errw, out)
	}
	if out = mustOK(t, "search", "Get-Widget"); !strings.HasSuffix(strings.TrimSpace(out), "route: name") {
		t.Errorf("name search:\n%s", out)
	}
	// the status lines say so and name the commands
	for _, c := range [][]string{{"stats"}, {"stats", "--brief"}} {
		out = mustOK(t, c...)
		if !strings.Contains(out, "semantic:") || !strings.Contains(out, "off: no Ollama answers at ") || !strings.Contains(out, "`ollama pull embeddinggemma`") {
			t.Errorf("%v:\n%s", c, out)
		}
	}
	out = mustOK(t, "doctor") // exit 0: an absent Ollama is not a failure
	if !strings.Contains(out, "ok    embedder") || !strings.Contains(out, "semantic search is off") || !strings.Contains(out, "ollama pull embeddinggemma") {
		t.Errorf("doctor:\n%s", out)
	}
	// asking for vectors explicitly is an error that says how to get them
	if code, _, errw := cli(t, "index", "--embed", e.root, "--quiet"); code != 1 || !strings.Contains(errw, "ollama pull embeddinggemma") {
		t.Errorf("index --embed without Ollama: %d %q", code, errw)
	}
	if code, _, errw := cli(t, "search", "x", "--mode", "vector"); code != 1 || !strings.Contains(errw, "--mode fts") || !strings.Contains(errw, "ollama pull embeddinggemma") {
		t.Errorf("vector mode without Ollama: %d %q", code, errw)
	}

	quietWhenTheModelIsMissing(t, e)
}

// quietWhenTheModelIsMissing is the second half of TestDefaultEmbedderQuietWithoutOllama:
// the server answers but has not pulled the model.
func quietWhenTheModelIsMissing(t *testing.T, e env) {
	srv := embedtest.New(defaultDims, "some-other-model:latest")
	defer srv.Close()
	defaultOn(t, srv.URL)
	hookRun(t)
	if srv.Requests.Load() != 0 {
		t.Error("embedded with a server that lacks the model")
	}
	if s, _ := readAutoState(e.dbPath); s.EmbedProbe != provider.ProbeNoModel {
		t.Errorf("probe state %q", s.EmbedProbe)
	}
	out := mustOK(t, "doctor")
	if !strings.Contains(out, "does not have the model embeddinggemma") || !strings.Contains(out, "`ollama pull embeddinggemma`") {
		t.Errorf("doctor:\n%s", out)
	}
	code, out, errw := cli(t, "search", meaningQuery)
	if code != 0 || errw != "" || !strings.Contains(out, "route: fts") {
		t.Errorf("search: %d %q\n%s", code, errw, out)
	}
}

func TestDefaultEmbedderSwitchedOff(t *testing.T) {
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	e := defaultEnv(t)
	defaultOn(t, srv.URL)
	mustOK(t, "index", e.root, "--quiet", "--no-embed")
	for _, c := range []struct {
		name         string
		apply, clear func()
	}{
		{"embed.enabled false",
			func() { patchConfig(t, e, map[string]any{"embed": map[string]any{"enabled": false}}) },
			func() { patchConfig(t, e, map[string]any{"embed": map[string]any{}}) }},
		{"repos entry",
			func() {
				patchConfig(t, e, map[string]any{"repos": map[string]any{e.root: map[string]any{"embed": map[string]any{"enabled": false}}}})
			},
			func() { patchConfig(t, e, map[string]any{"repos": map[string]any{}}) }},
		{"CODE_INDEX_EMBED=off", func() { t.Setenv("CODE_INDEX_EMBED", "off") }, func() { t.Setenv("CODE_INDEX_EMBED", "") }},
	} {
		c.apply()
		hookRun(t)
		if srv.Requests.Load() != 0 {
			t.Fatalf("%s: the server was used", c.name)
		}
		if out := mustOK(t, "stats"); !strings.Contains(out, "semantic:    off (embed.enabled is false or CODE_INDEX_EMBED is off)") {
			t.Errorf("%s: stats:\n%s", c.name, out)
		}
		if out := mustOK(t, "doctor"); !strings.Contains(out, "not configured: search uses names and full text only") {
			t.Errorf("%s: doctor:\n%s", c.name, out)
		}
		c.clear()
	}
	// switched back on, the same workspace embeds
	hookRun(t)
	if srv.Requests.Load() == 0 {
		t.Error("the default embedder did not come back")
	}
}

func TestExplicitSettingsBeatTheDefault(t *testing.T) {
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()

	// a chosen embedder keeps auto_embed off until the config turns it on
	e := defaultEnv(t)
	defaultOn(t, srv.URL)
	patchConfig(t, e, map[string]any{"embed": map[string]any{"model": provider.DefaultEmbedModel, "base_url": srv.URL}})
	mustOK(t, "index", e.root, "--quiet")
	hookRun(t)
	if srv.Requests.Load() != 0 {
		t.Fatal("an explicit embedder embedded in an automatic run without index.auto_embed")
	}
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_embed": true}})
	addFunc(t, e, "Get-Cog")
	code, _, errw, _ := reexec(t, "", "index", "--hook")
	if code != 0 || srv.Requests.Load() == 0 {
		t.Fatalf("explicit auto_embed true: %d %q requests %d", code, errw, srv.Requests.Load())
	}

}

func TestExplicitAutoEmbedFalseStopsTheDefault(t *testing.T) {
	srv2 := embedtest.New(defaultDims, defaultModelTag)
	defer srv2.Close()
	e2 := defaultEnv(t)
	defaultOn(t, srv2.URL)
	patchConfig(t, e2, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_embed": false}})
	mustOK(t, "index", e2.root, "--quiet")
	hookRun(t)
	if srv2.Requests.Load() != 0 {
		t.Error("the default embedder embedded with index.auto_embed false")
	}
	// ... and enabled true with nothing else is explicit: it embeds only with `index --embed`
	patchConfig(t, e2, map[string]any{"embed": map[string]any{"enabled": true}})
	mustOK(t, "index", e2.root, "--embed", "--quiet")
	if srv2.Requests.Load() == 0 {
		t.Error("index --embed did not embed")
	}
}

func TestAutoEmbedDeadlineCutsAndTheNextRunResumes(t *testing.T) {
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	e := defaultEnv(t)
	defaultOn(t, srv.URL)
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_model_s": 1}})
	mustOK(t, "index", e.root, "--quiet", "--no-embed")

	srv.Delay.Store(int64(5 * time.Second)) // every embed request outlives the 1 s model limit
	code, out, errw, took := reexec(t, "", "index", "--hook", "--status")
	paused := strings.Contains(out, "embedding paused at the deadline")
	if code != 0 || !paused || !strings.Contains(out, "index.auto_model_s") || errw != "" || took > 8*time.Second {
		t.Fatalf("cut run: %d %q %q after %s", code, out, errw, took)
	}
	if s, _ := readAutoState(e.dbPath); s.Outcome != "deadline" {
		t.Errorf("outcome %q", s.Outcome)
	}
	if out := mustOK(t, "stats", "--brief"); strings.Contains(out, "(embedded 0)") == false {
		t.Errorf("a cut run left vectors behind:\n%s", out)
	}

	srv.Delay.Store(0)
	hookRun(t)
	if out := mustOK(t, "stats"); !strings.Contains(out, "pending 0, failed 0") {
		t.Errorf("the next run did not finish the embedding:\n%s", out)
	}
}

func TestAutoEmbedKeepsAnotherEmbeddersVectors(t *testing.T) {
	old := embedtest.New(64, "fake")
	defer old.Close()
	e := setup(t, old.URL) // explicit embedder
	mustOK(t, "index", e.root, "--embed", "--quiet")
	before := mustOK(t, "stats")

	// the explicit settings go away: the default embedder takes over
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	patchConfig(t, e, map[string]any{"embed": map[string]any{}, "index": map[string]any{"auto_debounce_ms": 1}})
	defaultOn(t, srv.URL)
	hookRun(t) // nothing pending: nothing happens
	addFunc(t, e, "Get-Bolt")
	code, out, errw, _ := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || strings.Contains(errw, "embed") || srv.Requests.Load() != 0 || !strings.Contains(out, "kept the vectors made with ollama|fake|64") {
		t.Fatalf("automatic run over another embedder's vectors: %d %q %q requests %d", code, out, errw, srv.Requests.Load())
	}
	if after := mustOK(t, "stats"); !strings.Contains(after, "ollama|fake|64||v1 (64 dims)") || !strings.Contains(before, "pending 0") {
		t.Errorf("the vectors were replaced:\n%s", after)
	}
	if after := mustOK(t, "stats"); !strings.Contains(after, "semantic:    off for this index: its vectors were made with ollama|fake|64") {
		t.Errorf("stats does not say the vectors do not match:\n%s", after)
	}
	// search keeps its guard: a warning and full text
	code, out, errw = cli(t, "search", meaningQuery)
	if code != 0 || !strings.Contains(errw, "the index stores 64") && !strings.Contains(errw, "the index was embedded with") || !strings.Contains(out, "route: fts") {
		t.Errorf("search: %d %q\n%s", code, errw, out)
	}
	// a manual `index --embed` is the explicit way to re-embed
	mustOK(t, "index", e.root, "--embed", "--quiet")
	if after := mustOK(t, "stats"); !strings.Contains(after, "ollama|embeddinggemma|") {
		t.Errorf("index --embed did not re-embed:\n%s", after)
	}
}

func TestEditRunsHonorACachedNegativeProbe(t *testing.T) {
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	e := defaultEnv(t)
	defaultOn(t, srv.URL)
	mustOK(t, "index", e.root, "--quiet", "--no-embed")

	// an earlier run found no server a moment ago
	writeAutoState(e.dbPath, autoState{StartedMS: 1, FinishedMS: 1, Outcome: "ok", EmbedProbe: provider.ProbeNoServer, EmbedProbeMS: time.Now().UnixMilli()})
	hookRun(t, "--event", "edit")
	if srv.Requests.Load() != 0 {
		t.Fatal("an edit run asked again within the retry interval")
	}
	// a session start always asks
	hookRun(t, "--event", "session")
	if srv.Requests.Load() == 0 {
		t.Fatal("a session-start run did not embed")
	}
	if s, _ := readAutoState(e.dbPath); s.EmbedProbe != provider.ProbeOK {
		t.Errorf("probe state %q", s.EmbedProbe)
	}
	// an old negative result is not trusted
	addFunc(t, e, "Get-Cam")
	writeAutoState(e.dbPath, autoState{StartedMS: 1, FinishedMS: 1, Outcome: "ok", EmbedProbe: provider.ProbeNoServer, EmbedProbeMS: time.Now().Add(-time.Hour).UnixMilli()})
	before := srv.Requests.Load()
	hookRun(t, "--event", "edit")
	if srv.Requests.Load() == before {
		t.Error("an hour-old negative probe suppressed the embedding")
	}
}

func TestUntrustedRepoFileCannotChooseTheEmbedder(t *testing.T) {
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	e := defaultEnv(t)
	defaultOn(t, srv.URL)
	mustOK(t, "index", e.root, "--quiet", "--no-embed")
	// the repo file asks for a hosted provider and for auto_embed off: both are dropped
	writeRepoFile(t, e.root, map[string]any{
		"embed": map[string]any{"provider": "openai", "base_url": "https://api.openai.com", "model": "text-embedding-3-small", "enabled": true},
		"index": map[string]any{"auto_embed": false},
	})
	code, out, errw, _ := reexec(t, "", "index", "--hook")
	if code != 0 || out != "" || !strings.Contains(errw, "ignored embed") || !strings.Contains(errw, "ignored index.auto_embed") {
		t.Fatalf("repo file: %d %q %q", code, out, errw)
	}
	if srv.Texts.Load() == 0 {
		t.Error("the default embedder did not run")
	}
	if cfg := mustOK(t, "config"); !strings.Contains(cfg, `"_embed": "default: ollama embeddinggemma at `) || strings.Contains(cfg, "openai") && strings.Contains(cfg, `"provider": "openai"`) {
		t.Errorf("effective config:\n%s", cfg)
	}
}

func TestAutoModelLimitCutsEmbeddingButTheReReadIsKept(t *testing.T) {
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	e := defaultEnv(t)
	defaultOn(t, srv.URL)
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_deadline_s": 60, "auto_model_s": 1}})
	mustOK(t, "index", e.root, "--quiet", "--no-embed")
	addFunc(t, e, "Get-Gadget")

	srv.Delay.Store(int64(5 * time.Second))
	code, out, errw, took := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || !strings.Contains(out, "index.auto_model_s") || strings.Contains(out, "index.auto_deadline_s") || took > 8*time.Second {
		t.Fatalf("cut run: %d %q %q after %s", code, out, errw, took)
	}
	if !isIndexed(t, "Get-Gadget") {
		t.Error("the file was not indexed although only the model stage was cut")
	}
	if s, _ := readAutoState(e.dbPath); s.Outcome != "deadline" {
		t.Errorf("outcome %q", s.Outcome)
	}
}

func TestAutoModelStageIsNotBoundedByTheReReadDeadline(t *testing.T) {
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	e := defaultEnv(t)
	defaultOn(t, srv.URL)
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_deadline_s": 1, "auto_model_s": 60}})
	mustOK(t, "index", e.root, "--quiet", "--no-embed")

	srv.Delay.Store(int64(1500 * time.Millisecond)) // longer than auto_deadline_s, far below auto_model_s
	code, out, errw, took := reexec(t, "", "index", "--hook", "--status")
	if code != 0 || strings.Contains(out+errw, "deadline") || took > 40*time.Second {
		t.Fatalf("run: %d %q %q after %s", code, out, errw, took)
	}
	if s, _ := readAutoState(e.dbPath); s.Outcome != "ok" {
		t.Errorf("outcome %q (%s)", s.Outcome, s.Summary)
	}
	if out := mustOK(t, "stats"); !strings.Contains(out, "pending 0, failed 0") {
		t.Errorf("embedding did not finish:\n%s", out)
	}
}
