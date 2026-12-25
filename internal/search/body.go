package search

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/wamra/code-index/internal/store"
)

// Body text search: the full-text leg over body_fts, the line windows of every
// indexed file (comments, literals and the code inside functions), which chunk_fts
// does not hold. A hit is a window: path, line range and a short snippet.
const (
	// KindText is the --kind value that restricts a search to body text.
	KindText = "text"

	// bodyPerFile is how many windows of one file a result list shows.
	bodyPerFile = 2
	// SnippetRunes caps a snippet.
	SnippetRunes = 160
	// bodyFetchFactor widens the BM25 fetch before the all-terms re-rank.
	bodyFetchFactor = 4
)

// hasBody reports whether the index has body text: the tables exist (an index
// made by an older release does not have them) and hold a window.
func hasBody(ctx context.Context, db *sql.DB) bool {
	var one int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM body_chunks LIMIT 1`).Scan(&one)
	return err == nil
}

// words is the lowercase word list FTS5's unicode61 tokenizer sees in s.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !(unicode.IsLetter(r) || unicode.IsDigit(r)) })
}

// bodyLeg is BM25 over body_fts with OR semantics, fetched wider than n and then
// ordered by: the whole query as a phrase in the window, then how many distinct
// query words the window holds, then BM25. n windows are returned.
func bodyLeg(ctx context.Context, db *sql.DB, q string, n int, o Opts) ([]cand, error) {
	if o.NoBody || (o.Kind != "" && !strings.EqualFold(o.Kind, KindText)) || !hasBody(ctx, db) {
		return nil, nil
	}
	toks := ftsTokens(q)
	if o.Tuning.MaxTerms > 0 && len(toks) > o.Tuning.MaxTerms {
		toks = toks[:o.Tuning.MaxTerms]
	}
	if len(toks) == 0 {
		return nil, nil
	}
	quoted := make([]string, len(toks))
	for i, t := range toks {
		quoted[i] = quoteFTS(t)
	}
	args := []any{strings.Join(quoted, " OR ")}
	where := filters(Opts{Lang: o.Lang, Path: o.Path, goPath: o.goPath}, "''", &args)
	where += o.scopeBody(&args)
	args = append(args, widen(o.Tuning, n, o)*bodyFetchFactor)
	rows, err := db.QueryContext(ctx, `SELECT b.id, -bm25(body_fts), body_fts.text, f.path
FROM body_fts JOIN body_chunks b ON b.id = body_fts.rowid JOIN files f ON f.id = b.file_id
WHERE body_fts MATCH ?`+where+`
ORDER BY bm25(body_fts), b.id LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("body search: %w", err)
	}
	defer rows.Close()
	type scored struct {
		c       cand
		phrase  bool
		matched int
	}
	phrase := " " + strings.Join(words(q), " ") + " "
	var got []scored
	for rows.Next() {
		var s scored
		var text, p string
		if err := rows.Scan(&s.c.id, &s.c.score, &text, &p); err != nil {
			return nil, err
		}
		if !o.keepPath(p) {
			continue // the Go path filter runs before the re-rank cuts the list
		}
		s.c.kind = "text"
		ws := words(text)
		have := wordSet(text)
		for _, t := range toks {
			if have[t] {
				s.matched++
			}
		}
		s.phrase = len(words(q)) > 1 && strings.Contains(" "+strings.Join(ws, " ")+" ", phrase)
		got = append(got, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(got, func(i, j int) bool {
		if got[i].phrase != got[j].phrase {
			return got[i].phrase
		}
		return got[i].matched > got[j].matched
	})
	if len(got) > n {
		got = got[:n]
	}
	out := make([]cand, len(got))
	for i, s := range got {
		out[i] = s.c
		out[i].legs = legBody
	}
	return out, nil
}

// bodyHit fills h from window id: path, line range, and the line of the window
// that holds the most query words as the snippet (MatchLine is its number). ok is
// false when the window is gone.
func bodyHit(ctx context.Context, db *sql.DB, id int64, q string, h *Hit) (mtime, size int64, sha string, start int, ok bool, err error) {
	var text string
	err = db.QueryRowContext(ctx, `SELECT f.id, f.path, f.lang, COALESCE(f.mtime,0), COALESCE(f.size,0), f.sha256, b.start_line, b.end_line, body_fts.text
FROM body_chunks b JOIN files f ON f.id = b.file_id JOIN body_fts ON body_fts.rowid = b.id WHERE b.id = ?`, id).
		Scan(&h.FileID, &h.Path, &h.Lang, &mtime, &size, &sha, &start, &h.EndLine, &text)
	if err == sql.ErrNoRows {
		return 0, 0, "", 0, false, nil
	}
	if err != nil {
		return 0, 0, "", 0, false, err
	}
	toks := ftsTokens(q)
	best, bestN := 0, -1
	for i, line := range strings.Split(text, "\n") {
		have := wordSet(line)
		n := 0
		for _, t := range toks {
			if have[t] {
				n++
			}
		}
		if n > bestN {
			best, bestN = i, n
			h.Snippet = strings.TrimSpace(line)
		}
	}
	h.Snippet = capRunes(strings.Join(strings.Fields(h.Snippet), " "), SnippetRunes)
	h.TargetKind, h.Kind = "text", "text"
	h.Line = start
	h.MatchLine = start + best
	h.Name = fmt.Sprintf("%s:%d-%d", h.Path, start, h.EndLine)
	h.Qualified = h.Name
	return mtime, size, sha, start, true, nil
}

// wordSet is the words of s plus the sub-words of its camelCase identifiers.
func wordSet(s string) map[string]bool {
	have := map[string]bool{}
	for _, w := range words(s) {
		have[w] = true
	}
	for _, w := range strings.Fields(store.BodyWords(s)) {
		have[w] = true
	}
	return have
}

func capRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}
