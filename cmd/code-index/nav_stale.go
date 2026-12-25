package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"

	"github.com/wamra/code-index/internal/search"
)

// staleAmong is how many of the files at paths changed on disk since they were
// indexed (modified or deleted), each file counted once.
func staleAmong(ctx context.Context, db *sql.DB, root string, paths ...string) int {
	seen := map[string]bool{}
	n := 0
	for _, p := range paths {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		var mtime, size int64
		var sha string
		if db.QueryRowContext(ctx, `SELECT COALESCE(mtime,0), COALESCE(size,0), sha256 FROM files WHERE path = ?`, p).Scan(&mtime, &size, &sha) != nil {
			continue
		}
		if search.Staleness(root, p, mtime, size, sha) != "" {
			n++
		}
	}
	return n
}

// staleNote is the trailing line of a text answer built from files that changed
// since indexing; "" when none did.
func staleNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("note: %d file(s) in this answer changed since indexing; run code-index index\n", n)
}

// printStaleNote writes staleNote(n) to out.
func printStaleNote(out io.Writer, n int) { io.WriteString(out, staleNote(n)) }
