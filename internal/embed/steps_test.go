package embed_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
)

// Reusable steps of the embed tests.

// scripted is an embedder whose answers a test decides: fail returns the error
// of a request (nil for none), width is the size of the vectors it returns
// (its declared size when 0).
type scripted struct {
	dims  int
	width int
	fail  func(texts []string) error
	calls atomic.Int64
	texts atomic.Int64
}

func (s *scripted) Dims() int                        { return s.dims }
func (s *scripted) Fingerprint() string              { return fmt.Sprintf("scripted|m|%d||v1", s.dims) }
func (s *scripted) Health(ctx context.Context) error { return nil }

func (s *scripted) Embed(ctx context.Context, texts []string, prefix string) ([][]float32, error) {
	s.calls.Add(1)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.fail != nil {
		if err := s.fail(texts); err != nil {
			return nil, err
		}
	}
	s.texts.Add(int64(len(texts)))
	w := s.width
	if w == 0 {
		w = s.dims
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = make([]float32, w)
		out[i][0] = float32(len(texts[i]))
	}
	return out, nil
}

// refuseTexts makes a request fail as an input-specific failure when any of
// its texts satisfies bad.
func refuseTexts(bad func(string) bool) func([]string) error {
	return func(texts []string) error {
		for _, t := range texts {
			if bad(t) {
				return &provider.ItemError{Reason: "http 400"}
			}
		}
		return nil
	}
}

// chunkText is the text newStore gives chunk i.
func chunkText(i int) string { return fmt.Sprintf("function f%d widget%d", i, i) }

func isChunkText(s string) bool { return strings.HasPrefix(s, "function f") }

// givenUsedSummaries stores n finished summaries, each referred to by one of
// the chunks 1..n of st.
func givenUsedSummaries(t *testing.T, st *store.Store, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		key := fmt.Sprint("k", i)
		if _, err := st.DB().Exec(`UPDATE chunks SET summary_key=? WHERE id=?`, key, i); err != nil {
			t.Fatal(err)
		}
		if err := store.SummaryOK(context.Background(), st.DB(), key, store.SummaryFunction, "fp", fmt.Sprint("summary number ", i)); err != nil {
			t.Fatal(err)
		}
	}
}

// fixedDay is the clock of a drain under test.
func fixedDay() time.Time { return time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC) }

// thenChunkStates checks how many chunks are embedded, parked as failed and still pending.
func thenChunkStates(t *testing.T, st *store.Store, embedded, parked, pending int) {
	t.Helper()
	if got := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`); got != embedded {
		t.Errorf("embedded chunks = %d, want %d", got, embedded)
	}
	if got := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at = 'failed'`); got != parked {
		t.Errorf("parked chunks = %d, want %d", got, parked)
	}
	if got := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`); got != pending {
		t.Errorf("pending chunks = %d, want %d", got, pending)
	}
	if got := count(t, st, `SELECT count(*) FROM chunk_vec`); got != embedded {
		t.Errorf("chunk vectors = %d, want %d", got, embedded)
	}
}

// drainBudget bounds every drain of the tests. A drain of a handful of rows
// takes milliseconds; one that keeps finding work (parked rows handed out
// again, say) would otherwise run until the test binary's own timeout.
const drainBudget = 10 * time.Second

// boundedCtx is a context that ends after drainBudget, so a drain that does
// not finish fails its test with a deadline error instead of hanging.
func boundedCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), drainBudget)
	t.Cleanup(cancel)
	return ctx
}
