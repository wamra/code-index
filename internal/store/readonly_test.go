package store

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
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
	dir := filepath.Join(t.TempDir(), ".index")
	p := filepath.Join(dir, "code.db")
	w, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.SetMeta(ctx, "root", "/live"); err != nil {
		t.Fatal(err)
	}
	names := func() []string {
		es, _ := os.ReadDir(dir)
		var n []string
		for _, e := range es {
			n = append(n, e.Name())
		}
		return n
	}
	before := names()
	ro, err := OpenReadOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := ro.Meta(ctx, "root"); v != "/live" {
		t.Fatalf("meta root = %q (a read-only open must see the writer's committed data)", v)
	}
	ro.Close()
	after := names()
	if len(before) != len(after) {
		t.Fatalf("files before %v, after %v", before, after)
	}
}

func TestOpenReadOnlyIncompleteWAL(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "code.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.WriteFile(p+"-wal", []byte("leftover"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := dirSnapshot(t, dir)
	if _, err := OpenReadOnly(p); err == nil {
		t.Fatal("opened a database with a -wal but no -shm")
	}
	sameSnapshot(t, before, dirSnapshot(t, dir))
}
