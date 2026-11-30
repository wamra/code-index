package search_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/lsptest"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

func TestMain(m *testing.M) {
	if os.Getenv("CODE_INDEX_FAKE_LSP_SERVE") == "1" {
		lsptest.Main()
		return
	}
	os.Exit(m.Run())
}

// workspace is an indexed copy of the PowerShell fixture plus a shell file.
type workspace struct {
	root string
	st   *store.Store
}

func setup(t *testing.T) *workspace {
	t.Helper()
	root := t.TempDir()
	src := "../../testdata/fixture-ps"
	filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(root, rel), 0o755)
		}
		b, _ := os.ReadFile(p)
		return os.WriteFile(filepath.Join(root, rel), b, 0o644)
	})
	os.WriteFile(filepath.Join(root, "deploy.sh"), []byte("# Uploads the build.\ndeploy_release() {\n}\n"), 0o644)
	root, _ = filepath.EvalSymlinks(root)
	st, err := store.Open(filepath.Join(t.TempDir(), "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Config{Languages: map[string]config.Language{
		"powershell": {Command: os.Args[0], Args: []string{"-test.run=^$"}, Env: map[string]string{"CODE_INDEX_FAKE_LSP_SERVE": "1"}, Extensions: []string{".ps1", ".psm1", ".psd1"}, StartupTimeoutS: 20, RequestTimeoutS: 10},
		"bash":       {Command: os.Args[0], Args: []string{"-test.run=^$"}, Env: map[string]string{"CODE_INDEX_FAKE_LSP_SERVE": "1"}, Extensions: []string{".sh"}, StartupTimeoutS: 20, RequestTimeoutS: 10},
	}}.Resolved()
	if _, err := indexer.Run(context.Background(), st, cfg, indexer.Options{Root: root, Log: io.Discard, EmptyRetryDelays: []time.Duration{time.Millisecond}}); err != nil {
		t.Fatal(err)
	}
	return &workspace{root, st}
}

func names(hits []search.Hit) string {
	var out []string
	for _, h := range hits {
		out = append(out, h.Qualified)
	}
	return strings.Join(out, ",")
}

// run searches without the body text leg, so the tests of the other legs see their own routes;
// body_test.go searches with it (runBody).
func run(t *testing.T, w *workspace, q string, o search.Opts) ([]search.Hit, string) {
	t.Helper()
	o.NoBody = true
	return runBody(t, w, q, o)
}

func runBody(t *testing.T, w *workspace, q string, o search.Opts) ([]search.Hit, string) {
	t.Helper()
	o.Root = w.root
	hits, route, err := search.Run(context.Background(), w.st, q, o)
	if err != nil {
		t.Fatal(err)
	}
	return hits, route
}

func TestIdentifierQueryRanksDefinitionFirst(t *testing.T) {
	w := setup(t)
	hits, route := run(t, w, "Get-Widget", search.Opts{})
	if route != "name" || len(hits) == 0 {
		t.Fatalf("route=%s hits=%v", route, names(hits))
	}
	h := hits[0]
	if h.Qualified != "Get-Widget" || h.Kind != "function" || h.Path != "Widgets/Widgets.psm1" || h.Line != 6 || h.Signature != "function Get-Widget" {
		t.Errorf("top hit = %+v", h)
	}
	// substring and case-insensitive
	hits, _ = run(t, w, "widget", search.Opts{})
	if !strings.Contains(names(hits), "Get-Widget") || !strings.Contains(names(hits), "New-Widget") {
		t.Errorf("widget -> %s", names(hits))
	}
	// a path-shaped query finds the symbols of that file
	hits, _ = run(t, w, "Widgets/Widgets.psm1", search.Opts{})
	if len(hits) < 2 || hits[0].Path != "Widgets/Widgets.psm1" {
		t.Errorf("path query -> %s", names(hits))
	}
	// too short for trigram: no name hits, falls through to full text without error
	if _, _, err := search.Run(context.Background(), w.st, "gw", search.Opts{}); err != nil {
		t.Errorf("short query: %v", err)
	}
}

func TestPlainLanguageFallsBackToFullText(t *testing.T) {
	w := setup(t)
	hits, route := run(t, w, "function that returns a widget by name", search.Opts{K: 3})
	if route != "fts" || len(hits) == 0 || hits[0].Qualified != "Get-Widget" {
		t.Fatalf("route=%s hits=%s", route, names(hits))
	}
	if len(hits) > 3 {
		t.Errorf("k not honored: %d hits", len(hits))
	}
}

func TestFilters(t *testing.T) {
	w := setup(t)
	hits, _ := run(t, w, "widget", search.Opts{Kind: "function", Lang: "powershell", K: 20})
	for _, h := range hits {
		if h.Kind != "function" || h.Lang != "powershell" {
			t.Errorf("filter leak: %+v", h)
		}
	}
	hits, _ = run(t, w, "widget", search.Opts{Path: "Widgets/", K: 20})
	if len(hits) == 0 {
		t.Fatal("no hits under Widgets/")
	}
	for _, h := range hits {
		if !strings.HasPrefix(h.Path, "Widgets/") {
			t.Errorf("path filter leak: %+v", h)
		}
	}
	hits, _ = run(t, w, "deploy_release", search.Opts{Lang: "powershell"})
	if len(hits) != 0 {
		t.Errorf("lang filter should exclude the bash symbol: %s", names(hits))
	}
	hits, _ = run(t, w, "Widgets", search.Opts{Mode: "fts", Kind: "file", K: 20})
	if len(hits) == 0 || hits[0].Kind != "file" || hits[0].TargetKind != "file" {
		t.Errorf("kind=file: %+v", hits)
	}
}

func TestStaleMarker(t *testing.T) {
	w := setup(t)
	os.WriteFile(filepath.Join(w.root, "lib.ps1"), []byte("function Invoke-Helper {\n  # changed\n}\n"), 0o644)
	os.Remove(filepath.Join(w.root, "deploy.sh"))
	hits, _ := run(t, w, "Invoke-Helper", search.Opts{})
	if len(hits) == 0 || hits[0].Stale != "modified" {
		t.Errorf("modified file: %+v", hits)
	}
	hits, _ = run(t, w, "deploy_release", search.Opts{})
	if len(hits) == 0 || hits[0].Stale != "deleted" {
		t.Errorf("deleted file: %+v", hits)
	}
	hits, _ = run(t, w, "Get-Widget", search.Opts{})
	if hits[0].Stale != "" {
		t.Errorf("untouched file marked stale: %+v", hits[0])
	}
}

func embedder(t *testing.T, url, model string) provider.Embedder {
	e, err := provider.NewEmbedder(provider.EmbedConfig{Provider: provider.Ollama, BaseURL: url, Model: model, Dims: 64,
		DocPrefix: provider.Str(""), QueryPrefix: provider.Str("")})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestVectorRoutingWithEmbedder(t *testing.T) {
	srv := embedtest.New(64, "fake", "other")
	defer srv.Close()
	w := setup(t)
	e := embedder(t, srv.URL, "fake")
	ctx := context.Background()

	var warnings []string
	opts := search.Opts{Embedder: e, Warn: func(m string) { warnings = append(warnings, m) }}

	// configured but nothing embedded yet: auto falls back to full text and says why
	hits, route := run(t, w, "returns a widget by name", opts)
	if route != "fts" || len(hits) == 0 || len(warnings) != 1 || !strings.Contains(warnings[0], "no embeddings stored yet") {
		t.Fatalf("before embedding: route=%s warnings=%v", route, warnings)
	}
	if _, _, err := search.Run(ctx, w.st, "x", search.Opts{Mode: "vector", Embedder: e}); !errors.Is(err, search.ErrNoVectors) {
		t.Errorf("vector before embedding: %v", err)
	}
	if _, _, err := search.Run(ctx, w.st, "x", search.Opts{Mode: "vector"}); !errors.Is(err, search.ErrNoVectors) {
		t.Errorf("vector without embedder: %v", err)
	}

	if n, err := embed.Drain(ctx, w.st, e, embed.Opts{}); err != nil || n == 0 {
		t.Fatalf("drain: n=%d err=%v", n, err)
	}

	warnings = nil
	hits, route = run(t, w, "returns a widget by name", opts)
	if route != "vector" || len(hits) == 0 || hits[0].Qualified != "Get-Widget" || len(warnings) != 0 {
		t.Fatalf("auto after embedding: route=%s hits=%s warnings=%v", route, names(hits), warnings)
	}
	// an identifier still goes to the name index
	if _, route = run(t, w, "Get-Widget", opts); route != "name" {
		t.Errorf("identifier route = %s", route)
	}
	// single bare word that matches no name falls through to the vector index
	if _, route = run(t, w, "uploads", opts); route != "vector" {
		t.Errorf("fall-through route = %s", route)
	}
	// filters apply inside the KNN
	hits, _ = run(t, w, "returns a widget by name", search.Opts{Mode: "vector", Embedder: e, Kind: "function", Lang: "bash", K: 20})
	for _, h := range hits {
		if h.Kind != "function" || h.Lang != "bash" {
			t.Errorf("vector filter leak: %+v", h)
		}
	}
	if len(hits) != 1 || hits[0].Qualified != "deploy_release" {
		t.Errorf("vector kind+lang filter -> %s", names(hits))
	}
	hits, _ = run(t, w, "returns a widget by name", search.Opts{Mode: "vector", Embedder: e, Path: "Widgets/", K: 20})
	if len(hits) == 0 || !strings.HasPrefix(hits[0].Path, "Widgets/") {
		t.Errorf("vector path filter -> %+v", hits)
	}

	hits, route = run(t, w, "returns a widget by name", search.Opts{Mode: "hybrid", Embedder: e})
	if route != "hybrid (fts+vector)" || len(hits) == 0 || hits[0].Qualified != "Get-Widget" {
		t.Errorf("hybrid: route=%s hits=%s", route, names(hits))
	}
	hits, route = run(t, w, "returns a widget by name", search.Opts{Mode: "fts", Embedder: e})
	if route != "fts" || len(hits) == 0 {
		t.Errorf("fts mode: route=%s", route)
	}

	// provider down at query time: auto degrades to full text with a warning, vector fails
	srv.Down.Store(true)
	warnings = nil
	hits, route = run(t, w, "returns a widget by name", opts)
	if route != "fts" || len(hits) == 0 || len(warnings) != 1 || !strings.Contains(warnings[0], "unreachable") {
		t.Errorf("down: route=%s warnings=%v", route, warnings)
	}
	if _, _, err := search.Run(ctx, w.st, "x", search.Opts{Mode: "vector", Embedder: e}); !errors.Is(err, provider.ErrDown) {
		t.Errorf("vector while down: %v", err)
	}
	srv.Down.Store(false)

	// a different embedder: vectors of another model must not be searched
	warnings = nil
	other := embedder(t, srv.URL, "other")
	_, route = run(t, w, "returns a widget by name", search.Opts{Embedder: other, Warn: opts.Warn})
	if route != "fts" || len(warnings) != 1 || !strings.Contains(warnings[0], "re-embed") {
		t.Errorf("fingerprint mismatch: route=%s warnings=%v", route, warnings)
	}
}

func TestEmptyAndUnknownMode(t *testing.T) {
	w := setup(t)
	if _, _, err := search.Run(context.Background(), w.st, "  ", search.Opts{}); err == nil {
		t.Error("empty query must fail")
	}
	if _, _, err := search.Run(context.Background(), w.st, "x", search.Opts{Mode: "nope"}); err == nil {
		t.Error("unknown mode must fail")
	}
}

func TestSummariesAreSearchableAndShownOnHits(t *testing.T) {
	w := setup(t)
	ctx := context.Background()
	db := w.st.DB()
	const q = "reticulates splines"
	before, _ := run(t, w, q, search.Opts{Mode: "fts"})
	for _, h := range before {
		if h.Summary != "" {
			t.Fatalf("a hit has a summary before any was made: %+v", h)
		}
	}

	var symKey, fileKey string
	db.QueryRow(`SELECT summary_key FROM symbols WHERE name='deploy_release'`).Scan(&symKey)
	db.QueryRow(`SELECT summary_key FROM chunks WHERE target_kind='file' AND file_id=(SELECT id FROM files WHERE path='deploy.sh')`).Scan(&fileKey)
	if symKey == "" || fileKey == "" {
		t.Fatalf("keys: %q %q", symKey, fileKey)
	}
	if err := store.SummaryOK(ctx, db, symKey, store.SummaryFunction, "fp", "Reticulates splines before it ships the build."); err != nil {
		t.Fatal(err)
	}
	if err := store.SummaryOK(ctx, db, fileKey, store.SummaryChunk, "fp", "Release script."); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"fts", "auto", "hybrid"} {
		hits, _ := run(t, w, q, search.Opts{Mode: mode})
		if len(hits) == 0 || hits[0].Qualified != "deploy_release" || hits[0].Summary != "Reticulates splines before it ships the build." {
			t.Errorf("mode %s: hits %v %+v", mode, names(hits), hits)
		}
	}
	// the file hit carries the file's summary
	hits, _ := run(t, w, "deploy.sh", search.Opts{Kind: "file"})
	if len(hits) == 0 || hits[0].Kind != "file" || hits[0].Summary != "Release script." {
		t.Errorf("file hit: %+v", hits)
	}
	// a failed summary is neither shown nor searched
	db.Exec(`UPDATE summaries SET status='failed', text=NULL WHERE content_key=?`, symKey)
	hits, _ = run(t, w, "Reticulates", search.Opts{Mode: "fts"})
	for _, h := range hits {
		if h.Summary != "" {
			t.Errorf("a failed summary is shown: %+v", h)
		}
	}
}

func TestSlowEmbedderFallsBackToFullTextAndSaysSo(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	w := setup(t)
	e := embedder(t, srv.URL, "fake")
	if n, err := embed.Drain(context.Background(), w.st, e, embed.Opts{}); err != nil || n == 0 {
		t.Fatalf("drain: n=%d err=%v", n, err)
	}
	srv.Delay.Store(int64(3 * time.Second))
	var warnings []string
	tune := config.SearchConfig{EmbedTimeoutMS: 100}
	start := time.Now()
	hits, route := run(t, w, "returns a widget by name", search.Opts{Embedder: e, Tuning: tune, Warn: func(m string) { warnings = append(warnings, m) }})
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the query waited %s for a 100ms deadline", d)
	}
	if route != "fts" || len(hits) == 0 {
		t.Errorf("route=%s hits=%d", route, len(hits))
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "timed out after 100ms") || !strings.Contains(warnings[0], "full-text") {
		t.Errorf("warnings = %v", warnings)
	}
	// hybrid skips only the vector leg
	warnings = nil
	_, route = run(t, w, "returns a widget by name", search.Opts{Mode: "hybrid", Embedder: e, Tuning: tune, Warn: func(m string) { warnings = append(warnings, m) }})
	if route != "hybrid (fts)" || len(warnings) != 1 || !strings.Contains(warnings[0], "timed out") {
		t.Errorf("hybrid: route=%s warnings=%v", route, warnings)
	}
	// vector mode has nothing to fall back to
	var te *search.EmbedTimeoutError
	if _, _, err := search.Run(context.Background(), w.st, "x", search.Opts{Mode: "vector", Embedder: e, Tuning: tune}); !errors.As(err, &te) {
		t.Errorf("vector mode: %v", err)
	}
	// a fast embedder within the deadline is used
	srv.Delay.Store(0)
	warnings = nil
	_, route = run(t, w, "returns a widget by name", search.Opts{Embedder: e, Tuning: tune, Warn: func(m string) { warnings = append(warnings, m) }})
	if route != "vector" || len(warnings) != 0 {
		t.Errorf("fast embedder: route=%s warnings=%v", route, warnings)
	}
}

func TestMaxTermsCapsFullTextTerms(t *testing.T) {
	w := setup(t)
	// "widget" is the last of four terms: with all four it matches, capped to
	// two it does not
	q := "zzalpha zzbeta zzgamma widget"
	hits, _ := run(t, w, q, search.Opts{Mode: "fts", Tuning: config.SearchConfig{MaxTerms: 4}})
	if len(hits) == 0 {
		t.Fatal("the uncapped query finds nothing")
	}
	hits, _ = run(t, w, q, search.Opts{Mode: "fts", Tuning: config.SearchConfig{MaxTerms: 2}})
	if len(hits) != 0 {
		t.Errorf("max_terms=2 still matched on the fourth term: %s", names(hits))
	}
}
