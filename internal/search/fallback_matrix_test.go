package search_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/matrixtest"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/search"
)

// stubEmbedder answers a query embedding by script. Its size and fingerprint
// are those of the embedder that filled the index unless a test changes them.
type stubEmbedder struct {
	dims  int
	fp    string
	embed func(ctx context.Context) ([][]float32, error)
	calls int
}

func (s *stubEmbedder) Dims() int                    { return s.dims }
func (s *stubEmbedder) Fingerprint() string          { return s.fp }
func (s *stubEmbedder) Health(context.Context) error { return nil }
func (s *stubEmbedder) Embed(ctx context.Context, texts []string, prefix string) ([][]float32, error) {
	s.calls++
	return s.embed(ctx)
}

const fallbackTimeout = 30 * time.Millisecond

var errRemote = &provider.RemoteModelError{Model: "m", Why: "listed as remote"}

// fallbackOutcome is what a search must do when its embedder cannot serve.
type fallbackOutcome struct {
	route    string
	err      error  // the class of the error, nil for an answer
	warning  string // part of the one warning, "" for none
	embedded int    // query embeddings asked of the embedder
}

// expectedFallback is the oracle of the fallback matrix, from the doc comments
// of isDown, embedWarning, vectorReady and EmbedTimeoutError: an embedder that
// is down for this search (a timeout, a refused remote model) leaves hybrid
// and auto with the full-text answer and a warning that says why; an embedder
// that does not fit the stored vectors (another size, another model) is not
// asked at all; any other failure is an error in every mode; vector mode has
// nothing to fall back to.
func expectedFallback(mode, failure, storedFP string) fallbackOutcome {
	var why string
	asked := 1
	switch failure {
	case "timeout":
		why = "the embedder timed out after " + fallbackTimeout.String() + ", "
	case "remote-model":
		why = errRemote.Error() + "; " // the refusal in full, then what search does instead
	case "other-size":
		why, asked = "the embedder produces 32 dimensions, the index stores 64 (run `code-index index --embed` to re-embed)", 0
	case "other-model":
		why, asked = `the index was embedded with "`+storedFP+`", the configured embedder is "other|fingerprint" (run `+"`code-index index --embed`"+` to re-embed)`, 0
	case "broken":
		return fallbackOutcome{err: provider.ErrBroken, embedded: 1}
	}
	fits := asked == 1
	switch mode {
	case "vector":
		switch {
		case !fits:
			return fallbackOutcome{err: search.ErrNoVectors}
		case failure == "timeout":
			return fallbackOutcome{err: context.DeadlineExceeded, embedded: 1}
		}
		return fallbackOutcome{err: provider.ErrRemoteModel, embedded: 1}
	case "hybrid":
		if !fits {
			return fallbackOutcome{route: "hybrid (fts)", warning: "skipping the vector leg: " + why}
		}
		return fallbackOutcome{route: "hybrid (fts)", warning: why + "skipping the vector leg", embedded: 1}
	}
	if !fits {
		return fallbackOutcome{route: "fts", warning: "using full-text search: " + why}
	}
	return fallbackOutcome{route: "fts", warning: why + "using full-text search", embedded: 1}
}

func TestSearchFallbackMatrix(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	real := embedder(t, srv.URL, "fake")
	w := givenEmbeddedWorkspace(t, real)

	// Full: 15 combinations; whether a failure is a fallback, a refusal or an
	// error depends on the mode and the kind of failure together.
	m := matrixtest.Matrix{
		Name: "search fallback by embedder failure",
		Dims: []matrixtest.Dim{
			{Name: "mode", Levels: []string{"auto", "hybrid", "vector"}},
			{Name: "failure", Levels: []string{"timeout", "remote-model", "other-size", "other-model", "broken"}},
		},
		Strategy: matrixtest.Full,
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		e := &stubEmbedder{dims: 64, fp: real.Fingerprint()}
		switch c.Get("failure") {
		case "timeout":
			e.embed = func(ctx context.Context) ([][]float32, error) { <-ctx.Done(); return nil, ctx.Err() }
		case "remote-model":
			e.embed = func(context.Context) ([][]float32, error) {
				return nil, errRemote
			}
		case "other-size":
			e.dims = 32
		case "other-model":
			e.fp = "other|fingerprint"
		case "broken":
			e.embed = func(context.Context) ([][]float32, error) { return nil, provider.ErrBroken }
		}
		want := expectedFallback(c.Get("mode"), c.Get("failure"), real.Fingerprint())

		hits, route, warnings, err := whenSearching(w, "returns a widget by name", search.Opts{
			Mode: c.Get("mode"), Embedder: e, Tuning: config.SearchConfig{EmbedTimeoutMS: int(fallbackTimeout / time.Millisecond)},
		})

		if e.calls != want.embedded {
			t.Errorf("the embedder was asked %d time(s), want %d", e.calls, want.embedded)
		}
		if want.err != nil {
			if !errors.Is(err, want.err) || len(hits) != 0 {
				t.Fatalf("err = %v with %d hit(s), want the class %v and none", err, len(hits), want.err)
			}
			var te *search.EmbedTimeoutError
			if c.Is("failure", "timeout") && (!errors.As(err, &te) || te.After != fallbackTimeout) {
				t.Errorf("err = %v, want an EmbedTimeoutError after %s", err, fallbackTimeout)
			}
			return
		}
		if err != nil {
			t.Fatalf("search failed: %v", err)
		}
		if route != want.route {
			t.Errorf("route = %q, want %q", route, want.route)
		}
		if len(warnings) != 1 || !strings.Contains(warnings[0], want.warning) {
			t.Errorf("warnings = %q, want one with %q", warnings, want.warning)
		}
		// the full-text answer is still the right one
		if len(hits) == 0 || hits[0].Name != "Get-Widget" {
			t.Errorf("hits = %s, want Get-Widget first", names(hits))
		}
	})
}

// Staleness says whether a file still is what was indexed, reading the file
// only when its size or modification time moved.
func TestStaleness(t *testing.T) {
	w := setup(t)
	var mtime, size int64
	var sha string
	if err := w.st.DB().QueryRow(`SELECT mtime, size, sha256 FROM files WHERE path='lib.ps1'`).Scan(&mtime, &size, &sha); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(w.root, "lib.ps1")
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	stale := func() string { return search.Staleness(w.root, "lib.ps1", mtime, size, sha) }

	if got := stale(); got != "" {
		t.Errorf("an untouched file is %q", got)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(file, later, later); err != nil {
		t.Fatal(err)
	}
	if got := stale(); got != "" {
		t.Errorf("a file with a new time and the same content is %q", got)
	}
	// same size, other content
	flipped := append([]byte(nil), original...)
	flipped[0] ^= 0x01
	if err := os.WriteFile(file, flipped, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := stale(); got != "modified" {
		t.Errorf("a file with other content of the same size is %q, want modified", got)
	}
	if err := os.WriteFile(file, append(original, "# more\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := stale(); got != "modified" {
		t.Errorf("a longer file is %q, want modified", got)
	}
	// a search hit carries the same verdict
	hits, _, _, err := whenSearching(w, "Invoke-Helper", search.Opts{Mode: "fts"})
	if err != nil || len(hits) == 0 || hits[0].Path != "lib.ps1" || hits[0].Stale != "modified" {
		t.Errorf("hits = %+v, %v; want lib.ps1 marked modified", hits, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if got := stale(); got != "deleted" {
		t.Errorf("a removed file is %q, want deleted", got)
	}
	if got := search.Staleness(w.root, "never/was.ps1", 1, 1, "x"); got != "deleted" {
		t.Errorf("a file that never existed is %q, want deleted", got)
	}
}
