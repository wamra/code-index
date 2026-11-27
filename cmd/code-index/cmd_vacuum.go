package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/wamra/code-index/internal/filelock"
)

// cmdVacuum rebuilds the index database to give back free pages. It holds the
// index, embed and summarize locks, so no run writes meanwhile.
func cmdVacuum(args []string, out, errw io.Writer) int {
	fs := newFlags("vacuum", errw)
	if pos, err := parseInterspersed(fs, args); err != nil || len(pos) != 0 {
		return 2
	}
	st, _, err := openExisting(errw)
	if err != nil {
		return fail(errw, "vacuum: %v", err)
	}
	defer st.Close()
	for _, name := range []string{"index.lock", "embed.lock", "summarize.lock"} {
		l, err := filelock.Try(filepath.Join(filepath.Dir(st.Path()), name))
		if err != nil {
			return fail(errw, "vacuum: another code-index run holds %s, retry (%v)", name, err)
		}
		defer l.Release()
	}
	size := func() int64 {
		if fi, err := os.Stat(st.Path()); err == nil {
			return fi.Size()
		}
		return 0
	}
	ctx := context.Background()
	conn, err := st.DB().Conn(ctx) // one connection: VACUUM cannot run inside a transaction
	if err != nil {
		return fail(errw, "vacuum: %v", err)
	}
	defer conn.Close()
	var busy, frames, done int
	if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &done); err != nil || busy != 0 {
		return fail(errw, "vacuum: checkpoint failed (busy=%d): %v", busy, err)
	}
	before := size()
	if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
		return fail(errw, "vacuum: %v", err)
	}
	if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &done); err != nil || busy != 0 {
		return fail(errw, "vacuum: checkpoint failed (busy=%d): %v", busy, err)
	}
	fmt.Fprintf(out, "vacuum: %d -> %d bytes, reclaimed %d\n", before, size(), before-size())
	return 0
}
