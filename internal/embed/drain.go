package embed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
)

const (
	maxBatch   = 128
	failedMark = "failed"
)

// maxBatchBytes caps the text bytes per batch.
var maxBatchBytes = 1 << 20

type pending struct {
	id         int64
	text       string
	kind, lang string
}

// Pending counts chunks awaiting an embedding.
func Pending(ctx context.Context, st *store.Store) (int, error) {
	var n int
	err := st.DB().QueryRowContext(ctx, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`).Scan(&n)
	return n, err
}

// PendingSummaries counts the summaries that are done, are still described by
// a chunk and have no vector for embedder fingerprint fp.
func PendingSummaries(ctx context.Context, st *store.Store, fp string) (int, error) {
	_, n, _, err := store.SummaryEmbedCounts(ctx, st.DB(), fp)
	return n, err
}

// ErrDailyCap is returned by Drain when embed.max_items_per_day is reached;
// the remaining items stay pending.
type ErrDailyCap struct{ Used, Cap int }

func (e *ErrDailyCap) Error() string {
	return fmt.Sprintf("daily cap reached: %d of %d items embedded today (UTC); remaining items stay pending", e.Used, e.Cap)
}

// Opts tunes Drain.
type Opts struct {
	Batch     int
	MaxPerDay int // 0 = unlimited; chunks and summaries count against the same day
	Now       func() time.Time
	// Summaries also embeds the summaries that are done and have no vector for
	// the current embedder (config embed.summaries), after the chunks.
	Summaries bool
	// Warmup, when it has a Mode, makes the drain check its model first (see Warmup).
	Warmup Warmup
}

// Warmup says how a drain prepares its model: provider.Gate with Mode and
// Timeout, wording its errors with Model and Where (the server address). The
// zero value (no Mode) makes no request before the drain.
type Warmup struct {
	Mode         string
	Timeout      time.Duration
	Model, Where string
}

// NeedsModel reports whether a drain of c would send anything: chunks wait for a
// vector, or with summaries on a finished summary has none for c, or the stored
// vectors were made by another embedder and go back to pending. An empty queue
// needs no model, so a caller loads nothing for it.
func NeedsModel(ctx context.Context, st *store.Store, c provider.Embedder, summaries bool) (bool, error) {
	n, err := Pending(ctx, st)
	if err != nil || n > 0 {
		return n > 0, err
	}
	fp := c.Fingerprint()
	if stored, err := st.Meta(ctx, "embed_fingerprint"); err != nil {
		return false, err
	} else if stored != "" && stored != fp {
		return true, nil
	}
	if !summaries {
		return false, nil
	}
	sp, err := PendingSummaries(ctx, st, fp)
	return sp > 0, err
}

// Result is what DrainAll embedded.
type Result struct{ Chunks, Summaries int }

// Drain embeds all pending chunks (and, with Opts.Summaries, the pending
// summaries) and returns how many chunks were embedded. See DrainAll.
func Drain(ctx context.Context, st *store.Store, c provider.Embedder, o Opts) (int, error) {
	r, err := DrainAll(ctx, st, c, o)
	return r.Chunks, err
}

// DrainAll embeds all pending chunks, then with Opts.Summaries the summaries
// that are done and still described by a chunk but have no vector for this
// embedder, and returns how many of each it embedded. A summary is embedded once
// however many symbols and chunks share it (it is keyed by its content key, so
// it also survives a re-index).
//
// chunk_vec and summary_vec are created at the embedder's vector size. A
// different size, or a different embedder fingerprint than the one recorded in
// meta, sends every chunk back to pending and empties the summary vectors
// first, so vectors of two models are never mixed. The daily cap
// (Opts.MaxPerDay) counts chunks and summaries together.
func DrainAll(ctx context.Context, st *store.Store, c provider.Embedder, o Opts) (Result, error) {
	var res Result
	now := o.Now
	if now == nil {
		now = time.Now
	}
	batch := o.Batch
	if batch <= 0 || batch > maxBatch {
		batch = maxBatch
	}
	l, err := filelock.Try(filepath.Join(filepath.Dir(st.Path()), "embed.lock"))
	if errors.Is(err, filelock.ErrLocked) {
		return res, ErrLocked
	}
	if err != nil {
		return res, err
	}
	defer l.Release()

	// before anything is reset or counted; a server that cannot be asked fails
	// at the first request instead
	if err := provider.Verify(ctx, c); errors.Is(err, provider.ErrRemoteModel) {
		return res, err
	}
	if w := o.Warmup; w.Mode != "" {
		if need, err := NeedsModel(ctx, st, c, o.Summaries); err != nil {
			return res, err
		} else if need {
			if err := provider.Gate(ctx, c, w.Mode, w.Timeout, w.Model, w.Where); err != nil {
				return res, err
			}
		}
	}
	if c.Dims() == 0 { // unknown size: detect it with one probe request
		if _, err := c.Embed(ctx, []string{"dimension probe"}, ""); err != nil {
			return res, err
		}
		if c.Dims() == 0 {
			return res, fmt.Errorf("%w: could not detect the embedding size", provider.ErrBroken)
		}
	}
	if err := st.EnsureVec(ctx, c.Dims()); err != nil {
		return res, err
	}
	stored, err := st.Meta(ctx, "embed_fingerprint")
	if err != nil {
		return res, err
	}
	fp := c.Fingerprint()
	if stored != fp {
		if stored != "" {
			if err := st.ResetVectors(ctx); err != nil {
				return res, err
			}
		}
		if err := st.SetMeta(ctx, "embed_fingerprint", fp); err != nil {
			return res, err
		}
	}

	res.Chunks, err = drainItems(ctx, st, c, o, now, batch, items{
		stage:   metrics.StageEmbed,
		pending: func(ctx context.Context) (int, error) { return Pending(ctx, st) },
		load:    func(ctx context.Context, limit int) ([]pending, error) { return loadPending(ctx, st.DB(), limit) },
		commit: func(ctx context.Context, good []pending, vecs [][]float32, bad []pending) error {
			return commitBatch(ctx, st.DB(), fp, good, vecs, bad)
		},
	})
	if err != nil || !o.Summaries {
		return res, err
	}
	res.Summaries, err = drainItems(ctx, st, c, o, now, batch, items{
		stage:   metrics.StageEmbedSummaries,
		pending: func(ctx context.Context) (int, error) { return PendingSummaries(ctx, st, fp) },
		load: func(ctx context.Context, limit int) ([]pending, error) {
			return loadPendingSummaries(ctx, st.DB(), fp, limit)
		},
		commit: func(ctx context.Context, good []pending, vecs [][]float32, bad []pending) error {
			return commitSummaries(ctx, st.DB(), fp, good, vecs, bad)
		},
	})
	return res, err
}

// items is one kind of thing Drain embeds: how many are pending, the next
// batch, and how a finished batch is stored.
type items struct {
	stage   string // metrics stage of the model calls
	pending func(ctx context.Context) (int, error)
	load    func(ctx context.Context, limit int) ([]pending, error)
	commit  func(ctx context.Context, good []pending, vecs [][]float32, bad []pending) error
}

// drainItems embeds the pending items of one kind until none is left, the day's
// cap is reached or ctx ends, and returns how many were embedded.
func drainItems(ctx context.Context, st *store.Store, c provider.Embedder, o Opts, now func() time.Time, batch int, it items) (int, error) {
	// How the embedding model performs goes to the metrics log, when ctx carries one.
	rec := metrics.From(ctx)
	defer rec.Flush()
	total := 0
	for ctx.Err() == nil {
		limit := batch
		if o.MaxPerDay > 0 {
			used, err := store.UsageToday(ctx, st.DB(), store.UsageEmbed, now())
			if err != nil {
				return total, err
			}
			if used >= o.MaxPerDay {
				if n, err := it.pending(ctx); err != nil {
					return total, err
				} else if n > 0 {
					return total, &ErrDailyCap{Used: used, Cap: o.MaxPerDay}
				}
				break
			}
			limit = min(limit, o.MaxPerDay-used)
		}
		rows, err := it.load(ctx, limit)
		if err != nil {
			return total, err
		}
		if len(rows) == 0 {
			break
		}
		// counted before the request so a failed batch still counts
		if err := store.AddUsage(context.WithoutCancel(ctx), st.DB(), store.UsageEmbed, len(rows), now()); err != nil {
			return total, err
		}
		var usage provider.Usage
		start, chars := time.Now(), 0
		for _, r := range rows {
			chars += len(r.text)
		}
		good, vecs, bad, err := embedBisect(provider.WithUsage(ctx, &usage), c, rows)
		call := metrics.Call{Stage: it.stage, Model: c.Fingerprint(), Items: len(rows), Failed: len(bad), CharsIn: chars,
			TokIn: usage.In.Load(), Start: start, Dur: time.Since(start)}
		if err != nil {
			call.Failed = len(rows)
		}
		rec.Model(call)
		if err != nil {
			return total, err
		}
		if err := it.commit(ctx, good, vecs, bad); err != nil {
			return total, err
		}
		total += len(good)
	}
	return total, ctx.Err()
}

func loadPending(ctx context.Context, db *sql.DB, limit int) ([]pending, error) {
	rs, err := db.QueryContext(ctx, `SELECT c.id, c.text, COALESCE(s.kind, c.target_kind), f.lang
FROM chunks c JOIN files f ON f.id = c.file_id
LEFT JOIN symbols s ON c.target_kind = 'symbol' AND s.id = c.target_id
WHERE c.embedded_at IS NULL ORDER BY c.id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []pending
	size := 0
	for rs.Next() {
		var p pending
		if err := rs.Scan(&p.id, &p.text, &p.kind, &p.lang); err != nil {
			return nil, err
		}
		p.text = provider.CapRunes(p.text, provider.MaxChunk)
		if len(out) > 0 && size+len(p.text) > maxBatchBytes {
			break
		}
		size += len(p.text)
		out = append(out, p)
	}
	return out, rs.Err()
}

// loadPendingSummaries reads the next summaries without a vector for fp
// (summaries.id is the id of the item).
func loadPendingSummaries(ctx context.Context, db *sql.DB, fp string, limit int) ([]pending, error) {
	rs, err := db.QueryContext(ctx, `SELECT m.id, m.text FROM summaries m
WHERE m.status = 'ok' AND m.text IS NOT NULL AND `+store.SummaryUsed+`
AND NOT EXISTS (SELECT 1 FROM summary_embeds e WHERE e.summary_id = m.id AND e.embed_fingerprint = ?)
ORDER BY m.id LIMIT ?`, fp, limit)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []pending
	size := 0
	for rs.Next() {
		var p pending
		if err := rs.Scan(&p.id, &p.text); err != nil {
			return nil, err
		}
		p.text = provider.CapRunes(p.text, provider.MaxChunk)
		if len(out) > 0 && size+len(p.text) > maxBatchBytes {
			break
		}
		size += len(p.text)
		out = append(out, p)
	}
	return out, rs.Err()
}

func embedBisect(ctx context.Context, c provider.Embedder, rows []pending) (good []pending, vecs [][]float32, bad []pending, err error) {
	good, vecs, bad, err = bisect(ctx, c, rows)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(good) == 0 && len(bad) > 1 {
		return nil, nil, nil, fmt.Errorf("%w: every row in a batch of %d failed", provider.ErrBroken, len(rows))
	}
	return good, vecs, bad, nil
}

func bisect(ctx context.Context, c provider.Embedder, rows []pending) (good []pending, vecs [][]float32, bad []pending, err error) {
	texts := make([]string, len(rows))
	for i, r := range rows {
		texts[i] = r.text
	}
	v, err := c.Embed(ctx, texts, provider.DocPrefixOf(c))
	if err == nil {
		for _, x := range v {
			if len(x) != c.Dims() {
				return nil, nil, nil, fmt.Errorf("%w: embedding dimension %d, expected %d", provider.ErrBroken, len(x), c.Dims())
			}
		}
		return rows, v, nil, nil
	}
	if provider.IsSystemic(err) {
		return nil, nil, nil, err
	}
	if ctx.Err() != nil {
		return nil, nil, nil, ctx.Err()
	}
	if len(rows) == 1 {
		return nil, nil, rows, nil
	}
	mid := len(rows) / 2
	g1, v1, b1, err := bisect(ctx, c, rows[:mid])
	if err != nil {
		return nil, nil, nil, err
	}
	g2, v2, b2, err := bisect(ctx, c, rows[mid:])
	if err != nil {
		return nil, nil, nil, err
	}
	return append(append([]pending{}, g1...), g2...), append(append([][]float32{}, v1...), v2...), append(append([]pending{}, b1...), b2...), nil
}

func commitBatch(ctx context.Context, db *sql.DB, fp string, good []pending, vecs [][]float32, bad []pending) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339)
	for i, p := range good {
		if _, err := tx.ExecContext(ctx, `DELETE FROM chunk_vec WHERE rowid=?`, p.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?, ?, ?, ?)`,
			p.id, VecBytes(vecs[i]), store.MetaText(p.kind), store.MetaText(p.lang)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chunks SET embedded_at=?, embed_fingerprint=? WHERE id=?`, now, fp, p.id); err != nil {
			return err
		}
	}
	for _, p := range bad {
		if _, err := tx.ExecContext(ctx, `UPDATE chunks SET embedded_at=? WHERE id=?`, failedMark, p.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// commitSummaries stores the vectors of finished summaries and parks the ones
// the embedder refused (a summary_embeds row marked failed, no vector), keyed by
// summaries.id and the embed fingerprint.
func commitSummaries(ctx context.Context, db *sql.DB, fp string, good []pending, vecs [][]float32, bad []pending) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339)
	mark := func(id int64, at string) error {
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO summary_embeds(summary_id, content_key, embed_fingerprint, embedded_at)
SELECT id, content_key, ?, ? FROM summaries WHERE id = ?`, fp, at, id)
		return err
	}
	for i, p := range good {
		if _, err := tx.ExecContext(ctx, `DELETE FROM summary_vec WHERE rowid=?`, p.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO summary_vec(rowid, embedding) VALUES (?, ?)`, p.id, VecBytes(vecs[i])); err != nil {
			return err
		}
		if err := mark(p.id, now); err != nil {
			return err
		}
	}
	for _, p := range bad {
		if _, err := tx.ExecContext(ctx, `DELETE FROM summary_vec WHERE rowid=?`, p.id); err != nil {
			return err
		}
		if err := mark(p.id, failedMark); err != nil {
			return err
		}
	}
	return tx.Commit()
}
