package search

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/ignore"
)

// The --path filter has three forms:
//
//   - plain text (no * ? [ and no "re:" prefix): a substring of the file path,
//     applied in SQL (LIKE) and again on the hydrated hit, as it always was;
//   - text with * ? or [: a glob matched against the slash-separated path (no
//     slash in the pattern: the base name at any depth; a slash: from the repo
//     root; ** crosses directories), see ignore.CompilePath;
//   - "re:" followed by a Go (RE2) regular expression, case-sensitive and
//     tested unanchored against the path.
//
// SQL cannot match the last two, so each leg fetches a wider candidate list
// (n * search.path_filter_multiplier, at most search.path_filter_max, never
// fewer than n), keeps the candidates whose file path matches and cuts the list
// back to n before the legs are fused, so a hit is never returned for a file
// that does not match and the order is the one of the unfiltered search.

// pathMatcher compiles o.Path when it needs the Go filter; nil for no path or a
// plain substring.
func pathMatcher(p string) (func(string) bool, error) {
	if p == "" || (!strings.HasPrefix(p, ignore.RegexPrefix) && !ignore.HasMeta(p)) {
		return nil, nil
	}
	m, err := ignore.CompilePath(p)
	if err != nil {
		return nil, fmt.Errorf("--path: %w", err)
	}
	return m, nil
}

// widen is the number of rows a leg fetches to end up with n after the Go path
// filter (t is resolved); without that filter it is n.
func widen(t config.SearchConfig, n int, o Opts) int {
	if o.goPath == nil {
		return n
	}
	return max(n, min(n*t.PathFilterMultiplier, t.PathFilterMax))
}

// keepPath reports whether a file path passes the Go path filter (always true
// without one).
func (o Opts) keepPath(p string) bool { return o.goPath == nil || o.goPath(p) }

// capTo cuts l to n entries.
func capTo[T any](l []T, n int) []T {
	if len(l) > n {
		return l[:n]
	}
	return l
}

// chunkPath is the path of the file a chunk belongs to ("" when it is gone).
func chunkPath(ctx context.Context, db *sql.DB, id int64) (string, error) {
	var p string
	err := db.QueryRowContext(ctx, `SELECT f.path FROM chunks c JOIN files f ON f.id = c.file_id WHERE c.id = ?`, id).Scan(&p)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return p, err
}

// filterChunks keeps the chunk candidates whose file matches the Go path filter.
func filterChunks(ctx context.Context, db *sql.DB, chunks []cand, o Opts) ([]cand, error) {
	if o.goPath == nil {
		return chunks, nil
	}
	out := chunks[:0:0]
	for _, c := range chunks {
		p, err := chunkPath(ctx, db, c.id)
		if err != nil {
			return nil, err
		}
		if p != "" && o.goPath(p) {
			out = append(out, c)
		}
	}
	return out, nil
}

// PathKeep compiles a --path value the way a search reads it (substring, glob or
// "re:") into one function on the path, for commands that filter in Go.
func PathKeep(p string) (func(string) bool, error) {
	m, err := pathMatcher(p)
	if err != nil {
		return nil, err
	}
	if m != nil || p == "" {
		if m == nil {
			return func(string) bool { return true }, nil
		}
		return m, nil
	}
	return func(s string) bool { return strings.Contains(s, p) }, nil
}
