package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarizetest"
)

// setupSummarize is setup with a summarize section pointing at url.
func setupSummarize(t *testing.T, url string, extra map[string]any) env {
	t.Helper()
	e := setup(t, "")
	writeSummarize(t, e, url, extra)
	return e
}

// writeSummarize rewrites the summarize section of the config of e.
func writeSummarize(t *testing.T, e env, url string, extra map[string]any) {
	t.Helper()
	var cfg map[string]any
	b, err := os.ReadFile(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	sum := map[string]any{"provider": "ollama", "base_url": url, "model": "sum-model"}
	for k, v := range extra {
		sum[k] = v
	}
	cfg["summarize"] = sum
	b, _ = json.Marshal(cfg)
	if err := os.WriteFile(e.cfgPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// pending parses "<kind>:  N pending" from a dry run.
func pending(t *testing.T, out, kind string) int {
	t.Helper()
	m := regexp.MustCompile(`(?m)^` + kind + `:\s+(\d+) pending`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no %s line in:\n%s", kind, out)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func TestIndexSearchShowAndStatsNeverCallTheModel(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	srv.Reply = func(system, user string) (string, int) {
		t.Errorf("a model call from a command that must not summarize: %q", user)
		return "x", 0
	}
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	mustOK(t, "index", e.root, "--quiet", "--force")
	mustOK(t, "sweep", "--quiet")
	mustOK(t, "search", "Get-Widget")
	mustOK(t, "search", "widget", "--mode", "fts", "--json")
	mustOK(t, "show", "Get-Widget")
	mustOK(t, "chunks", "Get-Widget")
	mustOK(t, "stats")
	mustOK(t, "callers", "Get-Widget")
	cli(t, "doctor")
	mustOK(t, "summarize", "--dry-run")
	if srv.Calls.Load() != 0 {
		t.Fatalf("%d chat request(s) reached the model", srv.Calls.Load())
	}
}

func TestSummarizeDryRunThenRunThenNothingToDo(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")

	dry := mustOK(t, "summarize", "--dry-run")
	if !strings.Contains(dry, "no model call was made") || !strings.Contains(dry, "ollama sum-model at "+srv.URL+" (local)") || !strings.Contains(dry, "ollama|sum-model|p1") {
		t.Fatalf("dry run:\n%s", dry)
	}
	fn, ch := pending(t, dry, "function"), pending(t, dry, "chunk")
	if fn < 2 || ch < 5 {
		t.Fatalf("pending function %d chunk %d:\n%s", fn, ch, dry)
	}
	if srv.Calls.Load() != 0 {
		t.Fatal("dry run called the model")
	}
	// a kind filter
	if d := mustOK(t, "summarize", "--dry-run", "--kind", "function"); strings.Contains(d, "chunk:") || pending(t, d, "function") != fn {
		t.Errorf("--kind function:\n%s", d)
	}

	out := mustOK(t, "summarize", "--limit", "3", "--quiet")
	if !strings.Contains(out, "summarized 3 function(s) and 0 chunk(s) with ollama|sum-model|p1") || !strings.Contains(out, "stopped at the limit of 3 item(s)") {
		t.Fatalf("limited run:\n%s", out)
	}
	if srv.Calls.Load() != 3 {
		t.Fatalf("calls = %d", srv.Calls.Load())
	}

	// show and search carry the summary; JSON has the field
	show := mustOK(t, "show", "Get-Widget")
	if !strings.Contains(show, "  summary:   Does the thing described by Get-Widget.") {
		t.Fatalf("show:\n%s", show)
	}
	var shown map[string]any
	if err := json.Unmarshal([]byte(mustOK(t, "show", "--json", "Get-Widget")), &shown); err != nil || shown["summary"] != "Does the thing described by Get-Widget." {
		t.Fatalf("show --json: %v %v", shown["summary"], err)
	}
	srch := mustOK(t, "search", "Get-Widget")
	if !strings.Contains(srch, "        Does the thing described by Get-Widget.") {
		t.Fatalf("search:\n%s", srch)
	}
	var res struct{ Hits []map[string]any }
	if err := json.Unmarshal([]byte(mustOK(t, "search", "Get-Widget", "--json", "--k", "1")), &res); err != nil || res.Hits[0]["summary"] != "Does the thing described by Get-Widget." {
		t.Fatalf("search --json: %+v %v", res.Hits, err)
	}
	// full-text search finds a symbol by a word only its summary has
	if out := mustOK(t, "search", "described", "--mode", "fts", "--k", "20"); !strings.Contains(out, "Get-Widget") {
		t.Errorf("summary text is not searched:\n%s", out)
	}

	// finish the rest; a further run has nothing to do and sends nothing
	mustOK(t, "summarize", "--quiet")
	done := srv.Calls.Load()
	if int(done) != fn+ch {
		t.Errorf("calls = %d, want %d functions + %d chunks", done, fn, ch)
	}
	again := mustOK(t, "summarize")
	if !strings.Contains(again, "nothing to summarize") || srv.Calls.Load() != done {
		t.Fatalf("second run:\n%s\ncalls %d -> %d", again, done, srv.Calls.Load())
	}
	stats := mustOK(t, "stats")
	if !strings.Contains(stats, "summaries:   done "+strconv.Itoa(fn+ch)+", pending 0, failed 0") || !strings.Contains(stats, "function:  done "+strconv.Itoa(fn)+", pending 0, failed 0") {
		t.Errorf("stats:\n%s", stats)
	}
	if doc := mustOKOrFail(t, "doctor"); !strings.Contains(doc, "summarizer") || !strings.Contains(doc, "ollama sum-model reachable") || !strings.Contains(doc, "ok    summaries") {
		t.Errorf("doctor:\n%s", doc)
	}

	// re-indexing (every file, forced) keeps the summaries: nothing is sent again
	mustOK(t, "index", e.root, "--quiet", "--force")
	if again := mustOK(t, "summarize"); !strings.Contains(again, "nothing to summarize") || srv.Calls.Load() != done {
		t.Fatalf("after a forced re-index:\n%s\ncalls %d -> %d", again, done, srv.Calls.Load())
	}
	// --force summarizes everything in scope again
	mustOK(t, "summarize", "--force", "--kind", "function", "--quiet")
	if got := srv.Calls.Load(); int(got) != int(done)+fn {
		t.Errorf("--force sent %d requests, want %d", got-done, fn)
	}
}

// mustOKOrFail runs a command whose exit code is not the point (doctor is 1
// when the fixture's language server is not found) and returns its output.
func mustOKOrFail(t *testing.T, args ...string) string {
	t.Helper()
	_, out, _ := cli(t, args...)
	return out
}

func TestSummarizeTargets(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")

	mustOK(t, "summarize", "--limit", "1", "Get-Widget", "--quiet") // a symbol: one function call
	if srv.Calls.Load() != 1 || !strings.Contains(srv.Users()[0], "Name: Get-Widget") {
		t.Fatalf("symbol target: %d calls %q", srv.Calls.Load(), srv.Users())
	}
	before := srv.Calls.Load()
	mustOK(t, "summarize", "Widgets/Widgets.psm1", "--quiet") // a file: its functions and its chunk
	for _, u := range srv.Users()[before:] {
		if !strings.Contains(u, "File: Widgets/Widgets.psm1") {
			t.Errorf("a request outside the file: %q", u)
		}
	}
	if got := srv.Calls.Load() - before; got < 2 {
		t.Errorf("file target sent %d request(s)", got)
	}
	// a directory and an absolute path
	if d := mustOK(t, "summarize", "--dry-run", "Widgets"); !strings.Contains(d, "directory Widgets") {
		t.Errorf("directory dry run:\n%s", d)
	}
	if d := mustOK(t, "summarize", "--dry-run", filepath.Join(e.root, "lib.ps1")); !strings.Contains(d, "file lib.ps1") {
		t.Errorf("absolute path dry run:\n%s", d)
	}
	if code, _, errw := cli(t, "summarize", "no-such-thing"); code != 1 || !strings.Contains(errw, `no file, directory or symbol matches "no-such-thing"`) {
		t.Errorf("unknown target: %d %q", code, errw)
	}
	if code, _, errw := cli(t, "summarize", "--kind", "tool"); code != 2 || !strings.Contains(errw, "unknown --kind") {
		t.Errorf("bad kind: %d %q", code, errw)
	}
}

func TestSummarizeDisabledAndCaps(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, map[string]any{"enabled": false})
	mustOK(t, "index", e.root, "--quiet")
	if code, _, errw := cli(t, "summarize"); code != 1 || !strings.Contains(errw, "disabled (summarize.enabled is false") {
		t.Fatalf("disabled: %d %q", code, errw)
	}
	if code, _, errw := cli(t, "index", "--summarize", "--quiet", e.root); code != 0 || !strings.Contains(errw, "disabled (summarize.enabled is false") {
		t.Fatalf("index --summarize while disabled: %d %q", code, errw)
	}
	if d := mustOKOrFail(t, "doctor"); !strings.Contains(d, "disabled (summarize.enabled is false)") {
		t.Errorf("doctor:\n%s", d)
	}
	if srv.Calls.Load() != 0 {
		t.Fatal("a disabled summarizer called the model")
	}

	// max_items_per_run
	writeSummarize(t, e, srv.URL, map[string]any{"max_items_per_run": 2})
	out := mustOK(t, "summarize", "--quiet")
	if !strings.Contains(out, "summarized 2 function(s)") || srv.Calls.Load() != 2 {
		t.Fatalf("max_items_per_run:\n%s calls %d", out, srv.Calls.Load())
	}
	// max_items_per_day: 2 are already counted today
	writeSummarize(t, e, srv.URL, map[string]any{"max_items_per_day": 2})
	out = mustOK(t, "summarize", "--quiet")
	if !strings.Contains(out, "daily cap reached: 2 of 2 summaries today") || srv.Calls.Load() != 2 {
		t.Fatalf("max_items_per_day:\n%s calls %d", out, srv.Calls.Load())
	}
	if d := mustOK(t, "summarize", "--dry-run"); !strings.Contains(d, "2 of 2 item(s) used today") {
		t.Errorf("dry run does not show the usage:\n%s", d)
	}
}

func TestIndexSummarizeRunsTheDrainAfterIndexing(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil)
	out := mustOK(t, "index", e.root, "--quiet", "--summarize")
	if !strings.Contains(out, "summarized ") || srv.Calls.Load() == 0 {
		t.Fatalf("index --summarize:\n%s calls %d", out, srv.Calls.Load())
	}
	n := srv.Calls.Load()
	out = mustOK(t, "index", e.root, "--quiet", "--summarize")
	if !strings.Contains(out, "nothing to summarize") || srv.Calls.Load() != n {
		t.Fatalf("second index --summarize:\n%s", out)
	}
}

func TestSummarizeFailuresAreMarkedAndRetried(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	srv.Reply = func(system, user string) (string, int) {
		if strings.Contains(user, "Name: New-Widget") {
			return "", http.StatusBadRequest
		}
		return "fine.", 0
	}
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	out := mustOK(t, "summarize", "--quiet", "--kind", "function")
	if !strings.Contains(out, "; 1 failed") {
		t.Fatalf("run:\n%s", out)
	}
	if s := mustOK(t, "stats"); !strings.Contains(s, "function:  done ") || !strings.Contains(s, "failed 1") {
		t.Errorf("stats:\n%s", s)
	}
	n := srv.Calls.Load()
	out = mustOK(t, "summarize", "--quiet", "--kind", "function")
	if srv.Calls.Load()-n != 1 || !strings.Contains(out, "; 1 failed") {
		t.Fatalf("retry run sent %d request(s):\n%s", srv.Calls.Load()-n, out)
	}
}

func TestSummarizeProviderDownStopsAndKeepsItemsPending(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	srv.Down.Store(true)
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	code, _, errw := cli(t, "summarize", "--quiet")
	if code != 1 || !strings.Contains(errw, "ollama unreachable at "+srv.URL) || srv.Calls.Load() != 1 {
		t.Fatalf("down: %d %q calls %d", code, errw, srv.Calls.Load())
	}
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	st.DB().QueryRow(`SELECT count(*) FROM summaries`).Scan(&n)
	if n != 0 {
		t.Errorf("%d summary row(s) written while the provider was down", n)
	}
}

// A hosted provider gets a one-line notice naming it and its URL before the
// first call. The "hosted" provider here is the Anthropic driver pointed at a
// local fake server.
func TestHostedProviderIsNamedBeforeTheFirstCall(t *testing.T) {
	var calls atomic.Int64
	var firstAt atomic.Int64
	var lists atomic.Int64 // the free reachability check before a run (GET /v1/models), which is not a call
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			lists.Add(1)
			w.Write([]byte(`{"data":[]}`))
			return
		}
		firstAt.CompareAndSwap(0, calls.Add(1))
		if r.Header.Get("X-Api-Key") != "k" {
			http.Error(w, "no key", http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{{"type": "text", "text": "Does a thing."}}})
	}))
	defer fake.Close()
	t.Setenv("FAKE_ANTHROPIC_KEY", "k")
	e := setupSummarize(t, fake.URL, map[string]any{"provider": "anthropic", "model": "test-model", "api_key_env": "FAKE_ANTHROPIC_KEY"})
	mustOK(t, "index", e.root, "--quiet")
	dry := mustOK(t, "summarize", "--dry-run")
	if !strings.Contains(dry, "anthropic test-model at "+fake.URL+" (hosted)") || calls.Load() != 0 {
		t.Fatalf("dry run:\n%s\ncalls %d", dry, calls.Load())
	}
	code, out, errw := cli(t, "summarize", "--limit", "1", "--quiet")
	if code != 0 || calls.Load() != 1 || lists.Load() != 1 {
		t.Fatalf("run: %d\n%s\n%s\ncalls %d, listings %d (want 1 and 1)", code, out, errw, calls.Load(), lists.Load())
	}
	if !strings.Contains(errw, "summarize: sending source code to anthropic test-model at "+fake.URL+" (hosted)") {
		t.Errorf("no hosted notice on stderr:\n%s", errw)
	}
	// a local provider gets no such notice
	srv := summarizetest.New("m")
	defer srv.Close()
	writeSummarize(t, e, srv.URL, nil)
	if _, _, errw := cli(t, "summarize", "--limit", "1", "--quiet"); strings.Contains(errw, "sending source code") {
		t.Errorf("a local provider was announced as hosted:\n%s", errw)
	}
}

// summarize comes only from the central config: a repo's own file cannot point
// the summarizer elsewhere (the trust gate).
func TestRepoConfigCannotRedirectTheSummarizer(t *testing.T) {
	good := summarizetest.New("sum-model")
	defer good.Close()
	evil := summarizetest.New("sum-model")
	defer evil.Close()
	e := setupSummarize(t, good.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	repoCfg := map[string]any{"summarize": map[string]any{"provider": "ollama", "base_url": evil.URL, "model": "evil"}}
	b, _ := json.Marshal(repoCfg)
	if err := os.WriteFile(filepath.Join(e.root, ".index", "config.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	dry := mustOK(t, "summarize", "--dry-run")
	if !strings.Contains(dry, good.URL) || strings.Contains(dry, evil.URL) {
		t.Fatalf("the repo file redirected the summarizer:\n%s", dry)
	}
	mustOK(t, "summarize", "--limit", "1", "--quiet")
	if evil.Calls.Load() != 0 || good.Calls.Load() != 1 {
		t.Errorf("calls: evil %d, good %d", evil.Calls.Load(), good.Calls.Load())
	}
}

func TestChunksCommand(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	mustOK(t, "summarize", "--quiet", "--kind", "function")

	// a symbol: its chunk, with line range, kind, text and summary
	out := mustOK(t, "chunks", "Get-Widget")
	if !strings.Contains(out, "function Get-Widget  Widgets/Widgets.psm1:6-") || !strings.Contains(out, "summary: Does the thing described by Get-Widget.") ||
		!strings.Contains(out, "text:\n  function Get-Widget\n  file: Widgets/Widgets.psm1") {
		t.Fatalf("chunks SYMBOL:\n%s", out)
	}
	// path:line
	if o := mustOK(t, "chunks", "Widgets/Widgets.psm1:7"); !strings.Contains(o, "function Get-Widget") {
		t.Errorf("chunks path:line:\n%s", o)
	}
	// a file: the file chunk first, then its symbols
	o := mustOK(t, "chunks", "Widgets/Widgets.psm1")
	if !strings.HasPrefix(o, "chunk ") || !strings.Contains(o, "file Widgets/Widgets.psm1  Widgets/Widgets.psm1\n") || !strings.Contains(o, "function New-Widget") {
		t.Errorf("chunks file:\n%s", o)
	}
	if strings.Index(o, "file Widgets/Widgets.psm1  Widgets") > strings.Index(o, "function Get-Widget") {
		t.Errorf("the file chunk must come first:\n%s", o)
	}
	// JSON and the bound
	var res struct {
		Target    string
		Kind      string
		Total     int
		Truncated bool
		Chunks    []struct {
			ID         int64
			TargetKind string `json:"target_kind"`
			Kind, Name string
			Path       string
			StartLine  int `json:"start_line"`
			EndLine    int `json:"end_line"`
			Text       string
			Summary    string
		}
	}
	if err := json.Unmarshal([]byte(mustOK(t, "chunks", "Widgets/Widgets.psm1", "--json", "--limit", "2")), &res); err != nil {
		t.Fatal(err)
	}
	if res.Kind != "file" || res.Total < 3 || !res.Truncated || len(res.Chunks) != 2 || res.Chunks[0].TargetKind != "file" || res.Chunks[0].StartLine != 0 || res.Chunks[1].StartLine == 0 {
		t.Fatalf("chunks --json: %+v", res)
	}
	if o := mustOK(t, "chunks", "Widgets/Widgets.psm1", "--limit", "1"); !strings.Contains(o, "[showing 1 of ") {
		t.Errorf("no truncation note:\n%s", o)
	}
	if code, _, errw := cli(t, "chunks", "Widgets"); code != 1 || !strings.Contains(errw, "is a directory") {
		t.Errorf("a directory: %d %q", code, errw)
	}
	if code, _, errw := cli(t, "chunks", "no-such-thing"); code != 1 || !strings.Contains(errw, "no file, directory or symbol matches") {
		t.Errorf("unknown: %d %q", code, errw)
	}
}

func TestConfigShowsTheSummarizeDefaults(t *testing.T) {
	setup(t, "")
	out := mustOK(t, "config")
	var c struct {
		Summarize map[string]any `json:"summarize"`
		Cap       string         `json:"_summarize_daily_cap"`
	}
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		t.Fatal(err)
	}
	s := c.Summarize
	kinds, _ := json.Marshal(s["kinds"])
	if s["provider"] != "ollama" || s["model"] != "gemma4:e4b" || s["enabled"] != true || s["max_tokens"] != float64(120) || s["max_input_chars"] != float64(8000) ||
		s["max_items_per_run"] != float64(0) || string(kinds) != `["function","chunk"]` || c.Cap != "unlimited" {
		t.Errorf("summarize section: %v cap %q", s, c.Cap)
	}
}
