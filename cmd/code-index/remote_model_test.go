package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/provider"
)

// forwardingOllama is a fake local Ollama server that records every request that
// carries text. A real server forwards that text to Ollama's service when the
// model is a cloud model; nothing here leaves the test process.
type forwardingOllama struct {
	*httptest.Server
	// models is what /api/tags lists; a true value marks the entry as one the
	// server reports with remote_model and remote_host.
	models map[string]bool
	// forbidList makes /v1/models answer 403.
	forbidList bool

	mu   sync.Mutex
	sent []string // "path body" of every POST
}

func newForwardingOllama(t *testing.T, models map[string]bool) *forwardingOllama {
	t.Helper()
	f := &forwardingOllama{models: models}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *forwardingOllama) serve(w http.ResponseWriter, r *http.Request) {
	var body []byte
	if r.Method == http.MethodPost {
		body, _ = io.ReadAll(r.Body)
		f.mu.Lock()
		f.sent = append(f.sent, r.URL.Path+" "+string(body))
		f.mu.Unlock()
	}
	var req struct {
		Input []string `json:"input"`
	}
	_ = json.Unmarshal(body, &req)
	vec := func(s string) []float32 { return embedtest.Vector(s, 64) }
	if len(req.Input) > 0 && strings.Contains(string(body), provider.DefaultEmbedModel) {
		vec = func(s string) []float32 { return embedtest.Vector(s, defaultDims) }
	}
	switch r.URL.Path {
	case "/api/tags":
		var ms []map[string]string
		for name, remote := range f.models {
			m := map[string]string{"name": name, "model": name}
			if remote {
				m["remote_model"], m["remote_host"] = "upstream", "https://ollama.com:443"
			}
			ms = append(ms, m)
		}
		json.NewEncoder(w).Encode(map[string]any{"models": ms})
	case "/v1/models":
		if f.forbidList {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var ms []map[string]string
		for name := range f.models {
			ms = append(ms, map[string]string{"id": name})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": ms})
	case "/api/embed":
		var out [][]float32
		for _, s := range req.Input {
			out = append(out, vec(s))
		}
		json.NewEncoder(w).Encode(map[string]any{"embeddings": out})
	case "/v1/embeddings":
		var out []map[string]any
		for i, s := range req.Input {
			out = append(out, map[string]any{"index": i, "embedding": vec(s)})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": out})
	case "/api/chat":
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"content": "Does a thing."}})
	case "/v1/chat/completions":
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "Does a thing."}}}})
	default:
		http.NotFound(w, r)
	}
}

// nothingSent fails when any request carried text to the server.
func (f *forwardingOllama) nothingSent(t *testing.T, what string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) > 0 {
		first := f.sent[0]
		if len(first) > 160 {
			first = first[:160] + "..."
		}
		t.Errorf("%s: %d request(s) carried text to the server, first: %s", what, len(f.sent), first)
	}
	f.sent = nil
}

// refused requires a failing command whose message says the model was refused.
func refused(t *testing.T, what string, code int, out, errw string) {
	t.Helper()
	if code == 0 || !strings.Contains(out+errw, "refused") {
		t.Errorf("%s: want a refusal, got exit %d\nstdout: %s\nstderr: %s", what, code, out, errw)
	}
}

// One command-line case per path: a name that selects a cloud model, and a
// local-looking name the server reports as remote, each over one provider. The
// provider tests cover every provider and name.
type remoteCase struct{ prov, model, listed string }

func TestSummarizeRefusesRemoteModels(t *testing.T) {
	for _, c := range []remoteCase{{provider.Ollama, "x:120b-cloud", "x:120b-cloud"}, {provider.OpenAI, "alias", "alias:latest"}} {
		t.Run(c.prov+"/"+c.model, func(t *testing.T) {
			f := newForwardingOllama(t, map[string]bool{c.listed: true})
			e := setup(t, "")
			writeSummarize(t, e, f.URL, map[string]any{"provider": c.prov, "model": c.model})
			mustOK(t, "index")

			code, out, errw := cli(t, "summarize")
			f.nothingSent(t, "summarize")
			refused(t, "summarize", code, out, errw)

			code, out, errw = cli(t, "index", "--summarize")
			f.nothingSent(t, "index --summarize")
			refused(t, "index --summarize", code, out, errw)

			f.forbidList = true // the openai health check then falls back to a real request
			code, out, errw = cli(t, "doctor")
			f.nothingSent(t, "doctor")
			refused(t, "doctor", code, out, errw)
		})
	}
}

func TestSummarizeDryRunDoesNotCallACloudModelLocal(t *testing.T) {
	f := newForwardingOllama(t, nil)
	e := setup(t, "")
	writeSummarize(t, e, f.URL, map[string]any{"model": "x:cloud"})
	mustOK(t, "index")
	out := mustOK(t, "summarize", "--dry-run")
	if strings.Contains(out, "(local)") || !strings.Contains(out, "refused") {
		t.Errorf("dry run of a cloud model:\n%s", out)
	}
}

func TestEmbedAndSearchRefuseRemoteModels(t *testing.T) {
	for _, c := range []remoteCase{{provider.Ollama, "alias", "alias:latest"}, {provider.OpenAI, "x:cloud", "x:cloud"}} {
		t.Run(c.prov+"/"+c.model, func(t *testing.T) {
			f := newForwardingOllama(t, map[string]bool{c.listed: true})
			e := setup(t, f.URL)
			embed := map[string]any{"provider": c.prov, "base_url": f.URL, "model": c.model, "dims": 64}
			patchConfig(t, e, map[string]any{"embed": embed})
			mustOK(t, "index")
			f.nothingSent(t, "index")

			code, out, errw := cli(t, "index", "--embed")
			f.nothingSent(t, "index --embed")
			refused(t, "index --embed", code, out, errw)

			code, out, errw = cli(t, "search", meaningQuery)
			f.nothingSent(t, "search")
			// a refused name says so at once; an alias has no vectors, so there is nothing to
			// embed a query for (TestModelTurnedRemoteKeepsVectorsAndSendsNothing has them)
			if code != 0 || provider.CloudModelName(c.model) && !strings.Contains(errw, "refused") {
				t.Errorf("search must fall back to full text and say why: exit %d\nstdout: %s\nstderr: %s", code, out, errw)
			}

			f.forbidList = true
			code, out, errw = cli(t, "doctor")
			f.nothingSent(t, "doctor")
			refused(t, "doctor", code, out, errw)
		})
	}
}

// Vectors made while the name pointed at a local model survive when the name
// later turns out to be remote, and the query is not sent.
func TestModelTurnedRemoteKeepsVectorsAndSendsNothing(t *testing.T) {
	f := newForwardingOllama(t, map[string]bool{"alias:latest": false})
	e := setup(t, f.URL)
	patchConfig(t, e, map[string]any{"embed": map[string]any{"provider": "ollama", "base_url": f.URL, "model": "alias", "dims": 64}})
	mustOK(t, "index")
	mustOK(t, "index", "--embed")
	f.mu.Lock()
	f.sent = nil
	f.mu.Unlock()
	before := mustOK(t, "stats")

	f.models = map[string]bool{"alias:latest": true}
	for _, mode := range []string{"auto", "hybrid"} {
		code, out, errw := cli(t, "search", "--mode", mode, meaningQuery)
		f.nothingSent(t, "search --mode "+mode)
		if code != 0 || !strings.Contains(errw, "refused") {
			t.Errorf("search --mode %s: exit %d\nstdout: %s\nstderr: %s", mode, code, out, errw)
		}
	}
	code, out, errw := cli(t, "search", "--mode", "vector", meaningQuery)
	f.nothingSent(t, "search --mode vector")
	refused(t, "search --mode vector", code, out, errw)

	// a new prefix changes the fingerprint, which would reset the stored vectors
	patchConfig(t, e, map[string]any{"embed": map[string]any{"provider": "ollama", "base_url": f.URL, "model": "alias", "dims": 64, "doc_prefix": "new: "}})
	code, out, errw = cli(t, "index", "--embed")
	f.nothingSent(t, "index --embed")
	refused(t, "index --embed", code, out, errw)
	patchConfig(t, e, map[string]any{"embed": map[string]any{"provider": "ollama", "base_url": f.URL, "model": "alias", "dims": 64}})
	f.models = map[string]bool{"alias:latest": false}
	if after := mustOK(t, "stats"); vectorLine(before) != vectorLine(after) {
		t.Errorf("stored vectors changed:\nbefore: %s\nafter:  %s", vectorLine(before), vectorLine(after))
	}
}

func vectorLine(stats string) string {
	var out []string
	for _, l := range strings.Split(stats, "\n") {
		if strings.Contains(l, "embed") || strings.Contains(l, "vector") || strings.HasPrefix(l, "semantic") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// The built-in embedder never picks a remote model, and stays silent about it in
// automatic runs.
func TestDefaultEmbedderNeverPicksARemoteModel(t *testing.T) {
	for name, models := range map[string]map[string]bool{
		"default name is remote":     {defaultModelTag: true},
		"only a cloud tag is listed": {provider.DefaultEmbedModel + ":cloud": false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newForwardingOllama(t, models)
			defaultEnv(t)
			defaultOn(t, f.URL)

			mustOK(t, "index")
			f.nothingSent(t, "index")
			hookRun(t)
			f.nothingSent(t, "index --hook")
			mustOK(t, "search", meaningQuery)
			f.nothingSent(t, "search")
			code, out, errw := cli(t, "index", "--embed")
			f.nothingSent(t, "index --embed")
			if code == 0 {
				t.Errorf("index --embed: exit 0\nstdout: %s\nstderr: %s", out, errw)
			}
			_, out, _ = cli(t, "doctor")
			f.nothingSent(t, "doctor")
			if strings.Contains(out, "default local embedder:") {
				t.Errorf("doctor uses it:\n%s", out)
			}
		})
	}
}

func TestProbeSkipsRemoteVariants(t *testing.T) {
	for name, want := range map[string]struct {
		listed string
		remote bool
		state  string
	}{
		"cloud suffix":   {provider.DefaultEmbedModel + ":300m-cloud", false, provider.ProbeNoModel},
		"remote variant": {provider.DefaultEmbedModel + ":300m", true, provider.ProbeNoModel},
		"local variant":  {provider.DefaultEmbedModel + ":300m", false, provider.ProbeOK},
		"remote default": {defaultModelTag, true, provider.ProbeRemote},
	} {
		f := newForwardingOllama(t, map[string]bool{want.listed: want.remote})
		if got, err := provider.ProbeOllama(t.Context(), f.URL, provider.DefaultEmbedModel); got != want.state {
			t.Errorf("%s: %s (%v), want %s", name, got, err, want.state)
		}
		f.nothingSent(t, name)
	}
}

func TestAutomaticRunRefusesRemoteModels(t *testing.T) {
	f := newForwardingOllama(t, map[string]bool{"x:cloud": true})
	e := setup(t, f.URL)
	patchConfig(t, e, map[string]any{
		"embed": map[string]any{"provider": "ollama", "base_url": f.URL, "model": "x:cloud", "dims": 64},
		"index": map[string]any{"auto_embed": true, "auto_summarize": true, "auto_debounce_ms": 1},
	})
	writeSummarize(t, e, f.URL, map[string]any{"model": "x:cloud"})
	mustOK(t, "index")
	code, out, errw, _ := reexec(t, "", "index", "--hook")
	f.nothingSent(t, "index --hook")
	if code != 0 || !strings.Contains(errw, "refused") {
		t.Errorf("index --hook: exit %d\nstdout: %s\nstderr: %s", code, out, errw)
	}
}
