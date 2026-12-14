package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
)

// CreateChunkVecSQL returns the statement that creates chunk_vec with dims: a
// plain table of little-endian float32 vectors keyed by chunks.id (the rowid,
// so `rowid` keeps working in the statements that wrote the vec0 table of
// v3.1.1), with the metadata columns kind and lang the vector search filters
// on. Ranking is done in Go (Nearest), so the table needs no extension module.
// The CHECK keeps every vector at the index's size, as the vec0 table did.
func CreateChunkVecSQL(dims int) string {
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS chunk_vec(
  id INTEGER PRIMARY KEY,
  embedding BLOB NOT NULL CHECK(length(embedding) = %d),
  kind TEXT,
  lang TEXT
)`, dims*4)
}

// VecDims returns meta.vec_dims (0 when chunk_vec was never created).
func (s *Store) VecDims(ctx context.Context) (int, error) {
	v, err := s.Meta(ctx, "vec_dims")
	if err != nil || v == "" {
		return 0, err
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("meta.vec_dims %q: %w", v, err)
	}
	return n, nil
}

// EnsureVec makes chunk_vec exist with dims. When it exists with another
// size it is dropped and recreated empty, and every chunk goes back to
// pending (a changed embedder never leaves a mix of models).
func (s *Store) EnsureVec(ctx context.Context, dims int) error {
	stored, err := s.VecDims(ctx)
	if err != nil {
		return err
	}
	if stored == dims {
		_, err := s.db.ExecContext(ctx, CreateSummaryVecSQL(dims)) // a database embedded before summaries had vectors
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if stored != 0 {
		if err := DropVec(ctx, tx, ChunkVecTable); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM vec_stash`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chunks SET embedded_at=NULL, embed_fingerprint=NULL`); err != nil {
			return err
		}
		if err := dropSummaryVectors(ctx, tx, true); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, CreateChunkVecSQL(dims)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, CreateSummaryVecSQL(dims)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES('vec_dims', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, strconv.Itoa(dims)); err != nil {
		return err
	}
	return tx.Commit()
}

// ResetVectors empties chunk_vec, summary_vec and the vector stash and marks every chunk pending.
func (s *Store) ResetVectors(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if d, _ := s.VecDims(ctx); d > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM chunk_vec`); err != nil {
			return err
		}
	}
	if err := dropSummaryVectors(ctx, tx, false); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM vec_stash`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chunks SET embedded_at=NULL, embed_fingerprint=NULL`); err != nil {
		return err
	}
	return tx.Commit()
}

// FTSCommand runs an FTS5 special command ('rebuild', 'integrity-check', ...).
func FTSCommand(ctx context.Context, db *sql.DB, table, cmd string) error {
	if _, err := db.ExecContext(ctx, `INSERT INTO "`+table+`"("`+table+`") VALUES('`+cmd+`')`); err != nil {
		return fmt.Errorf("%s %s: %w", table, cmd, err)
	}
	return nil
}

// MetaText fits s into the 12 bytes a vec0 text metadata column kept, so
// inserts and filters agree with the rows v3.1.1 wrote.
func MetaText(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// DeleteFileData removes a file's symbols, edges, chunks and their FTS and
// vector rows inside tx (the files row itself stays). Summaries are keyed by
// content, not by row, so they stay; PruneSummaries removes the ones whose code
// is gone. hasVec says whether
// chunk_vec exists.
func DeleteFileData(ctx context.Context, tx *sql.Tx, fileID int64, hasVec bool) error {
	stmts := []string{
		`DELETE FROM name_fts WHERE rowid IN (SELECT id FROM symbols WHERE file_id=?1)`,
		`DELETE FROM chunk_fts WHERE rowid IN (SELECT id FROM chunks WHERE file_id=?1)`,
		`DELETE FROM body_fts WHERE rowid IN (SELECT id FROM body_chunks WHERE file_id=?1)`,
	}
	if hasVec {
		stmts = append(stmts, `DELETE FROM chunk_vec WHERE rowid IN (SELECT id FROM chunks WHERE file_id=?1)`)
	}
	stmts = append(stmts,
		`DELETE FROM edges WHERE file_id=?1`,
		`DELETE FROM chunks WHERE file_id=?1`,
		`DELETE FROM body_chunks WHERE file_id=?1`,
		`DELETE FROM symbols WHERE file_id=?1`,
	)
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q, fileID); err != nil {
			return err
		}
	}
	return nil
}

// StashVectors moves the vectors of the embedded chunks selected by chunkIDs (a
// SELECT of chunks.id, with ? placeholders filled by args) into vec_stash, keyed by
// file and text hash, so rewriting the chunks does not lose them. Call it inside
// the transaction that deletes the chunks, only when chunk_vec exists. The
// vector is copied one chunk at a time inside SQLite; nothing is held in memory.
func StashVectors(ctx context.Context, tx *sql.Tx, chunkIDs string, args ...any) error {
	_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO vec_stash(file_id, text_sha256, embed_fingerprint, embedded_at, embedding)
SELECT c.file_id, c.text_sha256, c.embed_fingerprint, c.embedded_at, v.embedding
FROM chunks c JOIN chunk_vec v ON v.rowid = c.id
WHERE c.id IN (`+chunkIDs+`) AND c.embedded_at IS NOT NULL AND c.embedded_at <> 'failed' AND c.embed_fingerprint IS NOT NULL`, args...)
	return err
}

// StashFileVectors stashes the vectors of every embedded chunk of a file.
func StashFileVectors(ctx context.Context, tx *sql.Tx, fileID int64) error {
	return StashVectors(ctx, tx, `SELECT id FROM chunks WHERE file_id=?`, fileID)
}

// RestoreVectors gives each pending chunk the stashed vector of its file and
// text hash (same fingerprint as meta.embed_fingerprint), marking it embedded as
// it was before the rewrite, then empties the stash of every file that is not
// in the failed state. Run it after the chunk texts are final (refreshLinks
// done); pass keepAll when the run did not finish, so nothing is dropped early.
// It returns how many vectors were restored.
func (s *Store) RestoreVectors(ctx context.Context, keepAll bool) (int, error) {
	dims, err := s.VecDims(ctx)
	if err != nil || dims == 0 {
		return 0, err
	}
	fp, err := s.Meta(ctx, "embed_fingerprint")
	if err != nil {
		return 0, err
	}
	type item struct {
		id         int64
		kind, lang string
		sha        string
		file       int64
	}
	total := 0
	for ctx.Err() == nil && fp != "" {
		rows, err := s.db.QueryContext(ctx, `SELECT c.id, c.file_id, c.text_sha256, COALESCE(s.kind, c.target_kind), f.lang
FROM chunks c JOIN files f ON f.id = c.file_id
LEFT JOIN symbols s ON c.target_kind = 'symbol' AND s.id = c.target_id
WHERE c.embedded_at IS NULL AND EXISTS (SELECT 1 FROM vec_stash v WHERE v.file_id = c.file_id AND v.text_sha256 = c.text_sha256 AND v.embed_fingerprint = ?)
ORDER BY c.id LIMIT 500`, fp)
		if err != nil {
			return total, err
		}
		var batch []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.file, &it.sha, &it.kind, &it.lang); err != nil {
				rows.Close()
				return total, err
			}
			batch = append(batch, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return total, err
		}
		if len(batch) == 0 {
			break
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return total, err
		}
		for _, it := range batch {
			var emb []byte
			var at string
			if err := tx.QueryRowContext(ctx, `SELECT embedding, embedded_at FROM vec_stash WHERE file_id=? AND text_sha256=?`, it.file, it.sha).Scan(&emb, &at); err != nil {
				tx.Rollback()
				return total, err
			}
			if len(emb) != 4*dims { // another size than chunk_vec (EnsureVec empties the stash, so not expected): drop it
				if _, err := tx.ExecContext(ctx, `DELETE FROM vec_stash WHERE file_id=? AND text_sha256=?`, it.file, it.sha); err != nil {
					tx.Rollback()
					return total, err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM chunk_vec WHERE rowid=?`, it.id); err != nil {
				tx.Rollback()
				return total, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?, ?, ?, ?)`,
				it.id, emb, MetaText(it.kind), MetaText(it.lang)); err != nil {
				tx.Rollback()
				return total, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE chunks SET embedded_at=?, embed_fingerprint=? WHERE id=?`, at, fp, it.id); err != nil {
				tx.Rollback()
				return total, err
			}
			total++
		}
		if err := tx.Commit(); err != nil {
			return total, err
		}
	}
	if err := ctx.Err(); err != nil {
		return total, err
	}
	if !keepAll {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM vec_stash WHERE file_id IN (SELECT id FROM files WHERE status <> 'failed')`); err != nil {
			return total, err
		}
	}
	return total, nil
}

// FTSIntegrity checks the full-text table with PRAGMA integrity_check, which
// runs the FTS5 integrity check without writing (FTSCommand's 'integrity-check'
// is an INSERT and needs a writable database). A problem is an error that
// carries what SQLite reported.
func FTSIntegrity(ctx context.Context, db *sql.DB, table string) error {
	rows, err := db.QueryContext(ctx, `PRAGMA integrity_check("`+table+`")`)
	if err != nil {
		return fmt.Errorf("%s integrity-check: %w", table, err)
	}
	defer rows.Close()
	var problems []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return fmt.Errorf("%s integrity-check: %w", table, err)
		}
		if s != "ok" {
			problems = append(problems, s)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%s integrity-check: %w", table, err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s integrity-check: %s", table, strings.Join(problems, "; "))
	}
	return nil
}
