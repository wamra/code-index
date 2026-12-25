package embed_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
)

// Scenarios of features/outcomes.feature that belong to the embedding step.

// ---- steps ----

// givenSlowEmbedder is a fake server whose answers take longer than any limit
// of these scenarios; the server is closed with the test.
func givenSlowEmbedder(t *testing.T) *embedtest.Server {
	t.Helper()
	srv := embedtest.New(16, "m")
	srv.Delay.Store(int64(3 * time.Second))
	t.Cleanup(srv.Close)
	return srv
}

func givenDownEmbedder(t *testing.T) *embedtest.Server {
	t.Helper()
	srv := embedtest.New(16, "m")
	srv.Down.Store(true)
	t.Cleanup(srv.Close)
	return srv
}

// refusingEmbedder embeds every text except the ones that contain "poison",
// which it refuses the way a model that cannot take one chunk does.
type refusingEmbedder struct{}

func (refusingEmbedder) Dims() int                    { return 8 }
func (refusingEmbedder) Fingerprint() string          { return "fake|refusing|8|v1" }
func (refusingEmbedder) Health(context.Context) error { return nil }
func (refusingEmbedder) Embed(_ context.Context, texts []string, _ string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		if strings.Contains(t, "poison") {
			return nil, fmt.Errorf("refused: %q", t)
		}
		out[i] = embedtest.Vector(t, 8)
	}
	return out, nil
}

func givenAChunkTheEmbedderRefuses(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.DB().Exec(`UPDATE chunks SET text='poison widget' WHERE id=3`); err != nil {
		t.Fatal(err)
	}
}

func whenTheEmbeddingStepRunsUnder(t *testing.T, st *store.Store, e provider.Embedder, limit time.Duration, dir string) (context.Context, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	t.Cleanup(cancel)
	mctx := metrics.With(ctx, metrics.New(dir, ""))
	_, err := embed.Drain(mctx, st, e, embed.Opts{})
	return ctx, err
}

func thenEveryChunkIsWaiting(t *testing.T, st *store.Store, n int) {
	t.Helper()
	if got := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`); got != n {
		t.Errorf("%d chunks are waiting for a vector, want %d", got, n)
	}
}

func thenNoChunkIsFailed(t *testing.T, st *store.Store) {
	t.Helper()
	if got := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at='failed'`); got != 0 {
		t.Errorf("%d chunk(s) are marked failed, want none", got)
	}
}

// thenMetricFailed checks the "failed" counter the metrics log holds for stage.
func thenMetricFailed(t *testing.T, dir, stage string, want int64) {
	t.Helper()
	sum, err := metrics.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range sum.Models {
		if m.Stage == stage {
			if m.Failed != want {
				t.Errorf("the %q stage counts %d failed in the metrics, want %d (calls %d, items %d)", stage, m.Failed, want, m.Calls, m.Items)
			}
			return
		}
	}
	if want != 0 {
		t.Errorf("the metrics have no %q stage", stage)
	}
}

// ---- scenarios ----

func TestBDDEmbedOutcomes(t *testing.T) {
	t.Run("S-outcome-05 An embedding run cut by its time limit leaves its chunks pending, none failed", func(t *testing.T) {
		srv := givenSlowEmbedder(t)
		st := newStore(t, 6)
		ctx, err := whenTheEmbeddingStepRunsUnder(t, st, embedder(t, srv.URL, "m", 16), 300*time.Millisecond, t.TempDir())
		if err == nil || ctx.Err() == nil {
			t.Errorf("the step did not stop with the limit as its reason: err %v, ctx %v", err, ctx.Err())
		}
		thenEveryChunkIsWaiting(t, st, 6)
		thenNoChunkIsFailed(t, st)
	})

	t.Run("S-outcome-06 An embedder that is down leaves its chunks pending, none failed", func(t *testing.T) {
		srv := givenDownEmbedder(t)
		st := newStore(t, 6)
		_, err := whenTheEmbeddingStepRunsUnder(t, st, embedder(t, srv.URL, "m", 16), 10*time.Second, t.TempDir())
		if !errors.Is(err, provider.ErrDown) {
			t.Errorf("the step stopped with %v, want the embedder named as down", err)
		}
		thenEveryChunkIsWaiting(t, st, 6)
		thenNoChunkIsFailed(t, st)
	})

	t.Run("S-outcome-07 A chunk the embedder refuses is the only one marked failed", func(t *testing.T) {
		st := newStore(t, 6)
		givenAChunkTheEmbedderRefuses(t, st)
		if _, err := whenTheEmbeddingStepRunsUnder(t, st, refusingEmbedder{}, 10*time.Second, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		if got := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at='failed' AND id=3`); got != 1 {
			t.Errorf("the refused chunk is not marked failed")
		}
		if got := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at='failed'`); got != 1 {
			t.Errorf("%d chunks are marked failed, want 1", got)
		}
		if got := count(t, st, `SELECT count(*) FROM chunk_vec`); got != 5 {
			t.Errorf("%d chunks have a vector, want the other 5", got)
		}
	})

	t.Run("S-outcome-08 The embed metrics count a batch cut by the time limit as cut, not as failed", func(t *testing.T) {
		t.Skip("gap: drainItems sets call.Failed = len(rows) for any error, including the context ending (internal/embed/drain.go: `if err != nil { call.Failed = len(rows) }` after embedBisect)")
		srv := givenSlowEmbedder(t)
		st := newStore(t, 6)
		dir := t.TempDir()
		whenTheEmbeddingStepRunsUnder(t, st, embedder(t, srv.URL, "m", 16), 300*time.Millisecond, dir)
		thenMetricFailed(t, dir, metrics.StageEmbed, 0)
	})

	t.Run("S-outcome-09 The embed metrics count a batch sent to a server that is down as down, not as failed", func(t *testing.T) {
		t.Skip("gap: a systemic error (server down) takes the same `call.Failed = len(rows)` path in internal/embed/drain.go")
		srv := givenDownEmbedder(t)
		st := newStore(t, 6)
		dir := t.TempDir()
		whenTheEmbeddingStepRunsUnder(t, st, embedder(t, srv.URL, "m", 16), 10*time.Second, dir)
		thenMetricFailed(t, dir, metrics.StageEmbed, 0)
	})

	t.Run("S-outcome-10 The embed metrics count the chunks the embedder refused", func(t *testing.T) {
		st := newStore(t, 6)
		givenAChunkTheEmbedderRefuses(t, st)
		dir := t.TempDir()
		if _, err := whenTheEmbeddingStepRunsUnder(t, st, refusingEmbedder{}, 10*time.Second, dir); err != nil {
			t.Fatal(err)
		}
		thenMetricFailed(t, dir, metrics.StageEmbed, 1)
	})
}
