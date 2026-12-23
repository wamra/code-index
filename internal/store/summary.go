package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Summary kinds (summaries.kind).
const (
	SummaryFunction = "function"
	SummaryChunk    = "chunk"
)

// Summary statuses (summaries.status).
const (
	StatusOK     = "ok"
	StatusFailed = "failed"
)

// FunctionKinds are the symbol kinds that get a function summary: the callable
// and container kinds. Every other chunk (a file's chunk, the chunk of a
// property, an event, ...) is summarized as a chunk.
var FunctionKinds = []string{
	"function", "method", "constructor", "operator",
	"class", "interface", "struct", "enum", "module", "namespace", "package",
}

// IsFunctionKind reports whether a symbol of kind gets a function summary.
func IsFunctionKind(kind string) bool {
	for _, k := range FunctionKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// FunctionKindsSQL is FunctionKinds as the body of an SQL IN list.
func FunctionKindsSQL() string {
	q := make([]string, len(FunctionKinds))
	for i, k := range FunctionKinds {
		q[i] = "'" + k + "'"
	}
	return strings.Join(q, ",")
}

func keyOf(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SymbolKey is the content key of a symbol's summary: what the summary
// describes (kind, qualified name, signature, doc comment and the hash of the
// body lines). The file, the line numbers and the file's other contents are
// not part of it, so moving code or editing its neighbours keeps its summary.
func SymbolKey(kind, qualified, signature, doc, bodySHA string) string {
	return keyOf("symbol", kind, qualified, signature, doc, bodySHA)
}

// ChunkKey is the content key of the summary that describes a chunk. A chunk
// of a symbol is described through the symbol (symKey, from SymbolKey): the
// summary of a symbol with a function kind is the function summary itself, and
// any other symbol gets a key of its own derived from symKey. The chunk text
// is not used for these, because it changes whenever the call graph does
// (its "calls:" and "called by:" lines). The chunk of a file has a key from its
// text and the hash of the file.
func ChunkKey(targetKind, symKind, symKey, textSHA, fileSHA string) string {
	if targetKind == "symbol" && symKey != "" {
		if IsFunctionKind(symKind) {
			return symKey
		}
		return keyOf("chunk", "symbol", symKey)
	}
	return keyOf("chunk", targetKind, textSHA, fileSHA)
}

// migrateSummaries replaces the summaries table of releases before the
// content-addressed layout (it had no content_key column and no release ever
// wrote to it) with the current one, in one write transaction.
func migrateSummaries(db *sql.DB) error {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	commit := false
	defer func() {
		if !commit {
			_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('summaries') WHERE name='content_key'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := conn.ExecContext(ctx, `DROP TABLE summaries`); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, schemaSQL); err != nil { // recreates it; the rest is IF NOT EXISTS
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	commit = true
	return nil
}

// summaryIndexes are created after the summary_key columns exist (an old
// database gets the columns in migrate, after schema.sql ran).
func summaryIndexes(db *sql.DB) error {
	for _, q := range []string{
		`CREATE INDEX IF NOT EXISTS symbols_summary ON symbols(summary_key)`,
		`CREATE INDEX IF NOT EXISTS chunks_summary ON chunks(summary_key)`,
		`CREATE INDEX IF NOT EXISTS symbols_nokey ON symbols(id) WHERE summary_key IS NULL`,
		`CREATE INDEX IF NOT EXISTS chunks_nokey ON chunks(id) WHERE summary_key IS NULL`,
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// BackfillSummaryKeys computes summary_key for symbols and chunks that have
// none: rows of an index made before summaries, alias symbols, rows inserted
// by other means. It returns how many rows it filled. With no such rows it is
// two index probes.
func BackfillSummaryKeys(ctx context.Context, db *sql.DB) (int, error) {
	total := 0
	for {
		n, err := backfillSymbols(ctx, db)
		if err != nil {
			return total, err
		}
		total += n
		if n < backfillBatch {
			break
		}
	}
	for {
		n, err := backfillChunks(ctx, db)
		if err != nil {
			return total, err
		}
		total += n
		if n < backfillBatch {
			break
		}
	}
	return total, nil
}

const backfillBatch = 2000

func backfillSymbols(ctx context.Context, db *sql.DB) (int, error) {
	type row struct {
		id  int64
		key string
	}
	rows, err := db.QueryContext(ctx, `SELECT id, kind, qualified_name, COALESCE(signature,''), COALESCE(doc,''), COALESCE(body_sha256,'')
		FROM symbols WHERE summary_key IS NULL ORDER BY id LIMIT ?`, backfillBatch)
	if err != nil {
		return 0, err
	}
	var out []row
	for rows.Next() {
		var r row
		var kind, q, sig, doc, body string
		if err := rows.Scan(&r.id, &kind, &q, &sig, &doc, &body); err != nil {
			rows.Close()
			return 0, err
		}
		r.key = SymbolKey(kind, q, sig, doc, body)
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, r := range out {
		if _, err := tx.ExecContext(ctx, `UPDATE symbols SET summary_key=? WHERE id=?`, r.key, r.id); err != nil {
			return 0, err
		}
	}
	return len(out), tx.Commit()
}

func backfillChunks(ctx context.Context, db *sql.DB) (int, error) {
	type row struct {
		id  int64
		key string
	}
	rows, err := db.QueryContext(ctx, `SELECT c.id, c.target_kind, c.text_sha256, f.sha256, COALESCE(s.kind,''), COALESCE(s.summary_key,'')
		FROM chunks c JOIN files f ON f.id = c.file_id
		LEFT JOIN symbols s ON c.target_kind = 'symbol' AND s.id = c.target_id
		WHERE c.summary_key IS NULL ORDER BY c.id LIMIT ?`, backfillBatch)
	if err != nil {
		return 0, err
	}
	var out []row
	for rows.Next() {
		var r row
		var tk, tsha, fsha, skind, skey string
		if err := rows.Scan(&r.id, &tk, &tsha, &fsha, &skind, &skey); err != nil {
			rows.Close()
			return 0, err
		}
		r.key = ChunkKey(tk, skind, skey, tsha, fsha)
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, r := range out {
		if _, err := tx.ExecContext(ctx, `UPDATE chunks SET summary_key=? WHERE id=?`, r.key, r.id); err != nil {
			return 0, err
		}
	}
	return len(out), tx.Commit()
}

// PruneSummaries deletes the summaries (and their full-text rows) that no
// symbol and no chunk refers to any more: the code they described was changed
// or deleted. Rows without a key are filled first, so their summaries are not
// mistaken for orphans. It returns how many summaries it removed.
func PruneSummaries(ctx context.Context, db *sql.DB) (int, error) {
	if _, err := BackfillSummaryKeys(ctx, db); err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	const orphan = `NOT EXISTS (SELECT 1 FROM symbols s WHERE s.summary_key = summaries.content_key)
		AND NOT EXISTS (SELECT 1 FROM chunks c WHERE c.summary_key = summaries.content_key)`
	if HasTable(ctx, tx, "summary_vec") {
		if _, err := tx.ExecContext(ctx, `DELETE FROM summary_vec WHERE rowid IN (SELECT id FROM summaries WHERE `+orphan+`)`); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM summary_embeds WHERE summary_id IN (SELECT id FROM summaries WHERE `+orphan+`)`); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM summary_fts WHERE rowid IN (SELECT id FROM summaries WHERE `+orphan+`)`); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM summaries WHERE `+orphan)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), commitAfter(tx, BeforePruneCommit)
}

// MaxSummaryAttempts is how many failed attempts in a row an item gets; after
// that it stays failed until its content or the summarizer changes, or --force.
const MaxSummaryAttempts = 3

// BeforeSummaryCommit and BeforePruneCommit are test hooks: they run just
// before the transaction that stores one summary, or prunes orphans, commits.
var BeforeSummaryCommit, BeforePruneCommit func()

func commitAfter(tx *sql.Tx, hook func()) error {
	if hook != nil {
		hook()
	}
	return tx.Commit()
}

// SummaryOK stores a finished summary under key (replacing any earlier row of
// that key) and indexes its text.
func SummaryOK(ctx context.Context, db *sql.DB, key, kind, fingerprint, text string) error {
	return putSummary(ctx, db, key, kind, fingerprint, text, "", true)
}

// SummaryFail records a failed attempt. A row that already holds a summary is
// kept as it is (an older summary beats none).
func SummaryFail(ctx context.Context, db *sql.DB, key, kind, fingerprint, reason string) error {
	return putSummary(ctx, db, key, kind, fingerprint, "", reason, false)
}

func putSummary(ctx context.Context, db *sql.DB, key, kind, fingerprint, text, reason string, ok bool) error {
	tx, err := db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339)
	var id int64
	var status string
	var attempts int
	var oldFP string
	var oldText sql.NullString
	err = tx.QueryRow(`SELECT id, status, attempts, fingerprint, text FROM summaries WHERE content_key=?`, key).Scan(&id, &status, &attempts, &oldFP, &oldText)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	switch {
	case ok && exists:
		_, err = tx.Exec(`UPDATE summaries SET kind=?, fingerprint=?, text=?, status='ok', fail_reason=NULL, attempts=0, updated_at=? WHERE id=?`,
			kind, fingerprint, text, now, id)
	case ok:
		var res sql.Result
		if res, err = tx.Exec(`INSERT INTO summaries(content_key, kind, fingerprint, text, status, attempts, updated_at) VALUES (?,?,?,?, 'ok', 0, ?)`,
			key, kind, fingerprint, text, now); err == nil {
			id, err = res.LastInsertId()
		}
	case exists && status == StatusOK:
		return nil // keep the older summary
	case exists:
		if oldFP != fingerprint {
			attempts = 0
		}
		_, err = tx.Exec(`UPDATE summaries SET kind=?, fingerprint=?, fail_reason=?, attempts=?, updated_at=? WHERE id=?`,
			kind, fingerprint, reason, attempts+1, now, id)
	default:
		_, err = tx.Exec(`INSERT INTO summaries(content_key, kind, fingerprint, text, status, fail_reason, attempts, updated_at) VALUES (?,?,?,NULL,'failed',?,1,?)`,
			key, kind, fingerprint, reason, now)
	}
	if err != nil {
		return err
	}
	if ok && exists && (!oldText.Valid || oldText.String != text) {
		// the vector of the old text no longer describes the summary
		if err := deleteSummaryVector(context.WithoutCancel(ctx), tx, id); err != nil {
			return err
		}
	}
	if ok {
		if _, err := tx.Exec(`DELETE FROM summary_fts WHERE rowid=?`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO summary_fts(rowid, text) VALUES (?,?)`, id, text); err != nil {
			return err
		}
	}
	return commitAfter(tx, BeforeSummaryCommit)
}

// SymbolSummary returns the summary text of the symbol with this id ("" when
// it has none). A summary made by an earlier summarizer still counts.
func SymbolSummary(ctx context.Context, db *sql.DB, symbolID int64) string {
	var t sql.NullString
	_ = db.QueryRowContext(ctx, `SELECT text FROM summaries WHERE status = 'ok' AND content_key IN (
		SELECT summary_key FROM symbols WHERE id = ?1
		UNION SELECT summary_key FROM chunks WHERE target_kind = 'symbol' AND target_id = ?1) LIMIT 1`, symbolID).Scan(&t)
	return t.String
}

// FileSummary returns the summary text of the chunk of file fileID.
func FileSummary(ctx context.Context, db *sql.DB, fileID int64) string {
	var t sql.NullString
	_ = db.QueryRowContext(ctx, `SELECT m.text FROM chunks c JOIN summaries m ON m.content_key = c.summary_key
		WHERE c.target_kind = 'file' AND c.target_id = ? AND m.status = 'ok' ORDER BY c.id LIMIT 1`, fileID).Scan(&t)
	return t.String
}
