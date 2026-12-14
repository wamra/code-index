package store

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Reusable steps of the store tests: each sets up or checks one named state,
// so that the matrices and the plain tests share their set-up.

// Index states that givenIndexFile can build.
const (
	stateAbsent    = "absent"     // no file, no directory
	stateEmpty     = "empty-file" // a zero-byte file
	statePopulated = "populated"  // a current index with a meta row
	statePartial   = "schema-being-created"
	stateOld       = "old-schema" // an index from before summaries had a content key
	stateForeign   = "not-sqlite" // a file that is no database
)

// markerKey and markerValue are the meta row a populated or old index holds.
const markerKey, markerValue = "root", "/the/repo"

// givenIndexFile puts an index file in the named state under a new directory
// and returns the directory that would hold it and the database path. For
// stateAbsent the directory does not exist either.
func givenIndexFile(t *testing.T, state string) (dir, path string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), ".index")
	path = filepath.Join(dir, "code.db")
	if state == stateAbsent {
		return dir, path
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	switch state {
	case stateEmpty:
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	case stateForeign:
		if err := os.WriteFile(path, []byte("just text, long enough to be read as a page header: padding padding padding padding padding padding"), 0o644); err != nil {
			t.Fatal(err)
		}
	case statePartial:
		// what a reader meets while another process creates the schema: the first table only
		db, err := openDB(path, url.Values{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT)`); err != nil {
			t.Fatal(err)
		}
		db.Close()
	case statePopulated, stateOld:
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetMeta(context.Background(), markerKey, markerValue); err != nil {
			t.Fatal(err)
		}
		if state == stateOld {
			for _, q := range []string{`DROP TABLE summaries`, `CREATE TABLE summaries (id INTEGER PRIMARY KEY, text TEXT)`} {
				if _, err := st.DB().Exec(q); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown index state %q", state)
	}
	return dir, path
}

// givenShortReadOnlyRetry makes OpenReadOnly give up on an incomplete schema
// quickly for the rest of the test.
func givenShortReadOnlyRetry(t *testing.T) {
	t.Helper()
	old := readOnlyRetry
	readOnlyRetry = 30 * time.Millisecond
	t.Cleanup(func() { readOnlyRetry = old })
}

// givenFile inserts a files row.
func givenFile(t *testing.T, db *sql.DB, id int64, path, status string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO files(id, path, lang, sha256, status) VALUES (?,?,'bash','filesha',?)`, id, path, status); err != nil {
		t.Fatal(err)
	}
}

// givenChunk inserts a pending chunk of the file itself with the text hash sha.
func givenChunk(t *testing.T, db *sql.DB, id, fileID int64, sha string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO chunks(id, target_kind, target_id, file_id, text, text_sha256) VALUES (?, 'file', ?, ?, 'text', ?)`, id, fileID, fileID, sha); err != nil {
		t.Fatal(err)
	}
}

// givenEmbedded marks a chunk embedded with fingerprint fp at time at and
// stores its vector.
func givenEmbedded(t *testing.T, db *sql.DB, chunkID int64, fp, at string, vec []float32) {
	t.Helper()
	if _, err := db.Exec(`UPDATE chunks SET embedded_at=?, embed_fingerprint=? WHERE id=?`, at, fp, chunkID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?,?,'file','bash')`, chunkID, vecBytes(vec)); err != nil {
		t.Fatal(err)
	}
}

// givenVectors creates the vector tables at dims and records the embedder fingerprint.
func givenVectors(t *testing.T, st *Store, dims int, fp string) {
	t.Helper()
	ctx := context.Background()
	if err := st.EnsureVec(ctx, dims); err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(ctx, "embed_fingerprint", fp); err != nil {
		t.Fatal(err)
	}
}

// thenCount checks the single number a query returns.
func thenCount(t *testing.T, st *Store, want int, what, q string, args ...any) {
	t.Helper()
	if got := scalar(t, st, q, args...); got != want {
		t.Errorf("%s = %d, want %d", what, got, want)
	}
}

// thenIsCurrentIndex checks that the file at path now reads as a complete,
// current index holding meta[key] = want ("" for unset).
func thenIsCurrentIndex(t *testing.T, path, key, want string) {
	t.Helper()
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("the file is not a current index: %v", err)
	}
	defer ro.Close()
	if v, err := ro.Meta(context.Background(), "schema_version"); err != nil || v != "1" {
		t.Errorf("schema_version = %q, %v", v, err)
	}
	if v, err := ro.Meta(context.Background(), key); err != nil || v != want {
		t.Errorf("meta %s = %q, %v; want %q", key, v, err, want)
	}
}
