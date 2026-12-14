package embed_test

import (
	"context"
	"errors"
	"testing"

	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/matrixtest"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
)

const matrixBatch = 4

// drainOutcome is what a drain must report and leave in the index.
type drainOutcome struct {
	err       error // the error class, nil for success
	embedded  int   // chunks embedded (returned and stored)
	parked    int   // chunks marked failed
	summaries int   // summaries embedded
	usage     int   // items counted against the day
}

// expectedDrain is the oracle of the drain matrix, from the error classes of
// the provider package and the doc comments of DrainAll: an unreachable or
// refusing provider and a wrong vector size stop the drain and park nothing; a
// failure that belongs to the input is narrowed down to the item, which is
// parked, while the rest is embedded; a whole batch of more than one item
// failing is a broken embedder, not bad input; summaries are embedded after
// the chunks, only when the chunks went through; every item sent counts
// against the day, also in a request that failed.
func expectedDrain(behaviour string, pending int, summaries bool) drainOutcome {
	firstBatch := min(pending, matrixBatch)
	nSummaries := 0
	if summaries {
		nSummaries = 2
	}
	switch behaviour {
	case "ok":
		return drainOutcome{embedded: pending, summaries: nSummaries, usage: pending + nSummaries}
	case "down":
		return drainOutcome{err: provider.ErrDown, usage: firstBatch}
	case "unauthorized":
		return drainOutcome{err: provider.ErrAuth, usage: firstBatch}
	case "wrong-size":
		return drainOutcome{err: provider.ErrBroken, usage: firstBatch}
	case "one-bad-item":
		return drainOutcome{embedded: pending - 1, parked: 1, summaries: nSummaries, usage: pending + nSummaries}
	}
	// every-chunk-refused
	if pending == 1 {
		// one item alone is bad input: it is parked and the drain goes on
		return drainOutcome{parked: 1, summaries: nSummaries, usage: 1 + nSummaries}
	}
	return drainOutcome{err: provider.ErrBroken, usage: firstBatch}
}

func TestDrainMatrix(t *testing.T) {
	// Full: 36 combinations; the batch boundary changes the outcome of the
	// failure modes (one refused item alone is parked, a refused batch stops the drain).
	m := matrixtest.Matrix{
		Name: "drain by embedder behaviour",
		Dims: []matrixtest.Dim{
			{Name: "embedder", Levels: []string{"ok", "down", "unauthorized", "wrong-size", "one-bad-item", "every-chunk-refused"}},
			{Name: "pending", Levels: []string{"one", "one-batch", "one-batch-and-one"}},
			{Name: "summaries", Levels: []string{"off", "on"}},
		},
		Strategy: matrixtest.Full,
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		ctx := context.Background()
		pending := map[string]int{"one": 1, "one-batch": matrixBatch, "one-batch-and-one": matrixBatch + 1}[c.Get("pending")]
		withSummaries := c.Is("summaries", "on")
		want := expectedDrain(c.Get("embedder"), pending, withSummaries)

		// the files row has two more chunks than are pending when summaries are
		// on, so the summaries are in use whatever happens to the pending chunks
		st := newStore(t, pending)
		if withSummaries {
			if _, err := st.DB().Exec(`INSERT INTO chunks(id, target_kind, target_id, file_id, text, text_sha256, embedded_at, summary_key) VALUES
				(101,'file',1,1,'t','h','failed','s1'), (102,'file',1,1,'t','h','failed','s2')`); err != nil {
				t.Fatal(err)
			}
			for _, k := range []string{"s1", "s2"} {
				if err := store.SummaryOK(ctx, st.DB(), k, store.SummaryChunk, "fp", "summary "+k); err != nil {
					t.Fatal(err)
				}
			}
		}
		e := &scripted{dims: 4}
		switch c.Get("embedder") {
		case "down":
			e.fail = func([]string) error { return provider.ErrDown }
		case "unauthorized":
			e.fail = func([]string) error { return &provider.AuthError{Code: 401} }
		case "wrong-size":
			e.width = 5
		case "one-bad-item":
			e.fail = refuseTexts(func(s string) bool { return s == chunkText(1) })
		case "every-chunk-refused":
			e.fail = refuseTexts(isChunkText)
		}

		res, err := embed.DrainAll(ctx, st, e, embed.Opts{Batch: matrixBatch, Summaries: withSummaries, Now: fixedDay})
		if want.err == nil && err != nil {
			t.Fatalf("drain failed: %v", err)
		}
		if want.err != nil && !errors.Is(err, want.err) {
			t.Fatalf("err = %v, want the class %v", err, want.err)
		}
		if res.Chunks != want.embedded || res.Summaries != want.summaries {
			t.Errorf("result = %+v, want %d chunks and %d summaries", res, want.embedded, want.summaries)
		}
		parkedBefore := 0
		if withSummaries {
			parkedBefore = 2
		}
		thenChunkStates(t, st, want.embedded, want.parked+parkedBefore, pending-want.embedded-want.parked)
		if got := count(t, st, `SELECT count(*) FROM summary_vec`); got != want.summaries {
			t.Errorf("summary vectors = %d, want %d", got, want.summaries)
		}
		if used, uerr := store.UsageToday(ctx, st.DB(), store.UsageEmbed, fixedDay()); uerr != nil || used != want.usage {
			t.Errorf("usage of the day = %d, %v; want %d", used, uerr, want.usage)
		}
		if c.Is("embedder", "ok") {
			// one request per batch of chunks, one for the summaries
			wantCalls := int64((pending + matrixBatch - 1) / matrixBatch)
			if withSummaries {
				wantCalls++
			}
			if got := e.calls.Load(); got != wantCalls {
				t.Errorf("requests = %d, want %d", got, wantCalls)
			}
		}
	})
}

// A request that outlives the caller's deadline ends the drain with the
// context's error; nothing is parked.
func TestDrainStopsAtTheDeadline(t *testing.T) {
	st := newStore(t, 3)
	e := &scripted{dims: 4}
	ctx, cancel := context.WithCancel(context.Background())
	e.fail = func([]string) error { cancel(); return context.Canceled }
	n, err := embed.Drain(ctx, st, e, embed.Opts{})
	if !errors.Is(err, context.Canceled) || n != 0 {
		t.Fatalf("n=%d err=%v, want 0 and the context's error", n, err)
	}
	thenChunkStates(t, st, 0, 0, 3)
}

// An embedder that cannot say its vector size, even after a probe, is broken.
func TestDrainWithoutADetectableSize(t *testing.T) {
	st := newStore(t, 1)
	e := &scripted{dims: 0, width: 4}
	if _, err := embed.Drain(context.Background(), st, e, embed.Opts{}); !errors.Is(err, provider.ErrBroken) {
		t.Fatalf("err = %v, want ErrBroken", err)
	}
	if d, _ := st.VecDims(context.Background()); d != 0 {
		t.Errorf("vector tables were created at size %d", d)
	}
	down := &scripted{dims: 0, fail: func([]string) error { return provider.ErrDown }}
	if _, err := embed.Drain(context.Background(), st, down, embed.Opts{}); !errors.Is(err, provider.ErrDown) {
		t.Fatalf("probe against an unreachable provider: %v", err)
	}
	if n, err := embed.Pending(context.Background(), st); n != 1 || err != nil {
		t.Errorf("pending = %d, %v", n, err)
	}
}

// A summary the embedder refuses is parked for that embedder and not asked again.
func TestRefusedSummaryIsParked(t *testing.T) {
	ctx := context.Background()
	st := newStore(t, 2)
	givenUsedSummaries(t, st, 2)
	e := &scripted{dims: 4, fail: refuseTexts(func(s string) bool { return s == "summary number 1" })}
	res, err := embed.DrainAll(ctx, st, e, embed.Opts{Summaries: true})
	if err != nil || res.Chunks != 2 || res.Summaries != 1 {
		t.Fatalf("result %+v, %v; want 2 chunks and 1 summary", res, err)
	}
	fp := e.Fingerprint()
	if emb, pend, failed, err := store.SummaryEmbedCounts(ctx, st.DB(), fp); err != nil || emb != 1 || pend != 0 || failed != 1 {
		t.Errorf("summary counts = %d embedded, %d pending, %d failed, %v", emb, pend, failed, err)
	}
	if n, err := embed.PendingSummaries(ctx, st, fp); n != 0 || err != nil {
		t.Errorf("pending summaries = %d, %v", n, err)
	}
	if got := count(t, st, `SELECT count(*) FROM summary_vec`); got != 1 {
		t.Errorf("summary vectors = %d", got)
	}
	calls := e.calls.Load()
	if res, err := embed.DrainAll(ctx, st, e, embed.Opts{Summaries: true}); err != nil || res.Summaries != 0 || e.calls.Load() != calls {
		t.Errorf("second drain: %+v, %v, %d more requests", res, err, e.calls.Load()-calls)
	}
}

func TestDailyCapMessageAndQuery(t *testing.T) {
	err := &embed.ErrDailyCap{Used: 7, Cap: 5}
	if got := err.Error(); got != "daily cap reached: 7 of 5 items embedded today (UTC); remaining items stay pending" {
		t.Errorf("message = %q", got)
	}

	// the cap is already used up: nothing is sent; with nothing pending it is no error
	st := newStore(t, 2)
	ctx := context.Background()
	if err := store.AddUsage(ctx, st.DB(), store.UsageEmbed, 5, fixedDay()); err != nil {
		t.Fatal(err)
	}
	e := &scripted{dims: 4}
	n, derr := embed.Drain(ctx, st, e, embed.Opts{MaxPerDay: 5, Now: fixedDay})
	var capErr *embed.ErrDailyCap
	if !errors.As(derr, &capErr) || capErr.Used != 5 || capErr.Cap != 5 || n != 0 || e.calls.Load() != 0 {
		t.Errorf("used-up cap: n=%d err=%v requests=%d", n, derr, e.calls.Load())
	}
	if _, err := st.DB().Exec(`UPDATE chunks SET embedded_at='failed'`); err != nil {
		t.Fatal(err)
	}
	if n, err := embed.Drain(ctx, st, e, embed.Opts{MaxPerDay: 5, Now: fixedDay}); err != nil || n != 0 {
		t.Errorf("used-up cap with nothing pending: n=%d err=%v", n, err)
	}

	// Query embeds one text; an embedder that answers with another count is malformed
	v, qerr := embed.Query(ctx, e, "four")
	if qerr != nil || len(v) != 4 || v[0] != 4 {
		t.Errorf("Query = %v, %v", v, qerr)
	}
	if got := embed.VecBytes([]float32{1, -2}); len(got) != 8 || got[3] != 0x3f || got[7] != 0xc0 {
		t.Errorf("VecBytes = %x, want little-endian float32", got)
	}
}

// hosted is an embedder whose model runs off this machine.
type hosted struct{ *scripted }

func (hosted) Verify(ctx context.Context) error {
	return &provider.RemoteModelError{}
}

// A model that runs off this machine is refused before anything is sent,
// reset or counted.
func TestDrainRefusesAHostedModel(t *testing.T) {
	ctx := context.Background()
	st := newStore(t, 2)
	e := hosted{&scripted{dims: 4}}
	if _, err := embed.Drain(ctx, st, e, embed.Opts{Now: fixedDay}); !errors.Is(err, provider.ErrRemoteModel) {
		t.Fatalf("err = %v, want ErrRemoteModel", err)
	}
	if e.calls.Load() != 0 {
		t.Errorf("%d requests were sent", e.calls.Load())
	}
	if d, _ := st.VecDims(ctx); d != 0 {
		t.Errorf("vector tables were created at size %d", d)
	}
	if used, _ := store.UsageToday(ctx, st.DB(), store.UsageEmbed, fixedDay()); used != 0 {
		t.Errorf("usage = %d", used)
	}
}

// A drain on an index that cannot be written reports the failure and sends nothing.
func TestDrainOnAClosedIndex(t *testing.T) {
	st := newStore(t, 2)
	e := &scripted{dims: 4}
	if err := st.DB().Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := embed.Drain(context.Background(), st, e, embed.Opts{}); err == nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if e.calls.Load() != 0 {
		t.Errorf("%d requests were sent", e.calls.Load())
	}
	if _, err := embed.Pending(context.Background(), st); err == nil {
		t.Error("Pending succeeded on a closed index")
	}
}
