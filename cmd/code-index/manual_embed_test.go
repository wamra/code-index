package main

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/embedtest"
)

var embeddedLine = regexp.MustCompile(`(?m)^embedded (\d+) chunk\(s\)`)

// quietAboutEmbeddings fails when a run's stderr mentions embedding or Ollama.
func quietAboutEmbeddings(t *testing.T, what, errw string) {
	t.Helper()
	if l := strings.ToLower(errw); strings.Contains(l, "embed") || strings.Contains(l, "ollama") {
		t.Errorf("%s: stderr mentions embeddings: %q", what, errw)
	}
}

func TestManualIndexEmbedsWithTheDefaultEmbedder(t *testing.T) {
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	e := defaultEnv(t)
	defaultOn(t, srv.URL)

	// no embed settings anywhere: a manual run indexes, then embeds, and says so
	code, out, errw := cli(t, "index", e.root, "--quiet")
	m := embeddedLine.FindStringSubmatch(out)
	if code != 0 || m == nil || m[1] == "0" || !strings.Contains(out, "indexed 5") {
		t.Fatalf("first manual index: %d\n%s\n%s", code, out, errw)
	}
	quietAboutEmbeddings(t, "first manual index", errw)
	if got := srv.Texts.Load(); got == 0 || m[1] != strconv.FormatInt(got, 10) {
		t.Errorf("summary says %s chunk(s), the server saw %d texts", m[1], got)
	}
	if st := mustOK(t, "stats"); !strings.Contains(st, "pending 0, failed 0") || !strings.Contains(st, "semantic:    on") {
		t.Errorf("stats after a manual index:\n%s", st)
	}
	if out := mustOK(t, "search", meaningQuery, "--k", "3"); !strings.HasSuffix(strings.TrimSpace(out), "route: vector+body") || !strings.Contains(strings.Split(out, "\n")[0], "function Get-Widget") {
		t.Errorf("search by meaning after a manual index:\n%s", out)
	}

	// nothing new: no line, no request
	reqs := srv.Requests.Load()
	if out := mustOK(t, "index", e.root, "--quiet"); strings.Contains(out, "embedded") || srv.Requests.Load() != reqs {
		t.Errorf("a run with nothing to embed: %q, %d new request(s)", out, srv.Requests.Load()-reqs)
	}

	// --no-embed skips it for one run; the next plain run catches up
	addFunc(t, e, "Get-Gizmo")
	if out := mustOK(t, "index", e.root, "--quiet", "--no-embed"); strings.Contains(out, "embedded") || srv.Requests.Load() != reqs {
		t.Errorf("--no-embed: %q, %d new request(s)", out, srv.Requests.Load()-reqs)
	}
	if out := mustOK(t, "index", e.root, "--quiet"); !embeddedLine.MatchString(out) {
		t.Errorf("the run after --no-embed did not embed:\n%s", out)
	}
	if code, _, errw := cli(t, "index", e.root, "--embed", "--no-embed"); code != 2 || !strings.Contains(errw, "--embed and --no-embed") {
		t.Errorf("both flags: %d %q", code, errw)
	}

	// sweep is a manual run too
	addFunc(t, e, "Get-Cog")
	if out := mustOK(t, "sweep", "--quiet"); !embeddedLine.MatchString(out) {
		t.Errorf("sweep did not embed:\n%s", out)
	}

	// --embed keeps its own report, once
	addFunc(t, e, "Get-Nut")
	if out := mustOK(t, "index", e.root, "--quiet", "--embed"); strings.Count(out, "embedded ") != 1 || !strings.Contains(out, "chunk(s) with ollama|embeddinggemma|") {
		t.Errorf("--embed output:\n%s", out)
	}

	// switched off: the environment, embed.enabled, index.auto_embed
	for _, c := range []struct {
		name         string
		apply, clear func()
	}{
		{"CODE_INDEX_EMBED=off", func() { t.Setenv("CODE_INDEX_EMBED", "off") }, func() { t.Setenv("CODE_INDEX_EMBED", "") }},
		{"embed.enabled false",
			func() { patchConfig(t, e, map[string]any{"embed": map[string]any{"enabled": false}}) },
			func() { patchConfig(t, e, map[string]any{"embed": map[string]any{}}) }},
		{"index.auto_embed false",
			func() { patchConfig(t, e, map[string]any{"index": map[string]any{"auto_embed": false}}) },
			func() { patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1}}) }},
	} {
		c.apply()
		addFunc(t, e, "Get-"+strings.ReplaceAll(c.name, " ", ""))
		before := srv.Requests.Load()
		code, out, errw := cli(t, "index", e.root, "--quiet")
		if code != 0 || strings.Contains(out, "embedded") || srv.Requests.Load() != before {
			t.Errorf("%s: %d %q, %d new request(s)", c.name, code, out, srv.Requests.Load()-before)
		}
		quietAboutEmbeddings(t, c.name, errw)
		c.clear()
	}
	if out := mustOK(t, "index", e.root, "--quiet"); !embeddedLine.MatchString(out) {
		t.Errorf("switched back on, the manual run did not embed:\n%s", out)
	}
}

func TestManualIndexQuietWithoutTheDefaultEmbedder(t *testing.T) {
	e := defaultEnv(t)
	defaultOn(t, closedURL(t)) // no server answers

	run := func(what string) {
		t.Helper()
		code, out, errw := cli(t, "index", e.root, "--quiet")
		if code != 0 || strings.Contains(out, "embedded") || !strings.Contains(out, "failed 0") {
			t.Errorf("%s: %d\n%s", what, code, out)
		}
		quietAboutEmbeddings(t, what, errw)
	}
	run("no server")
	if out := mustOK(t, "search", "Get-Widget"); !strings.Contains(out, "function Get-Widget") {
		t.Errorf("the full-text index is incomplete:\n%s", out)
	}

	// a server that answers but has not pulled the model
	other := embedtest.New(defaultDims, "some-other-model:latest")
	defer other.Close()
	defaultOn(t, other.URL)
	addFunc(t, e, "Get-Bolt")
	run("model missing")
	if other.Requests.Load() != 0 {
		t.Error("embedded with a server that lacks the model")
	}

	// the model is there but embedding fails: still exit 0 and no embedded line
	broken := embedtest.New(defaultDims, defaultModelTag)
	defer broken.Close()
	broken.Down.Store(true)
	defaultOn(t, broken.URL)
	addFunc(t, e, "Get-Pin")
	code, out, _ := cli(t, "index", e.root, "--quiet")
	if code != 0 || strings.Contains(out, "embedded") {
		t.Errorf("failing embeds: %d\n%s", code, out)
	}
}

func TestManualIndexWithAConfiguredEmbedderNeedsEmbed(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := setup(t, srv.URL) // an explicit embedder
	for _, args := range [][]string{{"index", e.root, "--quiet"}, {"sweep", "--quiet"}} {
		if out := mustOK(t, args...); strings.Contains(out, "embedded") || srv.Requests.Load() != 0 {
			t.Fatalf("%v embedded with a configured embedder: %q, %d request(s)", args, out, srv.Requests.Load())
		}
	}
	if out := mustOK(t, "index", e.root, "--quiet", "--embed"); !embeddedLine.MatchString(out) || srv.Texts.Load() == 0 {
		t.Errorf("--embed with a configured embedder:\n%s", out)
	}
	// enabled true with nothing else is explicit too
	patchConfig(t, e, map[string]any{"embed": map[string]any{"enabled": true, "base_url": srv.URL, "model": "fake", "dims": 64}})
	addFunc(t, e, "Get-Nail")
	before := srv.Requests.Load()
	if out := mustOK(t, "index", e.root, "--quiet"); strings.Contains(out, "embedded") || srv.Requests.Load() != before {
		t.Errorf("explicit enabled: %q", out)
	}
}
