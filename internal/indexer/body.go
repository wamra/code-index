package indexer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/store"
)

// Body text: the text of every indexed file, cut into line windows and stored
// in body_chunks / body_fts, so a search finds comments, string literals,
// error messages and config values that the symbol chunks (names, signatures,
// doc comments) do not hold. A window is bodyWindowLines lines long, overlaps
// the next one by bodyOverlapLines lines and ends early at bodyWindowBytes. A
// longer line is cut at bodyLineBytes. A window of blank lines is not stored.
//
// Which files get windows is exactly which files the indexer indexes: the walk
// already leaves out ignored files, the secret-file patterns (index.secret_ignore)
// and files over index.max_file_size, so none of them can reach the body index.
// index.body_max_file_size lowers the size limit for body text only, and
// index.body_search false stores none.
const (
	bodyWindowLines  = 24
	bodyOverlapLines = 4
	bodyWindowBytes  = 4000
	bodyLineBytes    = 1000

	// bodyLayout names the window layout; meta.body_layout holds it, and a
	// different value (a release that cuts windows another way) clears the stored
	// windows so the next run fills them again.
	bodyLayout = "v2:24:4:4000:1000"
)

// bodyChunk is one window: 1-based inclusive line range and its text.
type bodyChunk struct {
	start, end int
	text       string
}

// bodyLimit is the largest file size that gets body text; 0 means none.
func bodyLimit(cfg config.Config) int64 {
	if !cfg.Index.BodySearchOn() {
		return 0
	}
	return min(cfg.Index.BodyMaxFileSize, cfg.Index.MaxFileSize)
}

// chunkBody cuts text into windows.
func chunkBody(text string) []bodyChunk {
	text = strings.ToValidUTF8(text, "�")
	text = strings.TrimPrefix(text, "\ufeff")
	lines := splitLines(text)
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	for i, l := range lines {
		l = strings.TrimRight(l, " \t")
		if len(l) > bodyLineBytes {
			l = strings.ToValidUTF8(l[:bodyLineBytes], "")
		}
		lines[i] = l
	}
	var out []bodyChunk
	for i := 0; i < len(lines); {
		j, size := i, 0
		for j < len(lines) && j-i < bodyWindowLines && (j == i || size+len(lines[j])+1 <= bodyWindowBytes) {
			size += len(lines[j]) + 1
			j++
		}
		if w := strings.Join(lines[i:j], "\n"); strings.TrimSpace(w) != "" {
			out = append(out, bodyChunk{start: i + 1, end: j, text: w})
		}
		if j >= len(lines) {
			break
		}
		if next := j - bodyOverlapLines; next > i {
			i = next
		} else {
			i = j
		}
	}
	return out
}

// writeBody replaces the body windows of a file inside tx and records the
// content hash they were made from.
func writeBody(ctx context.Context, tx *sql.Tx, fileID int64, sha, text string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM body_fts WHERE rowid IN (SELECT id FROM body_chunks WHERE file_id=?1)`, fileID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM body_chunks WHERE file_id=?`, fileID); err != nil {
		return err
	}
	for _, c := range chunkBody(text) {
		res, err := tx.ExecContext(ctx, `INSERT INTO body_chunks(file_id, start_line, end_line) VALUES (?,?,?)`, fileID, c.start, c.end)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx, `INSERT INTO body_fts(rowid, text, words) VALUES (?,?,?)`, id, c.text, store.BodyWords(c.text)); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE files SET body_sha=? WHERE id=?`, sha, fileID)
	return err
}

// clearBody removes the body windows of the files selected by where (a SQL
// condition on files, with args) and their markers.
func clearBody(ctx context.Context, db *sql.DB, where string, args ...any) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	sel := `SELECT id FROM files WHERE ` + where
	for _, q := range []string{
		`DELETE FROM body_fts WHERE rowid IN (SELECT id FROM body_chunks WHERE file_id IN (` + sel + `))`,
		`DELETE FROM body_chunks WHERE file_id IN (` + sel + `)`,
		`UPDATE files SET body_sha=NULL WHERE ` + where,
	} {
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// syncBody brings the body index in line with the files of this run. Windows are
// removed when body search is off, when the window layout changed and for a
// file over the size limit. Every indexed ('ok') file whose windows are not
// those of its current content gets them, read from disk. This is how an index
// made before body search existed fills in place: only the body tables and
// files.body_sha are written, no symbol, chunk, edge, summary or vector is
// touched, and a file is read only when its own marker is missing. A file whose
// content on disk no longer matches the stored hash is skipped (the next run
// indexes it again, and that writes its windows).
func syncBody(ctx context.Context, st *store.Store, cfg config.Config, root string, allowed map[string]bool, o Options, res *Result) error {
	db := st.DB()
	limit := bodyLimit(cfg)
	if limit == 0 {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM files WHERE COALESCE(body_sha,'') <> ''`).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			if err := clearBody(ctx, db, `1=1`); err != nil {
				return err
			}
			o.logf("body search is off: removed the body text of %d file(s)", n)
		}
		return st.SetMeta(ctx, "body_layout", "")
	}
	if prev, err := st.Meta(ctx, "body_layout"); err != nil {
		return err
	} else if prev != bodyLayout {
		if err := clearBody(ctx, db, `1=1`); err != nil {
			return err
		}
		if err := st.SetMeta(ctx, "body_layout", bodyLayout); err != nil {
			return err
		}
	}
	if err := clearBody(ctx, db, `COALESCE(body_sha,'') <> '' AND COALESCE(size,0) > ?`, limit); err != nil {
		return err
	}
	rows, err := db.QueryContext(ctx, `SELECT id, path, sha256 FROM files WHERE status = 'ok' AND COALESCE(size,0) <= ? AND COALESCE(body_sha,'') <> sha256 ORDER BY path`, limit)
	if err != nil {
		return err
	}
	type todo struct {
		id        int64
		path, sha string
	}
	var work []todo
	for rows.Next() {
		var t todo
		if err := rows.Scan(&t.id, &t.path, &t.sha); err != nil {
			rows.Close()
			return err
		}
		work = append(work, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, t := range work {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !allowed[t.path] {
			continue // not a file of this walk (ignored, secret or too large now): never read for body text
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(t.path)))
		if err != nil || looksBinary(data) || sha256Hex(data) != t.sha {
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := writeBody(ctx, tx, t.id, t.sha, string(data)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		res.BodyFilled++
	}
	if res.BodyFilled > 0 {
		o.logf("body text filled for %d file(s) without re-indexing them", res.BodyFilled)
	}
	return nil
}
