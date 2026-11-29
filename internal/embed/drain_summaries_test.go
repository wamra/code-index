package embed_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/store"
)

// summaryStore is newStore(n) where chunks 1 and 2 share the summary k1 and
// chunk 3 has k2; k3 is a summary no chunk refers to.
func summaryStore(t *testing.T) *store.Store {
	t.Helper()
	st := newStore(t, 3)
	ctx := context.Background()
	db := st.DB()
	db.Exec(`UPDATE chunks SET summary_key='k1' WHERE id IN (1,2)`)
	db.Exec(`UPDATE chunks SET summary_key='k2' WHERE id=3`)
	for k, text := range map[string]string{"k1": "shared summary about widgets", "k2": "summary of the third", "k3": "nobody uses this"} {
		if err := store.SummaryOK(ctx, db, k, store.SummaryFunction, "fp", text); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func TestDrainEmbedsEachSummaryOnce(t *testing.T) {
	srv := embedtest.New(32, "m")
	defer srv.Close()
	st := summaryStore(t)
	ctx := context.Background()
	e := embedder(t, srv.URL, "m", 32)

	// off by default (Opts.Summaries): chunks only
	if r, err := embed.DrainAll(ctx, st, e, embed.Opts{}); err != nil || r.Chunks != 3 || r.Summaries != 0 {
		t.Fatalf("chunks only: %+v %v", r, err)
	}
	if got := count(t, st, `SELECT count(*) FROM summary_embeds`); got != 0 {
		t.Fatalf("summary_embeds = %d without Opts.Summaries", got)
	}

	before := srv.Texts.Load()
	r, err := embed.DrainAll(ctx, st, e, embed.Opts{Summaries: true})
	// two summaries are in use (k1 shared by two chunks, k2); k3 has no chunk
	if err != nil || r.Summaries != 2 || r.Chunks != 0 || srv.Texts.Load()-before != 2 {
		t.Fatalf("summaries: %+v err=%v texts=%d", r, err, srv.Texts.Load()-before)
	}
	if got := count(t, st, `SELECT count(*) FROM summary_vec`); got != 2 {
		t.Errorf("summary_vec rows = %d", got)
	}
	fp := e.Fingerprint()
	if got := count(t, st, `SELECT count(*) FROM summary_embeds WHERE embed_fingerprint='`+fp+`' AND embedded_at <> 'failed'`); got != 2 {
		t.Errorf("summary_embeds = %d", got)
	}
	if emb, pend, fail, err := store.SummaryEmbedCounts(ctx, st.DB(), fp); err != nil || emb != 2 || pend != 0 || fail != 0 {
		t.Errorf("counts = %d %d %d %v", emb, pend, fail, err)
	}

	// a second run embeds nothing, and re-indexing a file (new chunk ids, same keys) keeps the vectors
	before = srv.Texts.Load()
	if r, err := embed.DrainAll(ctx, st, e, embed.Opts{Summaries: true}); err != nil || r.Summaries != 0 || srv.Texts.Load() != before {
		t.Errorf("second drain: %+v %v texts=%d", r, err, srv.Texts.Load()-before)
	}
	st.DB().Exec(`DELETE FROM chunk_vec`)
	st.DB().Exec(`DELETE FROM chunks`)
	st.DB().Exec(`INSERT INTO chunks(id, target_kind, target_id, file_id, text, text_sha256, summary_key) VALUES (10,'symbol',1,1,'function f1 widget1','h','k1')`)
	before = srv.Texts.Load()
	if r, err := embed.DrainAll(ctx, st, e, embed.Opts{Summaries: true}); err != nil || r.Chunks != 1 || r.Summaries != 0 || srv.Texts.Load()-before != 1 {
		t.Errorf("after the chunk rewrite: %+v %v texts=%d (the summary must not be embedded again)", r, err, srv.Texts.Load()-before)
	}
}

func TestSummaryTextChangeAndFingerprintReembed(t *testing.T) {
	srv := embedtest.New(32, "m1", "m2")
	defer srv.Close()
	st := summaryStore(t)
	ctx := context.Background()
	e1 := embedder(t, srv.URL, "m1", 32)
	if _, err := embed.DrainAll(ctx, st, e1, embed.Opts{Summaries: true}); err != nil {
		t.Fatal(err)
	}
	// the same text again (a re-summarize that agrees): the vector stays
	store.SummaryOK(ctx, st.DB(), "k1", store.SummaryFunction, "fp", "shared summary about widgets")
	if got := count(t, st, `SELECT count(*) FROM summary_embeds`); got != 2 {
		t.Errorf("an unchanged summary lost its vector (%d rows)", got)
	}
	// new text: its vector is dropped and made again
	store.SummaryOK(ctx, st.DB(), "k1", store.SummaryFunction, "fp", "something else entirely")
	if got := count(t, st, `SELECT count(*) FROM summary_embeds`); got != 1 {
		t.Errorf("a changed summary kept its vector (%d rows)", got)
	}
	if r, err := embed.DrainAll(ctx, st, e1, embed.Opts{Summaries: true}); err != nil || r.Summaries != 1 {
		t.Errorf("after the text change: %+v %v", r, err)
	}
	// another embedder: everything again, nothing of the old model stays
	e2 := embedder(t, srv.URL, "m2", 32)
	r, err := embed.DrainAll(ctx, st, e2, embed.Opts{Summaries: true})
	if err != nil || r.Chunks != 3 || r.Summaries != 2 {
		t.Fatalf("new fingerprint: %+v %v", r, err)
	}
	if got := count(t, st, `SELECT count(*) FROM summary_embeds WHERE embed_fingerprint <> '`+e2.Fingerprint()+`'`); got != 0 {
		t.Errorf("%d summary vectors of the old embedder", got)
	}
	// another vector size recreates summary_vec
	srv48 := embedtest.New(48, "m2")
	defer srv48.Close()
	r, err = embed.DrainAll(ctx, st, embedder(t, srv48.URL, "m2", 48), embed.Opts{Summaries: true})
	if err != nil || r.Summaries != 2 {
		t.Fatalf("dims change: %+v %v", r, err)
	}
	if got := count(t, st, `SELECT count(*) FROM summary_vec`); got != 2 {
		t.Errorf("summary_vec rows = %d", got)
	}
}

func TestSummariesCountAgainstTheDailyCap(t *testing.T) {
	srv := embedtest.New(16, "m")
	defer srv.Close()
	st := summaryStore(t)
	ctx := context.Background()
	now := func() time.Time { return time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC) }
	e := embedder(t, srv.URL, "m", 16)
	// 3 chunks use 3 of the 4 slots; one summary gets the last one
	r, err := embed.DrainAll(ctx, st, e, embed.Opts{MaxPerDay: 4, Now: now, Summaries: true})
	var capErr *embed.ErrDailyCap
	if !errors.As(err, &capErr) || r.Chunks != 3 || r.Summaries != 1 {
		t.Fatalf("%+v err=%v, want 3 chunks, 1 summary and ErrDailyCap", r, err)
	}
	if n, _ := embed.PendingSummaries(ctx, st, e.Fingerprint()); n != 1 {
		t.Errorf("pending summaries = %d", n)
	}
	next := func() time.Time { return now().Add(24 * time.Hour) }
	if r, err := embed.DrainAll(ctx, st, e, embed.Opts{MaxPerDay: 4, Now: next, Summaries: true}); err != nil || r.Summaries != 1 {
		t.Errorf("next day: %+v %v", r, err)
	}
}

func TestSummariesRespectTheLock(t *testing.T) {
	srv := embedtest.New(16, "m")
	defer srv.Close()
	st := summaryStore(t)
	l, err := filelock.Try(filepath.Join(filepath.Dir(st.Path()), "embed.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if _, err := embed.DrainAll(context.Background(), st, embedder(t, srv.URL, "m", 16), embed.Opts{Summaries: true}); !errors.Is(err, embed.ErrLocked) {
		t.Errorf("err = %v, want ErrLocked", err)
	}
}
