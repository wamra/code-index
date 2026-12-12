package main

import (
	"compress/gzip"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/ncruces/go-sqlite3/driver"
)

// An index of v3.1.1 whose vec0 shadow tables are damaged cannot be converted.
// Writing commands then fail with the exact recovery, commands that only read
// still work on it (full-text search), and the recovery works.
func TestUnconvertibleLegacyIndexRecovery(t *testing.T) {
	fixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "store", "testdata", "legacy-vec0-multi.db.gz"))
	if err != nil {
		t.Fatal(err)
	}
	e := setupOpts(t, "", "")
	in, err := os.Open(fixture)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(in)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(e.dbPath), 0o700)
	out, err := os.Create(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, zr); err != nil {
		t.Fatal(err)
	}
	out.Close()
	in.Close()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(e.dbPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE chunk_vec_rowids SET chunk_id = NULL WHERE rowid = 3`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// writing commands fail and say what to do
	code, _, errw := cli(t, "index", "--quiet")
	if code == 0 || !strings.Contains(errw, "code-index index --embed") || !strings.Contains(errw, e.dbPath) {
		t.Fatalf("index: %d %q", code, errw)
	}
	// reading commands go on, with a note
	code, _, errw = cli(t, "search", "anything", "--mode", "fts")
	if code != 0 || !strings.Contains(errw, "reading the index as it is") {
		t.Fatalf("search --mode fts: %d %q", code, errw)
	}
	if code, _, _ := cli(t, "stats"); code != 0 {
		t.Fatalf("stats: %d", code)
	}
	// the advice: delete the files, index again
	for _, p := range []string{e.dbPath, e.dbPath + "-wal", e.dbPath + "-shm"} {
		os.Remove(p)
	}
	mustOK(t, "index", "--quiet")
	if out := mustOK(t, "search", "Get-Widget", "--mode", "fts"); !strings.Contains(out, "Get-Widget") {
		t.Fatalf("search after the rebuild: %s", out)
	}
}
