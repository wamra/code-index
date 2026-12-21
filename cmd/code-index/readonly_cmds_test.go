package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/store"
)

// Every command that only reads the index opens it read-only: it writes nothing,
// migrates nothing and creates nothing.
var readCommands = [][]string{
	{"search", "Get-Widget", "--mode", "fts"},
	{"search", "Get-Widget", "--mode", "fts", "--json"},
	{"show", "Get-Widget"},
	{"callers", "Get-Widget"},
	{"callees", "Get-Widget"},
	{"impact", "Get-Widget"},
	{"path", "Get-Widget", "Get-Widget"},
	{"graph", "Get-Widget"},
	{"graph", "Get-Widget", "--level", "package", "--json"},
	{"graph", "Get-Widget", "--tests"},
	{"map"},
	{"chunks", "Get-Widget"},
	{"stats"},
	{"stats", "--brief"},
	{"doctor"},
	{"status", "--json"},
	{"vectors", "--json"},
	{"search", "Get-Widget", "--mode", "fts", "--json", "--explain"},
}

// treeState lists every file under dir with its hash, ignoring SQLite's side
// files (-wal, -shm), which a read-only open may create, and the statistics log
// with its rollup and lock files, which search, show, chunks and the graph
// commands append one line to.
func treeState(t *testing.T, dir string) string {
	t.Helper()
	var lines []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		if strings.HasSuffix(p, "-wal") || strings.HasSuffix(p, "-shm") || strings.HasPrefix(filepath.Base(p), strings.TrimSuffix(metrics.FileName, ".jsonl")) {
			return nil
		}
		if d.IsDir() {
			lines = append(lines, "d "+rel)
			return nil
		}
		b, _ := os.ReadFile(p)
		lines = append(lines, "f "+rel+" "+string(sha256Hex(b)))
		return nil
	})
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func sha256Hex(b []byte) []byte {
	s := sha256.Sum256(b)
	const hex = "0123456789abcdef"
	out := make([]byte, 0, 64)
	for _, c := range s {
		out = append(out, hex[c>>4], hex[c&15])
	}
	return out
}

func TestReadCommandsLeaveTheDatabaseByteIdentical(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	before := treeState(t, filepath.Dir(e.root))
	for _, args := range readCommands {
		code, out, errw := cli(t, args...)
		// doctor may warn (exit 1) about things unrelated to the index; the diff run needs git
		if !readOK(args, code, errw) {
			t.Errorf("%v: exit %d\n%s\n%s", args, code, out, errw)
		}
		if after := treeState(t, filepath.Dir(e.root)); after != before {
			t.Fatalf("%v changed the tree:\nbefore:\n%s\nafter:\n%s", args, before, after)
		}
	}
}

// A read command runs while another process holds a write transaction open, and
// the held transaction is not disturbed.
func TestReadCommandsWorkWhileAWriterHoldsTheDatabase(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	conn, err := st.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key, value) VALUES ('held', '1')`); err != nil {
		t.Fatal(err)
	}
	for _, args := range readCommands {
		if args[0] == "doctor" || isDiffRun(args) {
			continue
		}
		code, out, errw := cli(t, args...)
		if !readOK(args, code, errw) {
			t.Errorf("%v with a writer holding the database: exit %d\n%s\n%s", args, code, out, errw)
		}
	}
	if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatalf("the writer's transaction was disturbed: %v", err)
	}
}

// With no index at all, a read command says so and creates nothing: no
// database, no directory, no lock file.
func TestReadCommandsWithoutAnIndexCreateNothing(t *testing.T) {
	e := setup(t, "")
	before := treeState(t, filepath.Dir(e.root))
	for _, args := range append([][]string{{"impact", "--diff"}}, readCommands...) {
		if args[0] == "doctor" {
			continue
		}
		var out, errw bytes.Buffer
		code := run(args, &out, &errw)
		if code != 1 || !strings.Contains(errw.String(), "no index for") || !strings.Contains(errw.String(), "run `code-index index`") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errw.String())
		}
		if after := treeState(t, filepath.Dir(e.root)); after != before {
			t.Fatalf("%v created something:\nbefore:\n%s\nafter:\n%s", args, before, after)
		}
	}
	code, out, _ := cli(t, "doctor")
	if code != 1 || !strings.Contains(out, "no index for") {
		t.Errorf("doctor: %d\n%s", code, out)
	}
	if after := treeState(t, filepath.Dir(e.root)); after != before {
		t.Fatalf("doctor created something:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// An index on an older schema (as after a plugin update, before any index run)
// is an error that names `code-index index` for every read command: no
// migration, no partial results, the file untouched. `index` then upgrades it.
func TestReadCommandsOnAnOlderSchemaSayRunIndex(t *testing.T) {
	fixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "store", "testdata", "schema-v1.sql"))
	if err != nil {
		t.Fatal(err)
	}
	e := setup(t, "")
	old, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(e.dbPath), 0o700)
	st, err := store.Open(e.dbPath) // a current index, then made old
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	os.Remove(e.dbPath)
	os.Remove(e.dbPath + "-wal")
	os.Remove(e.dbPath + "-shm")
	mk, err := openRawForTest(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mk.Exec(string(old)); err != nil {
		t.Fatal(err)
	}
	mk.Close()
	before := treeState(t, filepath.Dir(e.root))
	graphSeen := false
	for _, args := range readCommands {
		if args[0] == "doctor" {
			continue
		}
		// every refusal waits out the open's 2 s busy timeout: one graph form is
		// enough, they all fail at the same open
		if args[0] == "graph" {
			if graphSeen {
				continue
			}
			graphSeen = true
		}
		var out, errw bytes.Buffer
		code := run(args, &out, &errw)
		if code != 1 || !strings.Contains(errw.String(), "run `code-index index`") || !strings.Contains(errw.String(), "cannot read the index") || out.Len() != 0 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out.String(), errw.String())
		}
		if after := treeState(t, filepath.Dir(e.root)); after != before {
			t.Fatalf("%v changed the tree:\nbefore:\n%s\nafter:\n%s", args, before, after)
		}
	}
	if code, out, _ := cli(t, "doctor"); code != 1 || !strings.Contains(out, "run `code-index index`") {
		t.Errorf("doctor: %d\n%s", code, out)
	}
	// the writer upgrades it, and the readers then work
	mustOK(t, "index", e.root, "--quiet")
	if out := mustOK(t, "search", "Get-Widget", "--mode", "fts"); !strings.Contains(out, "Get-Widget") {
		t.Errorf("search after the index run:\n%s", out)
	}
}

// readOK reports whether a read command's outcome is a result: exit 0, or the
// answer "no call path" of path, or the git-dependent impact --diff, or doctor
// (whose exit code reflects unrelated checks).
func readOK(args []string, code int, errw string) bool {
	switch {
	case code == 0:
		return true
	case args[0] == "path":
		return strings.Contains(errw, "no call path")
	case args[0] == "doctor", len(args) > 1 && args[0] == "impact" && args[1] == "--diff":
		return true
	}
	return false
}

func isDiffRun(args []string) bool {
	return len(args) > 1 && args[0] == "impact" && args[1] == "--diff"
}
