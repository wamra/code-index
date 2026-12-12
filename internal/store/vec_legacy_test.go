package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/filelock"
)

// The fixtures are indexes written by code-index v3.1.1 (sqlite-vec vec0
// tables), made by testdata/mkvec0:
//
//	legacy-vec0-small.db.gz: a real index of a few files embedded with
//	  embeddinggemma (768 dimensions): 19 chunks of which 3 had their vector
//	  deleted (dead slots, chunks pending again), 6 summaries with vectors.
//	legacy-vec0-multi.db.gz: 4 dimensions, 2,300 chunk vectors of which every
//	  5th was deleted and 40 came back (three vec0 chunks, kind and lang values
//	  above and below the 12-byte limit) and 1,100 summary vectors of which
//	  every 7th was deleted.
//
// The digests and KNN answers below were printed by that release through the
// vec0 module (mkvec0 prints them): digest = sha256 over the lines
// "rowid sha256(embedding) kind lang\n", sorted.
type legacyFixture struct {
	file                          string
	chunkRows, summaryRows        int
	chunkDigest, summaryDigest    string
	dims                          int
	knnAll, knnKind, knnLang, knn string // "id:distance ..." as vec0 returned them
	kind, lang                    string
	query                         func() []float32
}

var legacySmall = legacyFixture{
	file: "legacy-vec0-small.db.gz", dims: 768,
	chunkRows: 16, chunkDigest: "4ca8b00303c87363099752fd712dddb352be8c1e7226acc9d69f83edb669f22f",
	summaryRows: 6, summaryDigest: "c2b3dd3f7fce629a1b1cac9b168149bf400ad406e1470cc573b8c75000e769f2",
	knnAll:  "17:1.3942598104476929 14:1.3943507671356201 10:1.404099702835083 19:1.4062913656234741 16:1.4079121351242065 18:1.4154664278030396 15:1.415508508682251 13:1.4168440103530884 9:1.4206112623214722 7:1.421807050704956",
	knnKind: "17:1.3942598104476929 14:1.3943507671356201 10:1.404099702835083 18:1.4154664278030396 15:1.415508508682251 6:1.42279851436615 5:1.4256964921951294 1:1.4338458776474 2:1.436743140220642",
	knnLang: "17:1.3942598104476929 14:1.3943507671356201 10:1.404099702835083 19:1.4062913656234741 16:1.4079121351242065 18:1.4154664278030396 15:1.415508508682251 13:1.4168440103530884 9:1.4206112623214722 11:1.4350554943084717",
	knn:     "2:1.0616629123687744 6:1.137054681777954 5:1.137054681777954 4:1.137054681777954 3:1.137054681777954 1:1.137054681777954",
	kind:    "function", lang: "go",
	query: func() []float32 { return embedtest.Vector("acquire the lock then release it", 768) },
}

var legacyMulti = legacyFixture{
	file: "legacy-vec0-multi.db.gz", dims: 4,
	chunkRows: 1880, chunkDigest: "b6b14472d629db5c21008d173005c170cb6be18ebea67f52dbcdc750d219e84a",
	summaryRows: 943, summaryDigest: "df8bdd6ea0faae72825003cf60eb60558fc9237ee0c3b13afa692453b7dace09",
	knnAll:  "1994:0.3485182225704193 27:0.4134136736392975 1219:0.4188845157623291 1474:0.4362576901912689 691:0.4476928412914276 702:0.5170339941978455 1767:0.52297443151474 1184:0.5486828684806824 847:0.5500890016555786 1339:0.5692687034606934",
	knnKind: "1623:0.6996315717697144 2118:0.7677667140960693 1478:0.7725771069526672 1188:0.8222873210906982 2158:0.8828763365745544 288:0.8850409388542175 1543:0.8879185318946838 293:0.9340689778327942 778:0.9412092566490173 1428:0.9658451080322266",
	knnLang: "1184:0.5486828684806824 1736:0.6480228304862976 1572:0.6632651090621948 100:0.6758853793144226 1316:0.699601948261261 1232:0.7354267835617065 1004:0.7833648920059204 1188:0.8222873210906982 288:0.8850409388542175 992:0.9189516305923462",
	knn:     "706:0.4278080463409424 138:0.4885415732860565 505:0.5132366418838501 845:0.5156600475311279 412:0.5289242267608643 1029:0.5317836999893188 323:0.6548471450805664 1078:0.6571295857429504 537:0.7388876080513 586:0.7455635666847229",
	kind:    "typeparameter", lang: "go",
	query: func() []float32 {
		r := rand.New(rand.NewSource(99))
		q := make([]float32, 4)
		for i := range q {
			q[i] = float32(r.NormFloat64())
		}
		return q
	},
}

func (f legacyFixture) unpack(t testing.TB) string {
	t.Helper()
	in, err := os.Open(filepath.Join("testdata", f.file))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "code.db")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, zr); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func rowsDigest(t testing.TB, q Querier, table string) (int, string) {
	t.Helper()
	var lines []string
	err := ScanVectors(context.Background(), q, table, VecFilter{Meta: true}, func(r *VecRow) error {
		s := sha256.Sum256(r.Embedding)
		lines = append(lines, fmt.Sprintf("%d %s %s %s\n", r.ID, hex.EncodeToString(s[:]), r.Kind, r.Lang))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	h := sha256.New()
	h.Write([]byte(strings.Join(lines, "")))
	return len(lines), hex.EncodeToString(h.Sum(nil))
}

// checkRows compares the rows of both vector tables with what v3.1.1 returned.
func (f legacyFixture) checkRows(t testing.TB, q Querier) {
	t.Helper()
	if n, d := rowsDigest(t, q, ChunkVecTable); n != f.chunkRows || d != f.chunkDigest {
		t.Fatalf("chunk_vec: %d rows digest %s, want %d %s", n, d, f.chunkRows, f.chunkDigest)
	}
	if n, d := rowsDigest(t, q, SummaryVecTable); n != f.summaryRows || d != f.summaryDigest {
		t.Fatalf("summary_vec: %d rows digest %s, want %d %s", n, d, f.summaryRows, f.summaryDigest)
	}
}

// checkNearest compares Nearest with the KNN answers of v3.1.1: the same ids
// in the same order (ties included) and the same distances.
func (f legacyFixture) checkNearest(t testing.TB, db *sql.DB) {
	t.Helper()
	q := f.query()
	for _, c := range []struct {
		name, want, table string
		filter            VecFilter
	}{
		{"all", f.knnAll, ChunkVecTable, VecFilter{}},
		{"kind", f.knnKind, ChunkVecTable, VecFilter{Kind: MetaText(f.kind)}},
		{"lang", f.knnLang, ChunkVecTable, VecFilter{Lang: MetaText(f.lang)}},
		{"summaries", f.knn, SummaryVecTable, VecFilter{}},
	} {
		got, err := Nearest(context.Background(), db, c.table, q, 10, c.filter)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		want := strings.Fields(c.want)
		if len(got) != len(want) {
			t.Fatalf("%s: %d neighbours, want %d", c.name, len(got), len(want))
		}
		for i, w := range want {
			id, dist, _ := strings.Cut(w, ":")
			wid, _ := strconv.ParseInt(id, 10, 64)
			wd, _ := strconv.ParseFloat(dist, 64)
			if got[i].ID != wid || math.Abs(got[i].Distance-wd) > 1e-6 {
				t.Fatalf("%s: neighbour %d is %d at %v, v3.1.1 had %d at %v", c.name, i, got[i].ID, got[i].Distance, wid, wd)
			}
		}
	}
}

func TestLegacyVec0ReadOnlyReadsShadowTables(t *testing.T) {
	for _, f := range []legacyFixture{legacySmall, legacyMulti} {
		t.Run(f.file, func(t *testing.T) {
			path := f.unpack(t)
			ro, err := OpenReadOnly(path)
			if err != nil {
				t.Fatal(err)
			}
			defer ro.Close()
			ctx := context.Background()
			for _, tb := range []string{ChunkVecTable, SummaryVecTable} {
				if l, err := VecTableLayout(ctx, ro.DB(), tb); err != nil || l != VecLegacy {
					t.Fatalf("%s layout %v %v", tb, l, err)
				}
			}
			f.checkRows(t, ro.DB())
			f.checkNearest(t, ro.DB()) // the same KNN, from the shadow tables
			// the read-only open changed nothing
			for _, side := range []string{"-wal", "-shm"} {
				if fi, err := os.Stat(path + side); err == nil && fi.Size() > 0 {
					t.Errorf("%s has %d bytes after a read-only open", side, fi.Size())
				}
			}
			// direct SQL on the vec0 table names the conversion instead of a missing module
			if _, err := ro.DB().Exec(`SELECT count(*) FROM chunk_vec`); err == nil || !strings.Contains(err.Error(), "convert") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestLegacyVec0ConvertedOnWritableOpen(t *testing.T) {
	for _, f := range []legacyFixture{legacySmall, legacyMulti} {
		t.Run(f.file, func(t *testing.T) {
			path := f.unpack(t)
			st, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			for _, tb := range []string{ChunkVecTable, SummaryVecTable} {
				if l, _ := VecTableLayout(ctx, st.DB(), tb); l != VecTable {
					t.Fatalf("%s layout %v after a writable open", tb, l)
				}
			}
			f.checkRows(t, st.DB())
			f.checkNearest(t, st.DB())
			var shadows int
			st.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name LIKE 'chunk\_vec\_%' ESCAPE '\' OR name LIKE 'summary\_vec\_%' ESCAPE '\'`).Scan(&shadows)
			if shadows != 0 {
				t.Fatalf("%d vec0 shadow tables left", shadows)
			}
			if dims, _ := st.VecDims(ctx); dims != f.dims {
				t.Fatalf("vec_dims %d", dims)
			}
			var ic string
			if err := st.DB().QueryRow(`PRAGMA integrity_check`).Scan(&ic); err != nil || ic != "ok" {
				t.Fatalf("integrity %q %v", ic, err)
			}
			// the statements of the indexer and the embedder work on the plain tables
			if _, err := st.DB().Exec(`DELETE FROM chunk_vec WHERE rowid=?`, 1); err != nil {
				t.Fatal(err)
			}
			if _, err := st.DB().Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?,?,?,?)`, 1, make([]byte, 4*f.dims), "function", "go"); err != nil {
				t.Fatal(err)
			}
			if _, err := st.DB().Exec(`INSERT INTO chunk_vec(rowid, embedding) VALUES (?,?)`, 99999, make([]byte, 4*f.dims+4)); err == nil {
				t.Fatal("a vector of another size was accepted")
			}
			if _, err := st.DB().Exec(`DELETE FROM summary_vec WHERE rowid IN (SELECT id FROM summaries)`); err != nil {
				t.Fatal(err)
			}
			// the vector size can still change afterwards
			if err := st.EnsureVec(ctx, 6); err != nil {
				t.Fatal(err)
			}
			if n, _ := rowsDigest(t, st.DB(), ChunkVecTable); n != 0 {
				t.Fatalf("%d vectors left after the embedder changed size", n)
			}
			st.Close()
			// a second open finds nothing to convert
			before := legacyConvertAttempts.Load()
			st, err = Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if legacyConvertAttempts.Load() != before {
				t.Fatal("converted twice")
			}
		})
	}
}

// A conversion that fails its copy check leaves the vec0 tables as they were
// and fails the open with an error that says so.
func TestLegacyVec0ConversionRollsBackOnBadShadowData(t *testing.T) {
	path := legacyMulti.unpack(t)
	db, err := openDB(path, url.Values{"_pragma": {"busy_timeout(2000)"}})
	if err != nil {
		t.Fatal(err)
	}
	// point one live row at a slot whose validity bit is clear
	if _, err := db.Exec(`UPDATE summary_vec_rowids SET chunk_offset = 2 WHERE rowid = 4`); err != nil { // slot 2 held row 3, which was deleted (every 7th from 3)
		t.Fatal(err)
	}
	db.Close()
	_, err = Open(path)
	if err == nil || !strings.Contains(err.Error(), "unchanged") {
		t.Fatalf("open: %v", err)
	}
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	for _, tb := range []string{ChunkVecTable, SummaryVecTable} {
		if l, _ := VecTableLayout(context.Background(), ro.DB(), tb); l != VecLegacy {
			t.Fatalf("%s layout %v after a failed conversion", tb, l)
		}
	}
	if n, d := rowsDigest(t, ro.DB(), ChunkVecTable); n != legacyMulti.chunkRows || d != legacyMulti.chunkDigest {
		t.Fatalf("chunk_vec changed by the failed conversion: %d %s", n, d)
	}
	var tmp int
	ro.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name LIKE '%\_v2' ESCAPE '\'`).Scan(&tmp)
	if tmp != 0 {
		t.Fatal("the failed conversion left its copy behind")
	}
}

// While another process holds the conversion lock, an open waits and goes on
// once that process has converted; with the lock never released it fails with
// a clear error instead of working on the vec0 table.
func TestLegacyVec0OpenWaitsForTheConvertingProcess(t *testing.T) {
	path := legacyMulti.unpack(t)
	lk, err := filelock.Try(VecConvertLockPath(path))
	if err != nil {
		t.Fatal(err)
	}
	oldWait, oldPoll, oldNotice, oldLog := vecConvertWait, vecConvertPoll, vecConvertNotice, vecConvertLog
	var logBuf bytes.Buffer
	vecConvertWait, vecConvertPoll, vecConvertNotice, vecConvertLog = 400*time.Millisecond, 5*time.Millisecond, 50*time.Millisecond, &logBuf
	_, err = Open(path)
	vecConvertWait, vecConvertPoll, vecConvertNotice, vecConvertLog = oldWait, oldPoll, oldNotice, oldLog
	if err == nil || !strings.Contains(err.Error(), "another code-index process") {
		t.Fatalf("open with the lock held: %v", err)
	}
	if !strings.Contains(logBuf.String(), "waiting for another process") {
		t.Fatalf("no progress line while waiting: %q", logBuf.String())
	}
	// the other process finishes the conversion while this one waits
	done := make(chan error, 1)
	go func() {
		st, err := Open(path)
		if err == nil {
			err = st.Close()
		}
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	other, err := openDB(path, url.Values{"_pragma": {"busy_timeout(30000)"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacyVec(other); err != nil {
		t.Fatal(err)
	}
	other.Close()
	lk.Release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the waiting open: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the waiting open did not return")
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	legacyMulti.checkRows(t, st.DB())
}

// Several writers opening an unconverted index at once: one converts, the
// others wait and find nothing left to do.
func TestLegacyVec0ConcurrentOpens(t *testing.T) {
	path := legacySmall.unpack(t)
	before := legacyConvertAttempts.Load()
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		go func() {
			st, err := Open(path)
			if err == nil {
				err = st.Close()
			}
			errs <- err
		}()
	}
	for i := 0; i < 6; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := legacyConvertAttempts.Load() - before; n != 2 {
		t.Fatalf("%d tables converted, want 2 (one per vector table)", n)
	}
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	legacySmall.checkRows(t, ro.DB())
}

// Outside the conversion the vec0 table can be connected (integrity_check, a
// VACUUM, a checkpoint) but not queried, and no vec0 table can be created.
func TestLegacyVec0StubRefusesQueries(t *testing.T) {
	path := legacySmall.unpack(t)
	db, err := openDB(path, url.Values{"_pragma": {"busy_timeout(2000)"}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ic string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&ic); err != nil || ic != "ok" {
		t.Fatalf("integrity %q %v", ic, err)
	}
	for _, q := range []string{`DELETE FROM chunk_vec`, `SELECT rowid FROM chunk_vec LIMIT 1`, `SELECT rowid FROM summary_vec LIMIT 1`,
		`CREATE VIRTUAL TABLE v2 USING vec0(embedding float[4])`} {
		if _, err := db.Exec(q); err == nil {
			t.Fatalf("%s succeeded", q)
		}
	}
	// the connection stays usable after the refusals
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM chunk_vec_rowids`).Scan(&n); err != nil || n != legacySmall.chunkRows {
		t.Fatalf("rowids %d %v", n, err)
	}
	if _, err := db.Exec(`VACUUM`); err != nil {
		t.Fatalf("vacuum: %v", err)
	}
}

// ResetVectors, EnsureVec and the other statements that drop a vector table
// also work on a vec0 table that could not be converted.
func TestDropVecRemovesVec0AndItsShadowTables(t *testing.T) {
	path := legacySmall.unpack(t)
	db, err := openDB(path, url.Values{"_pragma": {"busy_timeout(2000)"}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := DropVec(ctx, db, ChunkVecTable); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name LIKE 'chunk\_vec%' ESCAPE '\'`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d chunk_vec tables left", n)
	}
	if rows, _ := rowsDigestCount(db, SummaryVecTable); rows != legacySmall.summaryRows {
		t.Fatalf("summary_vec lost rows: %d", rows)
	}
	if err := DropVec(ctx, db, ChunkVecTable); err != nil { // no table: no-op
		t.Fatal(err)
	}
}

func rowsDigestCount(q Querier, table string) (int, error) {
	n := 0
	err := ScanVectors(context.Background(), q, table, VecFilter{}, func(*VecRow) error { n++; return nil })
	return n, err
}

// A damaged shadow table (here a NULL chunk id) is a data problem: the open
// fails with ErrLegacyUnconvertible and advice that names the files to delete
// and the command that rebuilds the index, and the index itself is untouched.
func TestLegacyVec0UnconvertibleNamesTheRecovery(t *testing.T) {
	path := legacyMulti.unpack(t)
	db, err := openDB(path, url.Values{"_pragma": {"busy_timeout(2000)"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE chunk_vec_rowids SET chunk_id = NULL WHERE rowid = 3`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	_, err = Open(path)
	if !errors.Is(err, ErrLegacyUnconvertible) {
		t.Fatalf("open: %v", err)
	}
	for _, want := range []string{path, path + "-wal", "code-index index --embed", "delete", "unchanged"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message lacks %q: %v", want, err)
		}
	}
	// read-only access still works on the same file
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	ro.Close()
}

func TestLegacyDataErrorTellsDataFromLocksAndDisks(t *testing.T) {
	if !legacyDataError(errors.New("copy check failed")) {
		t.Error("a plain error is a data problem")
	}
	for _, c := range []sqlite3.ErrorCode{sqlite3.BUSY, sqlite3.FULL, sqlite3.IOERR} {
		if legacyDataError(fmt.Errorf("copy: %w", c)) {
			t.Errorf("%v is not a data problem", c)
		}
	}
}

// Nearest leaves out a vector that holds NaN or Inf: it can neither win a
// place nor push a real neighbour out.
func TestNearestSkipsNaNAndInf(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	if err := st.EnsureVec(ctx, 2); err != nil {
		t.Fatal(err)
	}
	rows := map[int64][]float32{
		1: {1, 1}, 2: {float32(math.NaN()), 0}, 3: {float32(math.Inf(1)), 0}, 4: {0.5, 0.5}, 5: {float32(math.Inf(-1)), 1},
	}
	for id, v := range rows {
		if _, err := st.DB().Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?,?,?,?)`, id, f32bytes(v), "function", "go"); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []int{1, 2, 0} {
		got, err := Nearest(ctx, st.DB(), ChunkVecTable, []float32{0.5, 0.5}, k, VecFilter{})
		if err != nil {
			t.Fatal(err)
		}
		want := []int64{4, 1}
		if k == 1 {
			want = want[:1]
		}
		if !reflect.DeepEqual(ids(got), want) {
			t.Errorf("k=%d: %v, want %v", k, ids(got), want)
		}
	}
	if got, _ := Nearest(ctx, st.DB(), ChunkVecTable, []float32{float32(math.NaN()), 0}, 3, VecFilter{}); len(got) != 0 {
		t.Errorf("a NaN query matched %v", ids(got))
	}
}
