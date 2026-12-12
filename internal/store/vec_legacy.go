package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/wamra/code-index/internal/filelock"
)

// Indexes written by v3.1.1 and earlier keep chunk_vec and summary_vec as
// sqlite-vec "vec0" virtual tables. This build has no vec0 module: a read-only
// open reads those vectors straight from the vec0 shadow tables, and a
// writable open converts both tables once into the plain tables of
// CreateChunkVecSQL and CreateSummaryVecSQL, copying every stored vector
// (nothing is re-embedded).
//
// The vec0 storage read here is that of sqlite-vec v0.1.6 (the version the
// earlier builds embedded): for a table T,
//   - T_chunks(chunk_id, size, validity, rowids): one row per chunk of `size`
//     slots; bit i of validity marks slot i in use;
//   - T_rowids(rowid, id, chunk_id, chunk_offset): the slot of every live row;
//   - T_vector_chunks00(rowid = chunk_id, vectors): size*dims little-endian
//     float32 values;
//   - T_metadatachunksNN(rowid = chunk_id, data): metadata column NN, an
//     int64 per slot for INTEGER, a 16-byte view per slot for TEXT (int32
//     length, then the first 12 bytes);
//   - T_metadatatextNN(rowid, data): the whole TEXT value when longer than 12
//     bytes, keyed by the row's rowid (never used here: MetaText keeps kind
//     and lang within 12 bytes).
//
// A deleted row keeps its bytes in the chunk; only its validity bit and its
// T_rowids row are removed, so live rows are found through T_rowids.

// VecLayout is how an index stores a vector table.
type VecLayout int

const (
	// VecNone: no such table.
	VecNone VecLayout = iota
	// VecTable: the plain table.
	VecTable
	// VecLegacy: the vec0 virtual table of earlier versions.
	VecLegacy
)

var legacyVecRe = regexp.MustCompile(`(?is)^\s*CREATE\s+VIRTUAL\s+TABLE\b.*\bUSING\s+vec0\s*\(`)

// vecLayout reads how table is stored, with its DDL.
func vecLayout(ctx context.Context, q Querier, table string) (VecLayout, string, error) {
	rows, err := q.QueryContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, table)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return VecNone, "", rows.Err()
	}
	var ddl sql.NullString
	if err := rows.Scan(&ddl); err != nil {
		return 0, "", err
	}
	if legacyVecRe.MatchString(ddl.String) {
		return VecLegacy, ddl.String, nil
	}
	return VecTable, ddl.String, nil
}

// VecTableLayout reports how the index behind db stores table.
func VecTableLayout(ctx context.Context, db Querier, table string) (VecLayout, error) {
	l, _, err := vecLayout(ctx, db, table)
	return l, err
}

var (
	vecDimsRe  = regexp.MustCompile(`(?i)float\[(\d+)\]`)
	vecBytesRe = regexp.MustCompile(`(?i)length\(embedding\)\s*=\s*(\d+)`)
)

// ddlDims returns the vector size named by a vector table DDL (0 if none): a
// vec0 definition says float[768], the plain table says length(embedding) = 3072.
func ddlDims(ddl string) int {
	if m := vecDimsRe.FindStringSubmatch(ddl); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	if m := vecBytesRe.FindStringSubmatch(ddl); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n / 4
	}
	return 0
}

const (
	metaText = iota
	metaInteger
)

type legacyCol struct {
	name string
	kind int
}

// legacyDef is the part of a vec0 definition this reader supports: one float32
// vector column and TEXT/INTEGER metadata columns, in order.
type legacyDef struct {
	dims int
	meta []legacyCol
}

var (
	legacyVecColRe  = regexp.MustCompile(`(?i)^\w+\s+float\[(\d+)\]$`)
	legacyMetaColRe = regexp.MustCompile(`(?i)^(\w+)\s+(text|integer|int)$`)
)

func parseLegacyDef(ddl string) (legacyDef, error) {
	var d legacyDef
	open := strings.Index(ddl, "(")
	end := strings.LastIndex(ddl, ")")
	if open < 0 || end < open {
		return d, fmt.Errorf("unreadable vec0 definition: %s", ddl)
	}
	for _, part := range strings.Split(ddl[open+1:end], ",") {
		part = strings.Join(strings.Fields(part), " ")
		if m := legacyVecColRe.FindStringSubmatch(part); m != nil && d.dims == 0 {
			d.dims, _ = strconv.Atoi(m[1])
			continue
		}
		if m := legacyMetaColRe.FindStringSubmatch(part); m != nil {
			k := metaText
			if !strings.EqualFold(m[2], "text") {
				k = metaInteger
			}
			d.meta = append(d.meta, legacyCol{name: strings.ToLower(m[1]), kind: k})
			continue
		}
		return d, fmt.Errorf("unsupported vec0 column %q in %s", part, ddl)
	}
	if d.dims <= 0 {
		return d, fmt.Errorf("no float vector column in %s", ddl)
	}
	return d, nil
}

type legacyPos struct {
	id, off int64
}

// scanLegacy calls fn for every live row of the vec0 table, read from its
// shadow tables through q (use one transaction for a consistent snapshot).
func scanLegacy(ctx context.Context, q Querier, table, ddl string, f VecFilter, fn func(*VecRow) error) error {
	def, err := parseLegacyDef(ddl)
	if err != nil {
		return err
	}
	wantMeta := f.wantMeta() && table == ChunkVecTable
	colIdx := map[string]int{}
	for i, c := range def.meta {
		colIdx[c.name] = i
	}
	if wantMeta {
		for _, n := range []string{"kind", "lang"} {
			if k, ok := colIdx[n]; !ok || def.meta[k].kind != metaText {
				return fmt.Errorf("vec0 %s has no text column %s", table, n)
			}
		}
	}

	byChunk := map[int64][]legacyPos{}
	if err := eachRow(ctx, q, `SELECT rowid, chunk_id, chunk_offset FROM `+table+`_rowids`, nil, func(r *sql.Rows) error {
		var p legacyPos
		var chunk int64
		if err := r.Scan(&p.id, &chunk, &p.off); err != nil {
			return err
		}
		byChunk[chunk] = append(byChunk[chunk], p)
		return nil
	}); err != nil {
		return err
	}
	long := make([]map[int64]string, len(def.meta))
	if wantMeta {
		for i, c := range def.meta {
			if c.kind != metaText {
				continue
			}
			m := map[int64]string{}
			if err := eachRow(ctx, q, fmt.Sprintf(`SELECT rowid, data FROM %s_metadatatext%02d`, table, i), nil, func(r *sql.Rows) error {
				var id int64
				var s sql.NullString
				if err := r.Scan(&id, &s); err != nil {
					return err
				}
				m[id] = s.String
				return nil
			}); err != nil {
				return err
			}
			long[i] = m
		}
	}

	type chunk struct {
		id, size int64
		validity []byte
	}
	var chunks []chunk
	if err := eachRow(ctx, q, `SELECT chunk_id, size, validity FROM `+table+`_chunks ORDER BY chunk_id`, nil, func(r *sql.Rows) error {
		var c chunk
		if err := r.Scan(&c.id, &c.size, &c.validity); err != nil {
			return err
		}
		chunks = append(chunks, c)
		return nil
	}); err != nil {
		return err
	}
	seen := 0
	vbytes := int64(def.dims) * 4
	row := &VecRow{}
	for _, c := range chunks {
		pos := byChunk[c.id]
		if len(pos) == 0 {
			continue
		}
		seen += len(pos)
		vectors, err := blobByRowid(ctx, q, table+`_vector_chunks00`, "vectors", c.id)
		if err != nil {
			return err
		}
		if int64(len(vectors)) < c.size*vbytes {
			return fmt.Errorf("vec0 chunk %d: %d vector bytes, want %d", c.id, len(vectors), c.size*vbytes)
		}
		metas := make([][]byte, len(def.meta))
		if wantMeta {
			for i := range def.meta {
				if metas[i], err = blobByRowid(ctx, q, fmt.Sprintf(`%s_metadatachunks%02d`, table, i), "data", c.id); err != nil {
					return err
				}
			}
		}
		for _, p := range pos {
			if p.off < 0 || p.off >= c.size || int64(len(c.validity)) <= p.off/8 || c.validity[p.off/8]&(1<<(p.off%8)) == 0 {
				return fmt.Errorf("vec0 row %d: slot %d of chunk %d is not marked in use", p.id, p.off, c.id)
			}
			*row = VecRow{ID: p.id, Embedding: vectors[p.off*vbytes : (p.off+1)*vbytes]}
			if wantMeta {
				vals := make([]string, len(def.meta))
				for i, col := range def.meta {
					if col.kind != metaText {
						continue
					}
					b := metas[i]
					if int64(len(b)) < (p.off+1)*16 {
						return fmt.Errorf("vec0 metadata %s of chunk %d is short", col.name, c.id)
					}
					v := b[p.off*16 : (p.off+1)*16]
					n := int(int32(binary.LittleEndian.Uint32(v)))
					switch {
					case n < 0:
						return fmt.Errorf("vec0 row %d: bad %s length %d", p.id, col.name, n)
					case n <= 12:
						vals[i] = string(v[4 : 4+n])
					default:
						s, ok := long[i][p.id]
						if !ok || len(s) != n {
							return fmt.Errorf("vec0 row %d: %s text missing", p.id, col.name)
						}
						vals[i] = s
					}
				}
				row.Kind = vals[colIdx["kind"]]
				row.Lang = vals[colIdx["lang"]]
				if !f.match(row) {
					continue
				}
			}
			if err := fn(row); err != nil {
				return err
			}
		}
	}
	total := 0
	for _, p := range byChunk {
		total += len(p)
	}
	if seen != total {
		return fmt.Errorf("vec0 %s: %d rows point at missing chunks", table, total-seen)
	}
	return nil
}

func blobByRowid(ctx context.Context, q Querier, table, col string, rowid int64) ([]byte, error) {
	var b []byte
	found := false
	err := eachRow(ctx, q, `SELECT `+col+` FROM `+table+` WHERE rowid = ?`, []any{rowid}, func(r *sql.Rows) error {
		found = true
		return r.Scan(&b)
	})
	if err == nil && !found {
		err = fmt.Errorf("%s has no row %d", table, rowid)
	}
	return b, err
}

func eachRow(ctx context.Context, q Querier, query string, args []any, fn func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// vecDigest is an order-independent checksum of vector rows.
type vecDigest struct {
	n   int
	sum [4]uint64
}

func (d *vecDigest) add(r *VecRow) {
	h := sha256.New()
	fmt.Fprintf(h, "%d\x00%s\x00%s\x00", r.ID, r.Kind, r.Lang)
	h.Write(r.Embedding)
	s := h.Sum(nil)
	for i := range d.sum {
		d.sum[i] += binary.LittleEndian.Uint64(s[i*8:])
	}
	d.n++
}

// legacyShadowRe matches the shadow tables vec0 makes for the table named in
// the format argument.
func legacyShadowRe(table string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(table) + `_(info|chunks|rowids|auxiliary|vector_chunks\d\d|metadatachunks\d\d|metadatatext\d\d)$`)
}

// legacyShadows lists the shadow tables of the vec0 table.
func legacyShadows(ctx context.Context, q Querier, table string) ([]string, error) {
	re := legacyShadowRe(table)
	var out []string
	err := eachRow(ctx, q, `SELECT name FROM sqlite_master WHERE type='table' AND name LIKE ? ESCAPE '\'`, []any{strings.ReplaceAll(table, "_", `\_`) + `\_%`}, func(r *sql.Rows) error {
		var n string
		if err := r.Scan(&n); err != nil {
			return err
		}
		if re.MatchString(n) {
			out = append(out, n)
		}
		return nil
	})
	return out, err
}

// createVecSQL is the statement that creates table with dims.
func createVecSQL(table string, dims int) string {
	if table == SummaryVecTable {
		return CreateSummaryVecSQL(dims)
	}
	return CreateChunkVecSQL(dims)
}

// migrateLegacyVec converts the vec0 vector tables into plain tables, in one
// IMMEDIATE transaction: every live vector and its metadata is copied, each
// copy is checked (row count and checksum against the vec0 rows), then the
// vec0 tables and their shadow tables are dropped. A failure leaves the index
// as it was.
func migrateLegacyVec(db *sql.DB) error {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	// Another process may have converted them while this one waited for the lock.
	converted := map[string]int{}
	for _, table := range []string{ChunkVecTable, SummaryVecTable} {
		l, ddl, err := vecLayout(ctx, conn, table)
		if err != nil {
			return err
		}
		if l != VecLegacy {
			continue
		}
		legacyConvertAttempts.Add(1)
		n, err := convertOne(ctx, conn, table, ddl)
		if err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
		converted[table] = n
	}
	if BeforeVecConvertCommit != nil && len(converted) > 0 {
		BeforeVecConvertCommit()
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	done = true
	for _, table := range []string{ChunkVecTable, SummaryVecTable} {
		if n, ok := converted[table]; ok {
			fmt.Fprintf(os.Stderr, "code-index: converted %d vectors of %s from the vec0 table to a plain table (copied, not re-embedded)\n", n, table)
		}
	}
	return nil
}

// convertOne copies the vec0 table into a plain one inside the caller's
// transaction, checks the copy, drops the vec0 table and its shadow tables
// and renames the copy.
func convertOne(ctx context.Context, conn *sql.Conn, table, ddl string) (int, error) {
	def, err := parseLegacyDef(ddl)
	if err != nil {
		return 0, err
	}
	tmp := table + "_v2"
	if _, err := conn.ExecContext(ctx, strings.Replace(createVecSQL(table, def.dims), table+"(", tmp+"(", 1)); err != nil {
		return 0, err
	}
	insert := `INSERT INTO ` + tmp + `(id, embedding) VALUES (?,?)`
	if table == ChunkVecTable {
		insert = `INSERT INTO ` + tmp + `(id, embedding, kind, lang) VALUES (?,?,?,?)`
	}
	stmt, err := conn.PrepareContext(ctx, insert)
	if err != nil {
		return 0, err
	}
	var src vecDigest
	err = scanLegacy(ctx, conn, table, ddl, VecFilter{Meta: true}, func(r *VecRow) error {
		src.add(r)
		if table == ChunkVecTable {
			_, err := stmt.ExecContext(ctx, r.ID, r.Embedding, r.Kind, r.Lang)
			return err
		}
		_, err := stmt.ExecContext(ctx, r.ID, r.Embedding)
		return err
	})
	stmt.Close()
	if err != nil {
		return 0, err
	}
	var live int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM `+table+`_rowids`).Scan(&live); err != nil {
		return 0, err
	}
	var dst vecDigest
	if err := scanTable(ctx, conn, tmp, table == ChunkVecTable, VecFilter{Meta: true}, func(r *VecRow) error { dst.add(r); return nil }); err != nil {
		return 0, err
	}
	if src.n != live || dst != src {
		return 0, fmt.Errorf("copy check failed: %d live vec0 rows, %d read, %d copied (checksums equal: %v)", live, src.n, dst.n, dst.sum == src.sum)
	}
	shadows, err := legacyShadows(ctx, conn, table)
	if err != nil {
		return 0, err
	}
	if _, err := conn.ExecContext(ctx, `DROP TABLE `+table); err != nil {
		return 0, fmt.Errorf("drop the vec0 table: %w", err)
	}
	for _, n := range shadows {
		if _, err := conn.ExecContext(ctx, `DROP TABLE "`+n+`"`); err != nil {
			return 0, err
		}
	}
	if _, err := conn.ExecContext(ctx, `ALTER TABLE `+tmp+` RENAME TO `+table); err != nil {
		return 0, err
	}
	return src.n, nil
}

// DropVec drops a vector table of either layout inside the caller's write
// transaction: a vec0 table of an earlier version goes with its shadow tables.
// It is a no-op for a table that does not exist.
func DropVec(ctx context.Context, c interface {
	Querier
	Execer
}, table string) error {
	l, _, err := vecLayout(ctx, c, table)
	if err != nil || l == VecNone {
		return err
	}
	var shadows []string
	if l == VecLegacy {
		if shadows, err = legacyShadows(ctx, c, table); err != nil {
			return err
		}
	}
	if _, err := c.ExecContext(ctx, `DROP TABLE `+table); err != nil {
		return err
	}
	for _, n := range shadows {
		if _, err := c.ExecContext(ctx, `DROP TABLE "`+n+`"`); err != nil {
			return err
		}
	}
	return nil
}

// The vec0 module stub. Every connection registers it, so that a vec0 table of
// an earlier version can be connected: PRAGMA integrity_check connects every
// virtual table, and DROP TABLE needs the module. Queries on the stub fail with
// a hint instead of "no such module", and creating a vec0 table is refused. Its
// Destroy leaves the shadow tables alone (migrateLegacyVec and DropVec drop
// them after copying or on purpose), so a DROP outside those loses no vector.
// (Destroy must not fail: the driver releases the table on any Destroy.)

var errLegacyVec0 = errors.New("this index still has a vec0 vector table from code-index v3.1.1 or earlier; open it for writing once (for example `code-index index`) to convert it")

type vec0Stub struct{}

func vec0StubConnect(c *sqlite3.Conn, _, _, _ string, args ...string) (vec0Stub, error) {
	// the declared columns are the table's own: embedding plus its metadata
	var cols []string
	for _, a := range args {
		if f := strings.Fields(a); len(f) > 0 && !strings.Contains(f[0], "=") {
			cols = append(cols, f[0])
		}
	}
	if len(cols) == 0 {
		cols = []string{"embedding"}
	}
	return vec0Stub{}, c.DeclareVTab(`CREATE TABLE x(` + strings.Join(cols, ", ") + `)`)
}

func vec0StubCreate(*sqlite3.Conn, string, string, string, ...string) (vec0Stub, error) {
	return vec0Stub{}, errLegacyVec0
}

func (vec0Stub) BestIndex(*sqlite3.IndexInfo) error { return errLegacyVec0 }
func (vec0Stub) Open() (sqlite3.VTabCursor, error)  { return nil, errLegacyVec0 }
func (vec0Stub) Destroy() error                     { return nil }

func registerVec0Stub(c *sqlite3.Conn) error {
	return sqlite3.CreateModule(c, "vec0", vec0StubCreate, vec0StubConnect)
}

// BeforeVecConvertCommit is a test seam: when set, the vec0 conversion calls it
// after the copies, the drops and the renames, just before COMMIT (the stress
// tests kill the process there).
var BeforeVecConvertCommit func()

// How a writable open waits for another process that is converting the same
// index (vars so tests need not sleep). Converting 100,000 vectors of 768
// dimensions took 3.3 s on an SSD; the wait lasts while the holder holds the
// lock, with a generous cap against a holder that hangs.
var (
	vecConvertWait             = 30 * time.Minute
	vecConvertPoll             = 100 * time.Millisecond
	vecConvertNotice           = 15 * time.Second
	vecConvertLog    io.Writer = os.Stderr
)

// legacyConvertAttempts counts the tables migrateLegacyVec found as vec0 (for tests).
var legacyConvertAttempts atomic.Int64

// VecConvertLockPath is the lock held by the process converting the vec0
// tables of the index at path.
func VecConvertLockPath(path string) string { return path + ".vecconvert.lock" }

func hasLegacyVec(db *sql.DB) (bool, error) {
	ctx := context.Background()
	for _, table := range []string{ChunkVecTable, SummaryVecTable} {
		l, _, err := vecLayout(ctx, db, table)
		if err != nil {
			return false, err
		}
		if l == VecLegacy {
			return true, nil
		}
	}
	return false, nil
}

// ErrLegacyUnconvertible marks a vec0 table whose shadow tables cannot be
// read or copied (damaged data), as opposed to a busy lock or a full disk.
var ErrLegacyUnconvertible = errors.New("the vec0 vector tables cannot be converted")

// legacyDataError reports whether err from the conversion is about the data
// of the vec0 tables: a plain error (a bad shadow row, a failed copy check) or
// a constraint failure, but not a lock, an I/O or a disk error from SQLite.
func legacyDataError(err error) bool {
	for _, c := range []sqlite3.ErrorCode{sqlite3.BUSY, sqlite3.LOCKED, sqlite3.IOERR, sqlite3.FULL, sqlite3.CANTOPEN, sqlite3.NOMEM, sqlite3.READONLY, sqlite3.INTERRUPT} {
		if errors.Is(err, c) {
			return false
		}
	}
	return true
}

// RecoveryAdvice names the files to delete and the command to run to rebuild
// an index whose vec0 tables cannot be converted.
func RecoveryAdvice(path string) string {
	return fmt.Sprintf("the index is unchanged and its full-text, symbol and graph data are still read by search --mode fts, show, callers and the like; to rebuild it, delete %s (with %s-wal and %s-shm if present) and run `code-index index --embed` (only summaries made by `code-index summarize` have to be made again)", path, path, path)
}

// convertLegacyVec converts the vec0 tables once. A writable handle must not
// work on a vec0 table (the stub refuses every statement, and the delete,
// stash and insert statements of the indexer and the embedder are spread over
// the code), so an open that finds one converts it, one process at a time: an
// open that finds the lock taken waits for the holder, as long as it holds the
// lock, up to vecConvertWait, and prints a progress line every vecConvertNotice;
// it then finds nothing to do. A conversion that fails leaves the index as it
// was and returns its error. After a conversion the WAL, which then holds a
// copy of every vector, is checkpointed and truncated. With path == "" (a bare
// handle) it converts without a lock.
func convertLegacyVec(db *sql.DB, path string) error {
	legacy, err := hasLegacyVec(db)
	if err != nil || !legacy {
		return err
	}
	if path != "" {
		start := time.Now()
		last := start
		for {
			lk, err := filelock.Try(VecConvertLockPath(path))
			if err == nil {
				defer lk.Release()
				break
			}
			if !errors.Is(err, filelock.ErrLocked) {
				return err
			}
			// another process is converting: wait for it, then find nothing to do
			time.Sleep(vecConvertPoll)
			if legacy, err := hasLegacyVec(db); err != nil || !legacy {
				return err
			}
			if now := time.Now(); now.Sub(start) > vecConvertWait {
				return fmt.Errorf("another code-index process has been converting the vec0 vector tables of %s for %s; try again in a moment", path, vecConvertWait)
			} else if now.Sub(last) >= vecConvertNotice {
				last = now
				fmt.Fprintf(vecConvertLog, "code-index: waiting for another process to convert the vector tables of %s (%s so far)\n", path, now.Sub(start).Round(time.Second))
			}
		}
	}
	if err := migrateLegacyVec(db); err != nil {
		switch {
		case errors.Is(err, sqlite3.BUSY) || errors.Is(err, sqlite3.LOCKED):
			return fmt.Errorf("another code-index process is writing the index; try again in a moment: %w", err)
		case legacyDataError(err):
			return fmt.Errorf("%w: %v: %s", ErrLegacyUnconvertible, err, RecoveryAdvice(path))
		default:
			return fmt.Errorf("could not convert the vec0 vector tables (the index is unchanged, free disk space or try again): %w", err)
		}
	}
	if path != "" {
		if conn, err := db.Conn(context.Background()); err == nil { // the handle has busy_timeout 30000
			conn.ExecContext(context.Background(), `PRAGMA busy_timeout=2000`)
			conn.ExecContext(context.Background(), `PRAGMA wal_checkpoint(TRUNCATE)`)
			conn.ExecContext(context.Background(), `PRAGMA busy_timeout=30000`)
			conn.Close()
		}
	}
	return nil
}
