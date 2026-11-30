// Package store owns the SQLite index: connection setup, schema and the
// sqlite-vec table.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	_ "github.com/asg017/sqlite-vec-go-bindings/ncruces"
	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

// SchemaVersion is meta.schema_version.
const SchemaVersion = 1

// The sqlite-vec wasm build uses atomics, which wazero gates behind the
// threads feature flag. Must be set before the first connection is opened.
func init() { sqlite3.RuntimeConfig = baseConfig() }

func baseConfig() wazero.RuntimeConfig {
	return wazero.NewRuntimeConfig().
		WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesThreads)
}

var cacheOnce sync.Once

// setupCompilationCache points the wazero runtime at an on-disk compilation
// cache in the user cache dir (<cache>/code-index/wazero), never inside a repo,
// so the sqlite wasm is compiled once, not on every process start. Failures
// are non-fatal.
func setupCompilationCache() {
	cacheOnce.Do(func() {
		base, err := os.UserCacheDir()
		if err != nil {
			return
		}
		dir := filepath.Join(base, "code-index", "wazero")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "code-index: compilation cache disabled: %v\n", err)
			return
		}
		cache, err := wazero.NewCompilationCacheWithDir(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "code-index: compilation cache disabled: %v\n", err)
			return
		}
		sqlite3.RuntimeConfig = baseConfig().WithCompilationCache(cache)
	})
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
// Windows used a rollback journal while the pinned SQLite driver had three
// WAL defects there. go.mod now replaces the driver with a fork
// of the same version that fixes them (github.com/wamra/go-sqlite3, branch
// wamra/v0.21.3-windows-wal).
var JournalMode = journalMode(runtime.GOOS)

func journalMode(goos string) string {
	return "WAL"
}

// dsn builds the "file:" URI for path (percent-encoded, no "//" authority).
func dsn(path string, q url.Values) string {
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()
}

// Open opens (creating if needed) the index at path and applies the schema.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	setupCompilationCache()
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(30000)")
	q.Add("_pragma", "journal_mode("+JournalMode+")")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(1)")
	db, err := sql.Open("sqlite3", dsn(path, q))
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
	setupCompilationCache()
	q := url.Values{}
	q.Add("mode", "rw")
	q.Add("_pragma", "busy_timeout(3000)")
	db, err := sql.Open("sqlite3", dsn(path, q))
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
// creates the file or its directory, never applies the schema or a migration
// and never changes the journal mode. A missing file, a file that is not an
// index and a schema that lacks something search reads (an index made by an
// older release, which Open would migrate) are errors, so a caller can skip
// the database.
func OpenReadOnly(path string) (*Store, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	setupCompilationCache()
	mode, err := readOnlyMode(path)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Add("mode", "ro")
	if mode == "immutable" {
		q.Add("immutable", "1")
	}
	q.Add("_pragma", "busy_timeout(2000)")
	q.Add("_pragma", "query_only(1)")
	db, err := sql.Open("sqlite3", dsn(path, q))
	if err != nil {
		return nil, err
	}
	for _, probe := range readProbes {
		rows, err := db.Query(probe)
		if err != nil {
			db.Close()
			return nil, fmt.Errorf("not readable as a current index: %w", err)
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

// readOnlyMode decides how a database can be opened without creating a file.
// SQLite creates the -shm and -wal files when a reader opens a write-ahead-log
// database that has none, so:
//
//   - no -wal, or an empty one: everything is in the main file, so it is opened
//     "immutable" (no locks, no side files; a leftover -shm is not looked at);
//   - a non-empty -wal and its -shm: a writer (or a crashed one) left them, and a
//     plain read-only open uses them and creates nothing;
//   - a non-empty -wal without -shm would make SQLite create one, which is refused.
func readOnlyMode(path string) (string, error) {
	wal, shm := path+"-wal", path+"-shm"
	wfi, werr := os.Stat(wal)
	if werr != nil || wfi.Size() == 0 {
		return "immutable", nil
	}
	if _, err := os.Stat(shm); err == nil {
		return "ro", nil
	}
	return "", fmt.Errorf("it has a write-ahead log without its shared-memory file (%s, %s); open it once with code-index in its repo", filepath.Base(wal), filepath.Base(shm))
}
