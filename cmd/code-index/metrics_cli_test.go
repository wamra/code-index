package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/metrics"
)

// tokenOllama is a fake Ollama that reports token counts, as Ollama does: 7
// prompt tokens per embedded text, 120 in and 9 out per chat request. A chat
// request about Invoke-Helper gets an empty reply, which makes that item fail.
func tokenOllama(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/embed":
			var req struct {
				Input []string `json:"input"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			vs := make([][]float32, len(req.Input))
			for i, s := range req.Input {
				vs[i] = embedtest.Vector(s, 64)
			}
			json.NewEncoder(w).Encode(map[string]any{"embeddings": vs, "prompt_eval_count": 7 * len(req.Input)})
		case "/api/chat":
			b, _ := io.ReadAll(r.Body)
			reply := "Fetches a widget by name zorblax."
			if strings.Contains(string(b), "Invoke-Helper") {
				reply = ""
			}
			json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"role": "assistant", "content": reply}, "prompt_eval_count": 120, "eval_count": 9})
		case "/api/tags":
			json.NewEncoder(w).Encode(map[string]any{"models": []map[string]string{{"name": "fake", "model": "fake"}, {"name": "sum-model", "model": "sum-model"}}})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The models and search parts of status: what each model made comes from the
// index, how fast it ran and what search did come from the metrics log that
// embed, summarize, search, show and chunks write beside the database.
func TestStatusModelsAndSearchMetrics(t *testing.T) {
	srv := tokenOllama(t)
	e := setup(t, srv.URL)
	writeSummarize(t, e, srv.URL, nil)
	mustOK(t, "index", e.root, "--embed", "--quiet")
	mustOK(t, "summarize")
	mustOK(t, "index", e.root, "--embed", "--quiet") // now the summaries get vectors too

	// Three searches: one that finds nothing, one answered by the name leg, one that runs the full-text and vector legs.
	mustOK(t, "search", "nosuchtokenanywhere", "--mode", "fts")
	out := mustOK(t, "search", "Get-Widget", "--json")
	if strings.Contains(out, `"legs"`) || strings.Contains(out, `"Legs"`) {
		t.Fatalf("legs are logged, not printed:\n%s", out)
	}
	mustOK(t, "search", "widget", "--mode", "hybrid")
	mustOK(t, "show", "Get-Widget")

	logFile := filepath.Join(filepath.Dir(e.dbPath), metrics.FileName)
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("no metrics log: %v", err)
	}
	for _, private := range []string{"nosuchtoken", "Get-Widget", "lib.ps1", "zorblax"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("the log must hold no query text, content or plain ids, found %q in:\n%s", private, raw)
		}
	}

	before := treeState(t, filepath.Dir(e.root))
	var doc statusDoc
	if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	if after := treeState(t, filepath.Dir(e.root)); after != before {
		t.Fatalf("status changed the tree (it must write nothing, the metrics log included):\nbefore:\n%s\nafter:\n%s", before, after)
	}
	ix := doc.Indexes[0]
	by := map[string]statusModel{}
	for _, m := range ix.Models {
		if m.Current {
			by[m.Stage] = m
		}
	}
	emb, sum, sv := by[metrics.StageEmbed], by[metrics.StageSummarize], by[metrics.StageEmbedSummaries]
	if emb.Items.Done == 0 || emb.Items.Done != emb.Items.Total || emb.Unit != "chunks" || !strings.HasPrefix(emb.Model, "ollama|") || len(emb.ByDay) == 0 {
		t.Fatalf("embed model: %+v", emb)
	}
	if emb.Speed == nil || emb.Speed.Items != emb.Items.Done || emb.Speed.TokIn != 7*emb.Items.Done || emb.Speed.CharsIn == 0 || emb.Speed.Calls == 0 {
		t.Fatalf("embed speed: %+v", emb.Speed)
	}
	if sum.Items.Done == 0 || sum.Items.Failed == 0 || sum.Model != "ollama|sum-model|p1" || len(sum.FailureReasons) != 1 || sum.FailureReasons[0][0] != "empty" || sum.FailureReasons[0][1] != float64(sum.Items.Failed) || len(sum.ByDay) == 0 {
		t.Fatalf("summarize model: %+v", sum)
	}
	if n := sum.Items.Done + sum.Items.Failed; sum.Speed == nil || sum.Speed.Items != n || sum.Speed.Failed != sum.Items.Failed ||
		sum.Speed.TokIn != 120*n || sum.Speed.TokOut != 9*n || sum.Speed.CharsOut == 0 {
		t.Fatalf("summarize speed: %+v", sum.Speed)
	}
	if sv.Items.Done == 0 || sv.Items.Pending != 0 || sv.Unit != "summaries" || sv.Model != emb.Model || len(sv.ByDay) == 0 ||
		sv.Speed == nil || sv.Speed.Items != sv.Items.Done || sv.Speed.TokIn != 7*sv.Items.Done {
		t.Fatalf("summary embedding: %+v speed %+v", sv, sv.Speed)
	}
	s := ix.Search
	if s == nil || s.Searches != 3 || s.Zero != 1 || s.Opens != 1 || s.Opened != 1 || s.EmbedCount != 1 {
		t.Fatalf("search: %+v", s)
	}
	routes := map[string]metrics.RouteStats{}
	for _, r := range s.Routes {
		routes[r.Route] = r
	}
	hybrid := 0
	for r, rs := range routes {
		if strings.HasPrefix(r, "hybrid") {
			hybrid += int(rs.Searches)
		}
	}
	if routes["fts"].Searches != 1 || routes["fts"].Zero != 1 || routes["name"].Searches != 1 || hybrid != 1 {
		t.Fatalf("routes %+v", s.Routes)
	}
	legs := ""
	for _, l := range s.Legs {
		legs += l.Leg + " "
	}
	if !strings.Contains(legs, "vector") || !strings.Contains(legs, "fts") {
		t.Fatalf("the hybrid search should name its legs, got %+v", s.Legs)
	}

	// chunks opens an item too, with the same id as show
	mustOK(t, "chunks", "Get-Widget")
	if n := strings.Count(string(mustRead(t, logFile)), `"e":"open"`); n != 2 {
		t.Fatalf("show and chunks each log one open, got %d", n)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMetricsOffWritesNoLog(t *testing.T) {
	srv := tokenOllama(t)
	e := setup(t, srv.URL)
	writeSummarize(t, e, srv.URL, nil)
	t.Setenv("CODE_INDEX_METRICS", "off")
	mustOK(t, "index", e.root, "--embed", "--quiet")
	mustOK(t, "summarize")
	mustOK(t, "search", "Get-Widget", "--mode", "fts")
	mustOK(t, "show", "Get-Widget")
	mustOK(t, "chunks", "Get-Widget")
	if _, err := os.Stat(filepath.Join(filepath.Dir(e.dbPath), metrics.FileName)); err == nil {
		t.Fatal("a metrics log was written with CODE_INDEX_METRICS=off")
	}
	out := mustOK(t, "status", "--json")
	if strings.Contains(out, `"search"`) || strings.Contains(out, `"speed": {`) {
		t.Fatalf("status reports measurements that were never taken:\n%s", out)
	}
}
