package search_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

// setupFiles indexes the given files (bash language, fake server).
func setupFiles(t *testing.T, files map[string]string) *workspace {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root, _ = filepath.EvalSymlinks(root)
	st, err := store.Open(filepath.Join(t.TempDir(), "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Config{Languages: map[string]config.Language{
		"bash": {Command: os.Args[0], Args: []string{"-test.run=^$"}, Env: map[string]string{"CODE_INDEX_FAKE_LSP_SERVE": "1"}, Extensions: []string{".sh"}, StartupTimeoutS: 20, RequestTimeoutS: 10},
	}}.Resolved()
	if _, err := indexer.Run(context.Background(), st, cfg, indexer.Options{Root: root, Log: io.Discard, EmptyRetryDelays: []time.Duration{time.Millisecond}}); err != nil {
		t.Fatal(err)
	}
	return &workspace{root, st}
}

func TestKindTextFindsLiteralsAndComments(t *testing.T) {
	w := setup(t)
	hits, route := runBody(t, w, "the target is only known at run time", search.Opts{Kind: "text"})
	if route != "body" || len(hits) == 0 {
		t.Fatalf("route=%s hits=%s", route, names(hits))
	}
	h := hits[0]
	if h.TargetKind != "text" || h.Kind != "text" || h.Path != "main.ps1" || h.Line < 1 || h.EndLine < h.MatchLine || h.MatchLine < h.Line {
		t.Fatalf("hit = %+v", h)
	}
	if !strings.Contains(h.Snippet, "dynamic call") || len([]rune(h.Snippet)) > search.SnippetRunes+3 {
		t.Errorf("snippet = %q", h.Snippet)
	}
	// every hit is a text hit, and the lang / path filters apply
	for _, h := range hits {
		if h.TargetKind != "text" {
			t.Errorf("non-text hit under --kind text: %+v", h)
		}
	}
	hits, _ = runBody(t, w, "the target is only known at run time", search.Opts{Kind: "text", Path: "Widgets/"})
	for _, h := range hits {
		if !strings.Contains(h.Path, "Widgets/") {
			t.Errorf("--path leaked %s", h.Path)
		}
	}
	hits, _ = runBody(t, w, "the target is only known at run time", search.Opts{Kind: "text", Lang: "bash"})
	for _, h := range hits {
		if h.Lang != "bash" {
			t.Errorf("--lang leaked %s", h.Lang)
		}
	}
}

func TestBodyLegJoinsTheFusionAndLabelsTheRoute(t *testing.T) {
	w := setup(t)
	q := "the target is only known at run time"
	for _, mode := range []string{"fts", "hybrid", "auto"} {
		hits, route := runBody(t, w, q, search.Opts{Mode: mode, K: 20})
		if !strings.Contains(route, "body") {
			t.Errorf("%s: route %q does not name the body leg", mode, route)
		}
		found := false
		for _, h := range hits {
			found = found || (h.TargetKind == "text" && h.Path == "main.ps1")
		}
		if !found {
			t.Errorf("%s: no body hit for main.ps1 in %s", mode, names(hits))
		}
	}
	// without the leg nothing changes
	_, route := run(t, w, q, search.Opts{Mode: "fts"})
	if route != "fts" {
		t.Errorf("route without the body leg = %q", route)
	}
	// an identifier with a name hit stays on the name route, as before
	if _, route := runBody(t, w, "Get-Widget", search.Opts{}); route != "name" {
		t.Errorf("identifier route = %q", route)
	}
	// vector mode never uses it
	if _, _, err := search.Run(context.Background(), w.st, "x", search.Opts{Mode: "vector"}); err == nil {
		t.Errorf("vector mode without an embedder should fail")
	}
}

func TestOtherKindsLeaveBodyOut(t *testing.T) {
	w := setup(t)
	hits, route := runBody(t, w, "the target is only known at run time", search.Opts{Mode: "fts", Kind: "function", K: 20})
	if strings.Contains(route, "body") {
		t.Errorf("route %q with --kind function", route)
	}
	for _, h := range hits {
		if h.TargetKind == "text" {
			t.Errorf("text hit with --kind function: %+v", h)
		}
	}
}

func TestKindTextWhenBodySearchIsOff(t *testing.T) {
	w := setup(t)
	if _, _, err := search.Run(context.Background(), w.st, "dynamic call", search.Opts{Kind: "text", NoBody: true}); err == nil || !strings.Contains(err.Error(), "index.body_search") {
		t.Errorf("err = %v", err)
	}
}

func TestIndexWithoutBodyTablesStillSearches(t *testing.T) {
	w := setup(t)
	for _, q := range []string{`DROP TABLE body_fts`, `DROP TABLE body_chunks`} {
		if _, err := w.st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	hits, route := runBody(t, w, "returns a widget by name", search.Opts{Mode: "fts"})
	if route != "fts" || len(hits) == 0 {
		t.Errorf("route=%s hits=%s", route, names(hits))
	}
	hits, route = runBody(t, w, "dynamic call", search.Opts{Kind: "text"})
	if route != "body" || len(hits) != 0 {
		t.Errorf("text search on an index without body text: route=%s hits=%s", route, names(hits))
	}
}

func TestBodyHitsAreCappedAndDeduplicated(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 300; i++ {
		sb.WriteString("echo needleword here\n")
	}
	w := setupFiles(t, map[string]string{"loud.sh": sb.String(), "quiet.sh": "echo a needleword once\n"})
	hits, _ := runBody(t, w, "needleword", search.Opts{Kind: "text", K: 50})
	perFile := map[string]int{}
	for _, h := range hits {
		perFile[h.Path]++
	}
	if perFile["loud.sh"] != 2 || perFile["quiet.sh"] != 1 {
		t.Errorf("hits per file = %v", perFile)
	}
	if hits, _ = runBody(t, w, "needleword", search.Opts{Kind: "text", K: 1}); len(hits) != 1 {
		t.Errorf("k=1 gave %d hits", len(hits))
	}
}

func TestPhraseWindowRanksFirst(t *testing.T) {
	filler := strings.Repeat("echo filler\n", 30)
	w := setupFiles(t, map[string]string{
		"scattered.sh": "# retry\n# jitter\n# with\n# unrelated\n# backoff\n# retry retry retry\n" + filler,
		"phrase.sh":    filler + "# retry with backoff on 503\n",
	})
	hits, _ := runBody(t, w, "retry with backoff", search.Opts{Kind: "text"})
	if len(hits) == 0 || hits[0].Path != "phrase.sh" {
		t.Errorf("hits = %s", names(hits))
	}
}

func TestCamelCaseIdentifiersMatchTheirWords(t *testing.T) {
	w := setupFiles(t, map[string]string{"scan.sh": "# helper\nlooksBinary() {\n  return 0\n}\n"})
	for _, q := range []string{"binary", "binary files", "looks binary"} {
		hits, _ := runBody(t, w, q, search.Opts{Kind: "text"})
		if len(hits) != 1 || hits[0].Path != "scan.sh" || hits[0].MatchLine != 2 {
			t.Errorf("%q: hits = %+v", q, hits)
		}
	}
}
