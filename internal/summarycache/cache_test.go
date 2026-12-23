package summarycache

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

type warnings struct {
	mu sync.Mutex
	l  []string
}

func (w *warnings) add(s string) { w.mu.Lock(); defer w.mu.Unlock(); w.l = append(w.l, s) }
func (w *warnings) all() string  { w.mu.Lock(); defer w.mu.Unlock(); return strings.Join(w.l, "\n") }

func open(t *testing.T, path string) (*Cache, *warnings) {
	t.Helper()
	w := &warnings{}
	c := New(path, w.add)
	t.Cleanup(c.Close)
	return c, w
}

func row(key, text string) Row {
	return Row{Key: Key{Content: key, Fingerprint: "p|m|p1"}, Kind: "function", Text: text}
}

func get(c *Cache, key string) string {
	return c.Get(ctx, []Key{{key, "p|m|p1"}})[Key{key, "p|m|p1"}]
}

func TestDisabledCacheDoesNothing(t *testing.T) {
	c := New("", func(string) { t.Error("warned") })
	c.Put(ctx, []Row{row("k", "x")})
	if get(c, "k") != "" {
		t.Error("hit")
	}
	c.Close()
}

func TestAFileIsMadeOnlyByAnInsertAndTheFirstTextStays(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "cache.db")
	c, w := open(t, p)
	if get(c, "k") != "" {
		t.Fatal("hit in a missing cache")
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("a lookup created the file")
	}
	if n := c.Put(ctx, []Row{row("k", "first"), row("k", "second")}); n != 1 {
		t.Fatalf("added %d", n)
	}
	c.Put(ctx, []Row{row("k", "third")})
	if got := get(c, "k"); got != "first" {
		t.Fatalf("got %q (%s)", got, w.all())
	}
	if c.Get(ctx, []Key{{"k", "other"}}) != nil && len(c.Get(ctx, []Key{{"k", "other"}})) != 0 {
		t.Error("another fingerprint hit")
	}
	if info := Inspect(ctx, p); info.State != StateOK || info.Rows != 1 {
		t.Errorf("inspect %+v", info)
	}
}

func TestEmptyTextIsNotCached(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cache.db")
	c, _ := open(t, p)
	if n := c.Put(ctx, []Row{row("k", "")}); n != 0 {
		t.Fatalf("added %d", n)
	}
}

func TestDamagedFileIsRenamedAsideAndReplaced(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cache.db")
	if err := os.WriteFile(p, []byte(strings.Repeat("not a database ", 300)), 0o600); err != nil {
		t.Fatal(err)
	}
	c, w := open(t, p)
	if get(c, "k") != "" {
		t.Fatal("hit")
	}
	if n := c.Put(ctx, []Row{row("k", "x")}); n != 1 {
		t.Fatalf("added %d: %s", n, w.all())
	}
	aside, _ := filepath.Glob(p + ".damaged-*")
	if len(aside) == 0 || !strings.Contains(w.all(), "damaged") {
		t.Fatalf("aside %v, warnings %q", aside, w.all())
	}
}

func rawExec(t *testing.T, path string, q ...string) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range q {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
}

func TestANewerSchemaAndAForeignDatabaseAreLeftAlone(t *testing.T) {
	for name, q := range map[string][]string{
		"newer":   {`CREATE TABLE summaries(x)`, `PRAGMA user_version = 99`},
		"foreign": {`CREATE TABLE mine(x)`},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "cache.db")
			rawExec(t, p, q...)
			before, _ := os.ReadFile(p)
			c, w := open(t, p)
			get(c, "k")
			if n := c.Put(ctx, []Row{row("k", "x")}); n != 0 {
				t.Fatalf("added %d", n)
			}
			c.Close()
			after, _ := os.ReadFile(p)
			if string(before) != string(after) {
				t.Error("the file changed")
			}
			if strings.Count(w.all(), "\n") != 0 || w.all() == "" {
				t.Errorf("want one warning, got %q", w.all())
			}
		})
	}
}

func TestABusyWriteWaitsOnceAndReadsStillHit(t *testing.T) {
	old := BusyTimeout
	BusyTimeout = 200 * time.Millisecond
	defer func() { BusyTimeout = old }()
	p := filepath.Join(t.TempDir(), "cache.db")
	c, _ := open(t, p)
	c.Put(ctx, []Row{row("k", "x")})
	h, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(p))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	conn, err := h.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	c2, w := open(t, p)
	if get(c2, "k") != "x" {
		t.Fatal("no hit while a writer holds the lock: " + w.all())
	}
	if c2.Put(ctx, []Row{row("k2", "y")}) != 0 {
		t.Fatal("inserted under a held lock")
	}
	start := time.Now()
	c2.Put(ctx, []Row{row("k3", "z")})
	if time.Since(start) > 100*time.Millisecond {
		t.Error("the second insert waited again")
	}
	if !strings.Contains(w.all(), "summary cache") {
		t.Errorf("warnings %q", w.all())
	}
}

func TestADirectoryInItsPlaceIsIgnored(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cache.db")
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	c, w := open(t, p)
	get(c, "k")
	if c.Put(ctx, []Row{row("k", "x")}) != 0 || w.all() == "" {
		t.Fatal("want a warning and no insert")
	}
}
