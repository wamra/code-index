// Package summarycache is the machine-wide cache of summaries: one SQLite file
// shared by every indexed folder, keyed by the content key of what a summary
// describes and the fingerprint of the summarizer that wrote it.
//
// Nothing here can fail a run. A cache that is busy, broken, missing or made
// by a newer release is reported through the warn function and otherwise acts
// as empty. There is no claim or lease: two processes that miss the same key
// both call their model, and the row written first is kept.
package summarycache

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"

	"github.com/wamra/code-index/internal/filelock"
)

// SchemaVersion is PRAGMA user_version of a cache file.
const SchemaVersion = 1

// BusyTimeout is how long one statement waits for another process's lock. A
// var so tests can shorten it.
var BusyTimeout = 5 * time.Second

// BeforeInsert and BeforeCommit are test hooks: they run before an insert
// takes the write lock, and inside its transaction just before COMMIT.
var BeforeInsert, BeforeCommit func()

// Key identifies a cache row.
type Key struct{ Content, Fingerprint string }

// Row is one cached summary.
type Row struct {
	Key
	Kind      string
	Text      string
	UpdatedAt string // RFC 3339; empty means now
}

// Cache is a handle on the cache file, opened on first use. A nil Cache, or
// one with an empty path, is a disabled cache. It is not for concurrent use.
type Cache struct {
	path      string
	warn      func(string)
	db        *sql.DB
	off       bool // unusable for the rest of this run
	noWrite   bool // an insert failed: no more inserts in this run
	recovered bool // a damaged file was already replaced once
}

// New returns the cache at path ("" = disabled). Nothing is opened yet.
func New(path string, warn func(string)) *Cache {
	if warn == nil {
		warn = func(string) {}
	}
	return &Cache{path: path, warn: warn}
}

// Enabled reports whether the cache is configured.
func (c *Cache) Enabled() bool { return c != nil && c.path != "" }

// Path is the cache file ("" when disabled).
func (c *Cache) Path() string {
	if c == nil {
		return ""
	}
	return c.path
}

// Close closes the handle. The cache can be used again afterwards.
func (c *Cache) Close() {
	if c != nil && c.db != nil {
		_ = c.db.Close()
		c.db = nil
	}
}

func (c *Cache) warnf(format string, a ...any) {
	c.warn(fmt.Sprintf("summary cache %s: ", c.path) + fmt.Sprintf(format, a...))
}

func (c *Cache) disable(format string, a ...any) {
	c.Close()
	c.off = true
	c.warnf(format, a...)
}

var (
	errNewer   = errors.New("made by a newer release")
	errForeign = errors.New("holds other tables, so it is not a summary cache")
)

func damaged(err error) bool {
	return errors.Is(err, sqlite3.CORRUPT) || errors.Is(err, sqlite3.NOTADB)
}

// ready opens the cache when it is not open. With create false a missing file
// is left missing.
func (c *Cache) ready(ctx context.Context, create bool) bool {
	if !c.Enabled() || c.off {
		return false
	}
	if c.db != nil {
		return true
	}
	fi, err := os.Stat(c.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !create {
			return false
		}
		if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
			c.disable("not used: %v", err)
			return false
		}
	case err != nil:
		c.disable("not used: %v", err)
		return false
	case !fi.Mode().IsRegular():
		c.disable("not used: it is not a regular file")
		return false
	}
	db, err := openRetry(ctx, c.path)
	if err != nil {
		if damaged(err) {
			return c.recover(ctx)
		}
		c.disable("not used: %v", err)
		return false
	}
	c.db = db
	return true
}

func openRetry(ctx context.Context, path string) (*sql.DB, error) {
	deadline := time.Now().Add(BusyTimeout)
	for {
		db, err := openOnce(ctx, path)
		// switching a new file to WAL while another process does the same
		// fails with SQLITE_BUSY that the busy handler does not retry
		if err == nil || !errors.Is(err, sqlite3.BUSY) || time.Now().After(deadline) {
			return db, err
		}
		time.Sleep(time.Duration(10+rand.Intn(40)) * time.Millisecond)
	}
}

func dsn(path string, q url.Values) string {
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()
}

func openOnce(ctx context.Context, path string) (*sql.DB, error) {
	q := url.Values{}
	q.Set("_txlock", "immediate")
	q.Add("_pragma", "busy_timeout("+strconv.FormatInt(BusyTimeout.Milliseconds(), 10)+")")
	q.Add("_pragma", "synchronous(NORMAL)")
	db, err := driver.Open(dsn(path, q))
	if err != nil {
		return nil, err
	}
	if err := setup(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// version returns the schema version of an existing cache, 0 for an empty
// database, or why the file must be left alone.
func version(ctx context.Context, q queryer) (int, error) {
	var v int
	if err := q.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return 0, err
	}
	switch {
	case v > SchemaVersion:
		return v, errNewer
	case v == 0:
		var n int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
			return 0, err
		}
		if n > 0 {
			return 0, errForeign
		}
	}
	return v, nil
}

// setup checks the version before it writes anything, so a file that is not
// this release's to write is not changed.
func setup(ctx context.Context, db *sql.DB) error {
	v, err := version(ctx, db)
	if err != nil {
		// a creator that committed between the two reads looks foreign once
		if errors.Is(err, errForeign) {
			v, err = version(ctx, db)
		}
		if err != nil {
			return err
		}
	}
	var mode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		return err
	}
	if v == SchemaVersion {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if v, err = version(ctx, tx); err != nil || v == SchemaVersion {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE summaries(
		content_key TEXT NOT NULL, fingerprint TEXT NOT NULL, kind TEXT NOT NULL,
		text TEXT NOT NULL, updated_at TEXT NOT NULL,
		PRIMARY KEY (content_key, fingerprint)) WITHOUT ROWID`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = `+strconv.Itoa(SchemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// recover renames a damaged file aside and starts a new one. Only one process
// at a time does that, and it looks again under the lock, so that the new file
// another process just made is not renamed too.
func (c *Cache) recover(ctx context.Context) bool {
	c.Close()
	if c.recovered {
		c.disable("damaged again; not used")
		return false
	}
	c.recovered = true
	lock, err := filelock.Try(c.path + ".lock")
	for deadline := time.Now().Add(BusyTimeout); errors.Is(err, filelock.ErrLocked) && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		lock, err = filelock.Try(c.path + ".lock")
	}
	if err != nil {
		c.disable("damaged; not used: %v", err)
		return false
	}
	defer lock.Release()
	if cause := check(ctx, c.path); damaged(cause) {
		aside := c.path + ".damaged-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if err := os.Rename(c.path, aside); err != nil {
			c.disable("damaged; not used: %v", err)
			return false
		}
		for _, s := range []string{"-wal", "-shm"} {
			if err := os.Rename(c.path+s, aside+s); err != nil && !errors.Is(err, fs.ErrNotExist) {
				c.disable("damaged; not used: %v", err)
				return false
			}
		}
		c.warnf("damaged (%v); renamed to %s and started a new one", cause, filepath.Base(aside))
	}
	db, err := openRetry(ctx, c.path)
	if err != nil {
		c.disable("not used: %v", err)
		return false
	}
	c.db = db
	return true
}

// check opens the file and verifies every page of it.
func check(ctx context.Context, path string) error {
	db, err := openRetry(ctx, path)
	if err != nil {
		return err
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&res); err != nil {
		return err
	}
	if !strings.EqualFold(res, "ok") {
		return fmt.Errorf("%w: %s", sqlite3.CORRUPT, res)
	}
	return nil
}

const lookupBatch = 400

// Get returns the cached texts of the keys that have one.
func (c *Cache) Get(ctx context.Context, keys []Key) map[Key]string {
	out := map[Key]string{}
	if len(keys) == 0 || !c.ready(ctx, false) {
		return out
	}
	err := c.get(ctx, keys, out)
	if damaged(err) && c.recover(ctx) {
		err = c.get(ctx, keys, out)
	}
	if err != nil && c.db != nil {
		c.warnf("lookup failed: %v", err)
	}
	return out
}

func (c *Cache) get(ctx context.Context, keys []Key, out map[Key]string) error {
	byFP := map[string][]string{}
	for _, k := range keys {
		byFP[k.Fingerprint] = append(byFP[k.Fingerprint], k.Content)
	}
	for fp, contents := range byFP {
		for len(contents) > 0 {
			n := min(len(contents), lookupBatch)
			args := []any{fp}
			for _, k := range contents[:n] {
				args = append(args, k)
			}
			contents = contents[n:]
			rows, err := c.db.QueryContext(ctx, `SELECT content_key, text FROM summaries WHERE fingerprint = ? AND content_key IN (?`+
				strings.Repeat(",?", n-1)+`)`, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var k, text string
				if err := rows.Scan(&k, &text); err != nil {
					rows.Close()
					return err
				}
				if text != "" {
					out[Key{k, fp}] = text
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
	}
	return nil
}

const insertBatch = 200

// Put inserts the rows whose key the cache does not hold yet and returns how
// many it added. A row with no text is never stored. After an insert that
// fails (another process holds the lock for too long, a full or read-only
// disk) this handle inserts nothing more; a later run copies what is missing.
func (c *Cache) Put(ctx context.Context, rows []Row) int {
	ctx = context.WithoutCancel(ctx)
	var keep []Row
	var keys []Key
	for _, r := range rows {
		if r.Text != "" {
			keep = append(keep, r)
			keys = append(keys, r.Key)
		}
	}
	if len(keep) == 0 || !c.Enabled() || c.off || c.noWrite {
		return 0
	}
	// read first: with nothing to add, the write lock is never asked for
	have := c.Get(ctx, keys)
	var missing []Row
	for _, r := range keep {
		if _, ok := have[r.Key]; !ok {
			missing = append(missing, r)
		}
	}
	if len(missing) == 0 || !c.ready(ctx, true) {
		return 0
	}
	added := 0
	for len(missing) > 0 {
		n := min(len(missing), insertBatch)
		a, err := c.insert(ctx, missing[:n])
		if damaged(err) && c.recover(ctx) {
			a, err = c.insert(ctx, missing[:n])
		}
		if err != nil {
			c.noWrite = true
			if c.db != nil {
				c.warnf("not written in this run: %v", err)
			}
			break
		}
		added += a
		missing = missing[n:]
	}
	return added
}

func (c *Cache) insert(ctx context.Context, rows []Row) (int, error) {
	if BeforeInsert != nil {
		BeforeInsert()
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	added := int64(0)
	for _, r := range rows {
		at := r.UpdatedAt
		if at == "" {
			at = time.Now().UTC().Format(time.RFC3339)
		}
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO summaries(content_key, fingerprint, kind, text, updated_at) VALUES (?,?,?,?,?)`,
			r.Content, r.Fingerprint, r.Kind, r.Text, at)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		added += n
	}
	if BeforeCommit != nil {
		BeforeCommit()
	}
	return int(added), tx.Commit()
}

// States of a cache file, for status and doctor.
const (
	StateOff        = "off"
	StateMissing    = "missing" // not created yet
	StateOK         = "ok"
	StateNewer      = "newer" // made by a newer release: not used
	StateUnreadable = "unreadable"
)

// Info describes a cache file.
type Info struct {
	Path  string
	State string
	Rows  int64
	Err   string
}

// Inspect looks at the cache at path ("" = off) without creating, changing or
// renaming anything.
func Inspect(ctx context.Context, path string) Info {
	in := Info{Path: path, State: StateOff}
	if path == "" {
		return in
	}
	bad := func(err error) Info {
		in.State, in.Err = StateUnreadable, err.Error()
		if errors.Is(err, errNewer) {
			in.State = StateNewer
		}
		return in
	}
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		in.State = StateMissing
		return in
	case err != nil:
		return bad(err)
	case !fi.Mode().IsRegular():
		return bad(errors.New("not a regular file"))
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(2000)")
	q.Add("_pragma", "query_only(1)")
	db, err := driver.Open(dsn(path, q))
	if err != nil {
		return bad(err)
	}
	defer db.Close()
	v, err := version(ctx, db)
	if err != nil {
		return bad(err)
	}
	if v == SchemaVersion {
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM summaries`).Scan(&in.Rows); err != nil {
			return bad(err)
		}
	}
	in.State = StateOK
	return in
}
