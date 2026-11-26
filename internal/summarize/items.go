package summarize

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wamra/code-index/internal/store"
)

// Scope narrows a run, a plan or a count to part of the index. The zero Scope
// is everything.
type Scope struct {
	FileID     int64  // one file
	PathPrefix string // a directory ('/' separators, no trailing slash)
	SymbolID   int64  // one symbol (and its chunk)
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// sql renders the scope as an AND clause over the aliases f (files) and, for
// symbols, s or, for chunks, c; its numbered placeholders start at ?next.
func (sc Scope) sql(chunk bool, next int) (string, []any) {
	var b strings.Builder
	var args []any
	add := func(format string, v any) {
		b.WriteString(" AND " + fmt.Sprintf(format, next+len(args)))
		args = append(args, v)
	}
	if sc.FileID != 0 {
		add("f.id = ?%d", sc.FileID)
	}
	if sc.PathPrefix != "" {
		add(`f.path LIKE ?%d ESCAPE '\'`, likeEscape(sc.PathPrefix)+"/%")
	}
	if sc.SymbolID != 0 {
		if chunk {
			add("(c.target_kind = 'symbol' AND c.target_id = ?%d)", sc.SymbolID)
		} else {
			add("s.id = ?%d", sc.SymbolID)
		}
	}
	return b.String(), args
}

// Predicates over the summaries row m of an item: ?1 is the fingerprint, ?2
// the attempt limit.
const (
	predNew    = `(m.id IS NULL OR (m.status = 'ok' AND m.fingerprint <> ?1) OR (m.status = 'failed' AND m.fingerprint <> ?1))`
	predRetry  = `(m.status = 'failed' AND m.fingerprint = ?1 AND m.attempts < ?2)`
	predParked = `(m.status = 'failed' AND m.fingerprint = ?1 AND m.attempts >= ?2)`
	predDone   = `(m.status = 'ok' AND m.fingerprint = ?1)`
	predAll    = `(1 = 1 AND ?1 = ?1 AND ?2 = ?2)`
	predNone   = `(0 = 1 AND ?1 = ?1 AND ?2 = ?2)`
)

// from gives the rows of one kind: symbols of a function kind, or the chunks no
// function summary covers (a file's chunk, the chunk of any other symbol).
func from(kind string) (fromSQL, where, key string) {
	if kind == KindFunction {
		return `FROM symbols s JOIN files f ON f.id = s.file_id LEFT JOIN summaries m ON m.content_key = s.summary_key`,
			`f.status = 'ok' AND s.kind IN (` + store.FunctionKindsSQL() + `)`, `s.summary_key`
	}
	return `FROM chunks c JOIN files f ON f.id = c.file_id
		LEFT JOIN symbols s ON c.target_kind = 'symbol' AND s.id = c.target_id
		LEFT JOIN summaries m ON m.content_key = c.summary_key`,
		`f.status = 'ok' AND (c.target_kind = 'file' OR (s.id IS NOT NULL AND s.kind NOT IN (` + store.FunctionKindsSQL() + `)))`, `c.summary_key`
}

// KindPlan is what a run of one kind would do, in items (rows that share a
// content key count once).
type KindPlan struct {
	Kind   string
	New    int // no summary yet, or one made by another summarizer (every item under --force)
	Retry  int // failed before, will be tried again
	Parked int // failed too many times: left alone until their content or the summarizer changes
	Done   int // summarized by the current summarizer
}

// Pending is what a run would send to the model.
func (p KindPlan) Pending() int { return p.New + p.Retry }

// PlanFor counts, per kind, what a run with these settings would do. It reads
// only; rows without a content key yet are counted as new.
func PlanFor(ctx context.Context, db *sql.DB, fingerprint string, kinds []string, sc Scope, force bool) ([]KindPlan, error) {
	if len(kinds) == 0 {
		kinds = []string{KindFunction, KindChunk}
	}
	var out []KindPlan
	for _, kind := range kinds {
		fromSQL, where, key := from(kind)
		idCol := "s.id"
		if kind == KindChunk {
			idCol = "c.id"
		}
		distinct := func(pred string) string {
			return `COUNT(DISTINCT CASE WHEN ` + pred + ` THEN COALESCE(` + key + `, 'n' || ` + idCol + `) END)`
		}
		pn, pr, pp, pd := predNew, predRetry, predParked, predDone
		if force {
			pn, pr, pp, pd = predAll, predNone, predNone, predNone
		}
		scope, sargs := sc.sql(kind == KindChunk, 3)
		args := append([]any{fingerprint, store.MaxSummaryAttempts}, sargs...)
		p := KindPlan{Kind: kind}
		err := db.QueryRowContext(ctx, `SELECT `+distinct(pn)+`, `+distinct(pr)+`, `+distinct(pp)+`, `+distinct(pd)+` `+fromSQL+` WHERE `+where+scope, args...).
			Scan(&p.New, &p.Retry, &p.Parked, &p.Done)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// Count is the done, pending and failed items of one kind, for stats.
type Count struct {
	Kind                  string
	Done, Pending, Failed int
}

// CountAll counts the items of both kinds. Failed items are those marked failed
// by the current summarizer; summaries of another summarizer are pending (they
// are re-made on the next run, and shown until then). An empty fingerprint
// counts a summary of any summarizer as done.
func CountAll(ctx context.Context, db *sql.DB, fingerprint string) ([]Count, error) {
	var out []Count
	for _, kind := range []string{KindFunction, KindChunk} {
		fromSQL, where, _ := from(kind)
		c := Count{Kind: kind}
		var total int
		err := db.QueryRowContext(ctx, `SELECT count(*),
			COALESCE(SUM(m.status = 'ok' AND (?1 = '' OR m.fingerprint = ?1)), 0),
			COALESCE(SUM(m.status = 'failed' AND (?1 = '' OR m.fingerprint = ?1)), 0) `+fromSQL+` WHERE `+where, fingerprint).
			Scan(&total, &c.Done, &c.Failed)
		if err != nil {
			return nil, err
		}
		c.Pending = total - c.Done - c.Failed
		out = append(out, c)
	}
	return out, nil
}

// item is one thing to summarize.
type item struct {
	kind       string
	key        string
	pos        cursor
	path, lang string
	fileSHA    string
	symKind    string // symbol kind ("" for a file chunk)
	qualified  string
	signature  string
	doc        string
	text       string // chunk text
	start, end int    // zero-based line range of the symbol; start -1 for a file
}

// cursor is the position of the last item read: batches are keyset pages over
// (path, start line, id), so an item that was skipped or failed is not read
// again in the same run.
type cursor struct {
	path  string
	line  int
	id    int64
	valid bool
}

func (c cursor) args() (string, int, int64) {
	if !c.valid {
		return "", -2, 0
	}
	return c.path, c.line, c.id
}

// load reads up to n items of kind that match pred (predNew, predRetry or
// predAll) after cur.
func load(ctx context.Context, db *sql.DB, kind, pred, fingerprint string, sc Scope, cur cursor, n int) ([]item, error) {
	fromSQL, where, key := from(kind)
	scope, sargs := sc.sql(kind == KindChunk, 7)
	path, line, id := cur.args()
	args := append([]any{fingerprint, store.MaxSummaryAttempts, path, line, id, n}, sargs...)
	var q string
	if kind == KindFunction {
		q = `SELECT ` + key + `, s.kind, s.qualified_name, COALESCE(s.signature,''), COALESCE(s.doc,''), s.start_line, s.end_line, f.path, f.lang, f.sha256, s.start_line, s.id ` +
			fromSQL + ` WHERE ` + where + ` AND ` + pred + scope + ` AND (f.path, s.start_line, s.id) > (?3, ?4, ?5)
ORDER BY f.path, s.start_line, s.id LIMIT ?6`
	} else {
		q = `SELECT ` + key + `, c.target_kind, c.text, COALESCE(s.kind,''), COALESCE(s.qualified_name,''), COALESCE(s.start_line,-1), COALESCE(s.end_line,-1), f.path, f.lang, f.sha256, COALESCE(s.start_line,-1), c.id ` +
			fromSQL + ` WHERE ` + where + ` AND ` + pred + scope + ` AND (f.path, COALESCE(s.start_line,-1), c.id) > (?3, ?4, ?5)
ORDER BY f.path, COALESCE(s.start_line,-1), c.id LIMIT ?6`
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []item
	for rows.Next() {
		it := item{kind: kind}
		var k sql.NullString
		if kind == KindFunction {
			err = rows.Scan(&k, &it.symKind, &it.qualified, &it.signature, &it.doc, &it.start, &it.end, &it.path, &it.lang, &it.fileSHA, &it.pos.line, &it.pos.id)
		} else {
			var targetKind string
			err = rows.Scan(&k, &targetKind, &it.text, &it.symKind, &it.qualified, &it.start, &it.end, &it.path, &it.lang, &it.fileSHA, &it.pos.line, &it.pos.id)
			if targetKind == "file" {
				it.start, it.end = -1, -1
			}
		}
		if err != nil {
			return nil, err
		}
		it.key = k.String
		it.pos.path, it.pos.valid = it.path, true
		out = append(out, it)
	}
	return out, rows.Err()
}

// sources reads and caches the file of the item being summarized.
type sources struct {
	root  string
	path  string
	lines []string
	err   string
}

// open loads rel and checks it is the file that was indexed. It returns "" or
// why the file cannot be used: the item is skipped, not marked failed, and stays
// pending until the file is indexed again.
func (s *sources) open(rel, wantSHA string) string {
	if s.path == rel {
		return s.err
	}
	s.path, s.lines, s.err = rel, nil, ""
	data, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(rel)))
	if err != nil {
		s.err = "file missing or unreadable"
		return s.err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != wantSHA {
		s.err = "file changed since it was indexed"
		return s.err
	}
	text := strings.ToValidUTF8(string(data), "\ufffd")
	text = strings.TrimPrefix(text, "\ufeff")
	s.lines = strings.Split(text, "\n")
	for i, l := range s.lines {
		s.lines[i] = strings.TrimSuffix(l, "\r")
	}
	return ""
}

// source returns the lines [start, end] (zero-based, inclusive), or the whole
// file for start < 0.
func (s *sources) source(start, end int) string {
	if start < 0 {
		return strings.Join(s.lines, "\n")
	}
	if start >= len(s.lines) {
		return ""
	}
	return strings.Join(s.lines[start:min(end+1, len(s.lines))], "\n")
}

// input builds the user message for an item: a short header (language, file,
// kind, name, signature, doc) and the source, clipped to maxChars.
func (it item) input(src string, maxChars int) string {
	var b strings.Builder
	b.WriteString("Language: " + it.lang + "\n")
	b.WriteString("File: " + it.path + "\n")
	switch {
	case it.kind == KindFunction:
		b.WriteString("Kind: " + it.symKind + "\nName: " + it.qualified + "\n")
		if it.signature != "" {
			b.WriteString("Signature: " + oneLine(it.signature) + "\n")
		}
		if it.doc != "" {
			b.WriteString("Doc: " + oneLine(it.doc) + "\n")
		}
	case it.start < 0:
		b.WriteString("Kind: file\n\nIndex entry:\n" + it.text + "\n")
	default:
		b.WriteString("Kind: " + it.symKind + "\nName: " + it.qualified + "\n\nIndex entry:\n" + it.text + "\n")
	}
	b.WriteString("\nSource:\n" + src)
	return ClipTo(b.String(), maxChars)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func (it item) label() string {
	if it.start < 0 {
		return "file " + it.path
	}
	return fmt.Sprintf("%s %s (%s:%d)", it.symKind, it.qualified, it.path, it.start+1)
}
