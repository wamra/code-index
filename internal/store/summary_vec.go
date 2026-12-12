package store

import (
	"context"
	"database/sql"
	"fmt"
)

// CreateSummaryVecSQL returns the statement that creates summary_vec with dims:
// a plain table like chunk_vec without metadata columns. Its rowid (id) is
// summaries.id.
func CreateSummaryVecSQL(dims int) string {
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS summary_vec(
  id INTEGER PRIMARY KEY,
  embedding BLOB NOT NULL CHECK(length(embedding) = %d)
)`, dims*4)
}

// execer is the part of *sql.DB and *sql.Tx the helpers below use.
type execer interface {
	Execer
	Querier
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// HasTable reports whether the database has a table (or virtual table) called name.
func HasTable(ctx context.Context, x interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, name string) bool {
	var n int
	if err := x.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// dropSummaryVectors removes every summary vector and its bookkeeping row;
// the table summary_vec is dropped when drop is set (another vector size).
func dropSummaryVectors(ctx context.Context, x execer, drop bool) error {
	if HasTable(ctx, x, "summary_vec") {
		if drop {
			if err := DropVec(ctx, x, SummaryVecTable); err != nil {
				return err
			}
		} else if _, err := x.ExecContext(ctx, `DELETE FROM summary_vec`); err != nil {
			return err
		}
	}
	_, err := x.ExecContext(ctx, `DELETE FROM summary_embeds`)
	return err
}

// deleteSummaryVector removes the vector and the bookkeeping row of one summary.
func deleteSummaryVector(ctx context.Context, x execer, id int64) error {
	if HasTable(ctx, x, "summary_vec") {
		if _, err := x.ExecContext(ctx, `DELETE FROM summary_vec WHERE rowid = ?`, id); err != nil {
			return err
		}
	}
	_, err := x.ExecContext(ctx, `DELETE FROM summary_embeds WHERE summary_id = ?`, id)
	return err
}

// SummaryUsed is the SQL condition (on the alias m of summaries) that keeps the
// summaries some chunk still refers to: only those are worth a vector.
const SummaryUsed = `EXISTS (SELECT 1 FROM chunks c WHERE c.summary_key = m.content_key)`

// SummaryEmbedCounts counts the summaries that have a vector made with
// embedder fingerprint fp (embedded), the ones that are done, still referenced
// by a chunk and have none (pending), and the ones the embedder refused
// (failed). Only summaries with text count.
func SummaryEmbedCounts(ctx context.Context, db *sql.DB, fp string) (embedded, pending, failed int, err error) {
	err = db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(e.embedded_at IS NOT NULL AND e.embedded_at <> 'failed'), 0),
		COALESCE(SUM(e.summary_id IS NULL), 0),
		COALESCE(SUM(e.embedded_at = 'failed'), 0)
		FROM summaries m LEFT JOIN summary_embeds e ON e.summary_id = m.id AND e.embed_fingerprint = ?1
		WHERE m.status = 'ok' AND m.text IS NOT NULL AND `+SummaryUsed, fp).Scan(&embedded, &pending, &failed)
	return
}
