// Package store owns the SQLite index: connection setup, schema and the
// vector tables.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

// SchemaVersion is meta.schema_version.
const SchemaVersion = 1

// openDB opens a database/sql handle on the "file:" URI of path with the query
// q. FTS5 is not built into the driver's SQLite, so every connection registers
// it, and the vec0 stub of vec_legacy.go. A handle that can write begins its
// transactions IMMEDIATE: a read-then-write transaction that began DEFERRED
// fails with SQLITE_BUSY_SNAPSHOT (which busy_timeout does not retry) when
// another process commits between its read and its write. Read-only
// transactions (sql.TxOptions{ReadOnly: true}) and mode=ro handles stay
// deferred, so readers never take the write lock.
func openDB(path string, q url.Values) (*sql.DB, error) {
	if q.Get("mode") == "ro" {
		q.Set("_txlock", "deferred")
	} else {
		q.Set("_txlock", "immediate")
	}
	return driver.Open(dsn(path, q), initConn)
}

func initConn(c *sqlite3.Conn) error {
	if err := fts5.Register(c); err != nil {
		return err
	}
	return registerVec0Stub(c)
}

//go:embed schema.sql
var schemaSQL string

// Store wraps the index database handle.
type Store struct {
	db       *sql.DB
	path     string
	readOnly bool
}

// JournalMode is the journal mode every writable connection asks for: WAL on
// every platform.
//
// Windows used a rollback journal while the pinned SQLite driver had WAL
// defects there, then a fork of v0.21.3 fixed them (WAL-index regions mapped
// at aligned, per-region offsets; no timed file locks, which could be granted
// after timing out and never released). Driver v0.38.2 has upstream versions
// of both (aligned per-region mapping, a timed lock that is cancelled and then
// waited for), so no fork is needed.
var JournalMode = journalMode(runtime.GOOS)

func journalMode(goos string) string {
	return "WAL"
}

// dsn builds the "file:" URI for path (percent-encoded, no "//" authority).
func dsn(path string, q url.Values) string {
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()
}

// openRetry is how long Open keeps retrying when another process holds the
// database in a way busy_timeout cannot wait out (a var so tests can shorten it).
var openRetry = 30 * time.Second

// Open opens (creating if needed) the index at path and applies the schema.
//
// Processes opening a new index at once (a hook and a manual run on a fresh
// repo) race on the first writes: switching a new file to WAL while another
// connection does the same, or adding a column another process just added. An
// open that fails with SQLITE_BUSY, which the busy handler does not retry when
// waiting would deadlock, starts over, for up to openRetry.
func Open(path string) (*Store, error) {
	deadline := time.Now().Add(openRetry)
	for {
		st, err := openOnce(path)
		if err == nil || !errors.Is(err, sqlite3.BUSY) || time.Now().After(deadline) {
			return st, err
		}
		time.Sleep(time.Duration(10+rand.Intn(40)) * time.Millisecond)
	}
}

func openOnce(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(30000)")
	q.Add("_pragma", "journal_mode("+JournalMode+")")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(1)")
	db, err := openDB(path, q)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := convertLegacyVec(db, path); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO meta(key, value) VALUES ('schema_version', ?)`, strconv.Itoa(SchemaVersion)); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, path: path}, nil
}

// migrate brings a database created by an older release up to the current
// schema. schema.sql only creates missing tables, so a column added to an
// existing table is added here, when PRAGMA table_info does not list it.
func migrate(db *sql.DB) error {
	hadProvenance, err := hasColumn(db, "edges", "provenance")
	if err != nil {
		return err
	}
	for _, c := range [][3]string{
		{"edges", "reason", "TEXT"},
		{"edges", "provenance", "TEXT NOT NULL DEFAULT 'unknown'"},
		{"edges", "usage", "TEXT"},
		{"symbols", "summary_key", "TEXT"},
		{"chunks", "summary_key", "TEXT"},
		{"files", "body_sha", "TEXT"},
	} {
		if err := addColumn(db, c[0], c[1], c[2]); err != nil {
			return err
		}
	}
	if !hadProvenance {
		// Edges written before provenance existed: the indexer marks every edge a language
		// server found as exact, so the same holds for the ones already stored. The rest stay
		// unknown until their language is indexed again. Runs once, when the column is added.
		if _, err := db.Exec(`UPDATE edges SET provenance = 'exact' WHERE provenance = 'unknown' AND source IN ('lsp', 'lsp+ast')`); err != nil {
			return err
		}
	}
	if err := migrateSummaries(db); err != nil {
		return err
	}
	return summaryIndexes(db)
}

// hasColumn reports whether the table has the column.
func hasColumn(db *sql.DB, table, column string) (bool, error) {
	var n int
	err := db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n)
	return n > 0, err
}

// addColumn runs ALTER TABLE ... ADD COLUMN unless the table already has the column.
func addColumn(db *sql.DB, table, column, typ string) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		if name == column {
			found = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil || found {
		return err
	}
	return alterAddColumn(db, table, column, typ)
}

// alterAddColumn runs the ALTER TABLE. "duplicate column name" is success: another
// process opening the same old database added the column between our check
// and our ALTER.
func alterAddColumn(db *sql.DB, table, column, typ string) error {
	_, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + typ)
	if err != nil && strings.Contains(err.Error(), "duplicate column name") {
		return nil
	}
	return err
}

// Close (WAL mode) folds the WAL into the main file (PRAGMA wal_checkpoint(TRUNCATE)) so
// the database file is complete on its own, then closes the database. A busy
// checkpoint (another process has it open) is not an error.
func (s *Store) Close() error {
	if s.readOnly {
		return s.db.Close()
	}
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return s.db.Close()
}

// Path returns the database file path given to Open.
func (s *Store) Path() string { return s.path }

// DB returns the underlying handle.
func (s *Store) DB() *sql.DB { return s.db }

// Meta returns meta[key] ("" when unset).
func (s *Store) Meta(ctx context.Context, key string) (string, error) {
	var v sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v.String, err
}

// SetMeta sets meta[key].
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// CheckpointForMove prepares the existing database at path to be renamed: it
// folds the WAL into the main file (PRAGMA wal_checkpoint(TRUNCATE)), reads
// meta.root (the repo the index was built for, "" when unset) and closes the
// connection. Nothing is created or migrated: a missing or unreadable database,
// or a checkpoint that is busy because another process has the database open,
// is an error.
func CheckpointForMove(path string) (root string, err error) {
	q := url.Values{}
	q.Add("mode", "rw")
	q.Add("_pragma", "busy_timeout(3000)")
	db, err := openDB(path, q)
	if err != nil {
		return "", err
	}
	defer db.Close()
	var busy, logFrames, done int
	if err := db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &done); err != nil {
		return "", err
	}
	if busy != 0 {
		return "", fmt.Errorf("the database is in use by another process (checkpoint busy)")
	}
	var v sql.NullString
	if err := db.QueryRow(`SELECT value FROM meta WHERE key='root'`).Scan(&v); err != nil && err != sql.ErrNoRows {
		return "", fmt.Errorf("not an index database: %w", err)
	}
	return v.String, nil
}

// OpenReadOnly opens the existing index at path for reading only. It never
// creates the main file or its directory, never applies the schema or a
// migration and never changes the journal mode. A missing file, a file that is
// not an index and a schema that lacks something search reads (an index made by
// an older release, which Open would migrate) are errors, so a caller can skip
// the database.
//
// The open is always a plain read-only one (mode=ro), never immutable: an
// immutable reader takes no locks, so a checkpoint by the repo's own indexer can
// rewrite the main file under it and the read fails as malformed. A plain
// read-only open takes the shared locks and reads through the write-ahead log.
// SQLite may create the -wal and -shm files next to the database, so the
// directory must be writable.
func OpenReadOnly(path string) (*Store, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	// A schema that another process is still creating or changing (the first index
	// run) reads as incomplete or as "schema has changed": open and probe again for
	// a short while before giving up.
	deadline := time.Now().Add(readOnlyRetry)
	for {
		st, err := openReadOnlyOnce(path)
		if err == nil || !errors.Is(err, errNotReadable) || time.Now().After(deadline) {
			return st, err
		}
		time.Sleep(time.Duration(20+rand.Intn(60)) * time.Millisecond)
	}
}

// readOnlyRetry is how long OpenReadOnly keeps probing a schema that is not complete.
var readOnlyRetry = 2 * time.Second

var errNotReadable = errors.New("not readable as a current index")

func openReadOnlyOnce(path string) (*Store, error) {
	q := url.Values{}
	q.Add("mode", "ro")
	q.Add("_pragma", "busy_timeout(2000)")
	q.Add("_pragma", "query_only(1)")
	db, err := openDB(path, q)
	if err != nil {
		return nil, err
	}
	for _, probe := range readProbes {
		rows, err := db.Query(probe)
		if err != nil {
			db.Close()
			return nil, fmt.Errorf("%w: %w", errNotReadable, err)
		}
		rows.Close()
	}
	return &Store{db: db, path: path, readOnly: true}, nil
}

// readProbes are statements that prepare only if the schema has every table,
// column and virtual table that search reads.
var readProbes = []string{
	`SELECT key, value FROM meta LIMIT 0`,
	`SELECT id, path, lang, sha256, mtime, size FROM files LIMIT 0`,
	`SELECT id, file_id, name, qualified_name, kind, start_line, signature, doc, summary_key FROM symbols LIMIT 0`,
	`SELECT id, file_id, target_kind, target_id, summary_key, embedded_at FROM chunks LIMIT 0`,
	`SELECT rowid FROM name_fts WHERE name_fts MATCH 'x' LIMIT 0`,
	`SELECT rowid FROM chunk_fts WHERE chunk_fts MATCH 'x' LIMIT 0`,
	`SELECT rowid FROM summary_fts WHERE summary_fts MATCH 'x' LIMIT 0`,
	`SELECT id, content_key, status, text FROM summaries LIMIT 0`,
}
