package store

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// dirSnapshot maps every entry under dir (relative path) to its bytes.
func dirSnapshot(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		// SQLite may create -wal and -shm for a plain read-only open
		if strings.HasSuffix(p, "-wal") || strings.HasSuffix(p, "-shm") {
			return nil
		}
		if fi.IsDir() {
			out[rel+"/"] = nil
			return nil
		}
		b, err := os.ReadFile(p)
		out[rel] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameSnapshot(t *testing.T, before, after map[string][]byte) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("entries before %d, after %d", len(before), len(after))
	}
	for k, b := range before {
		a, ok := after[k]
		if !ok || !bytes.Equal(a, b) {
			t.Fatalf("%s changed or vanished", k)
		}
	}
}

func TestOpenReadOnlyChangesNothing(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), ".index")
	p := filepath.Join(dir, "code.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(ctx, "root", "/somewhere"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	before := dirSnapshot(t, dir)

	ro, err := OpenReadOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := ro.Meta(ctx, "root"); v != "/somewhere" {
		t.Fatalf("meta root = %q", v)
	}
	if err := ro.SetMeta(ctx, "root", "x"); err == nil {
		t.Fatal("a write through a read-only store succeeded")
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	sameSnapshot(t, before, dirSnapshot(t, dir))
}

func TestOpenReadOnlyMissingCreatesNothing(t *testing.T) {
	root := t.TempDir()
	if _, err := OpenReadOnly(filepath.Join(root, ".index", "code.db")); err == nil {
		t.Fatal("opened a missing database")
	}
	if _, err := os.Stat(filepath.Join(root, ".index")); err == nil {
		t.Fatal("the directory was created")
	}
}

func TestOpenReadOnlyRejectsOldSchema(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "old.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	// an index from before summaries had a content key
	for _, q := range []string{`DROP TABLE summaries`, `CREATE TABLE summaries (id INTEGER PRIMARY KEY, text TEXT)`} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	before := dirSnapshot(t, dir)
	if _, err := OpenReadOnly(p); err == nil {
		t.Fatal("opened an old schema read-only")
	}
	sameSnapshot(t, before, dirSnapshot(t, dir))
}

func TestOpenReadOnlyNotAnIndex(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.db")
	if err := os.WriteFile(p, []byte("not sqlite at all, just text padding padding padding"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenReadOnly(p); err == nil {
		t.Fatal("opened a text file")
	}
}

func TestOpenReadOnlyWhileWritten(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), ".index", "code.db")
	w, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.SetMeta(ctx, "root", "/live"); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if v, _ := ro.Meta(ctx, "root"); v != "/live" {
		t.Fatalf("meta root = %q (a read-only open must see the writer's committed data)", v)
	}
}

// A database whose -wal is missing or empty opens read-only and returns its rows.
func TestOpenReadOnlyEmptyOrMissingWAL(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "code.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(ctx, "root", "/r"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	for _, name := range []string{"no wal", "empty wal"} {
		os.Remove(p + "-wal")
		os.Remove(p + "-shm")
		if name == "empty wal" {
			if err := os.WriteFile(p+"-wal", nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		ro, err := OpenReadOnly(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if v, _ := ro.Meta(ctx, "root"); v != "/r" {
			t.Fatalf("%s: meta root = %q", name, v)
		}
		ro.Close()
	}
}

// A leftover non-empty -wal without its -shm is no longer refused: SQLite
// creates the -shm and recovers the log.
func TestOpenReadOnlyWALWithoutSHM(t *testing.T) {
	p := filepath.Join(t.TempDir(), "code.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.WriteFile(p+"-wal", []byte("leftover"), 0o644); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(p)
	if err != nil {
		t.Fatalf("a -wal without a -shm should open read-only: %v", err)
	}
	ro.Close()
}

// The owner keeps committing and checkpointing (TRUNCATE rewrites the main
// file) while readers open the database read-only. An immutable open failed
// here with "database disk image is malformed" in about one open in five.
func TestOpenReadOnlyWhileOwnerCheckpoints(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), ".index", "code.db")
	w, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.SetMeta(ctx, "root", "/live"); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	done := make(chan error, 1)
	go func() {
		var werr error
		for i := 0; !stop.Load() && werr == nil; i++ {
			if werr = w.SetMeta(ctx, "k", strings.Repeat("x", 1+i%5000)); werr != nil {
				break
			}
			if _, werr = w.DB().ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); werr != nil {
				break
			}
		}
		done <- werr
	}()
	deadline := time.Now().Add(3 * time.Second)
	opens := 0
	for time.Now().Before(deadline) || opens < 200 {
		ro, err := OpenReadOnly(p)
		if err != nil {
			stop.Store(true)
			<-done
			t.Fatalf("open %d: %v", opens, err)
		}
		if v, err := ro.Meta(ctx, "root"); err != nil || v != "/live" {
			stop.Store(true)
			<-done
			t.Fatalf("open %d: meta root = %q, %v", opens, v, err)
		}
		ro.Close()
		opens++
	}
	stop.Store(true)
	if err := <-done; err != nil {
		t.Fatalf("owner: %v", err)
	}
}

// FTSIntegrity runs on a read-only open and reports a damaged full-text table.
func TestFTSIntegrityReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "i.sqlite")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		if _, err := st.DB().Exec(`INSERT INTO name_fts(rowid, name, qualified_name, path) VALUES (?, ?, ?, ?)`, i+1, fmt.Sprintf("n%d", i), fmt.Sprintf("q%d", i), "p"); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := FTSIntegrity(ctx, ro.DB(), "name_fts"); err != nil {
		t.Fatalf("healthy: %v", err)
	}
	ro.Close()
	st, _ = Open(path)
	if _, err := st.DB().Exec(`DELETE FROM name_fts_docsize WHERE id < 10`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	ro, _ = OpenReadOnly(path)
	defer ro.Close()
	if err := FTSIntegrity(ctx, ro.DB(), "name_fts"); err == nil {
		t.Fatal("damaged index not reported")
	}
}

// A read-only open that meets a schema another process is still creating waits
// for it for a short while instead of failing.
func TestOpenReadOnlyWaitsForASchemaBeingCreated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.sqlite")
	db, err := openDB(path, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	go func() {
		time.Sleep(300 * time.Millisecond)
		if st, err := Open(path); err == nil {
			st.Close()
		}
	}()
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("read-only open during creation: %v", err)
	}
	ro.Close()
}
