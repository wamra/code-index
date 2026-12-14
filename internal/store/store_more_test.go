package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckpointForMove(t *testing.T) {
	ctx := context.Background()
	_, path := givenIndexFile(t, statePopulated)
	// leave committed rows in the write-ahead log: a second handle keeps the
	// first from folding it on Close
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(ctx, "k", strings.Repeat("v", 5000)); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Close(); err != nil { // no checkpoint
		t.Fatal(err)
	}
	root, err := CheckpointForMove(path)
	if err != nil || root != markerValue {
		t.Fatalf("root = %q, %v; want %q", root, err, markerValue)
	}
	if fi, err := os.Stat(path + "-wal"); err == nil && fi.Size() != 0 {
		t.Errorf("the write-ahead log still holds %d bytes after the checkpoint", fi.Size())
	}
	// the main file is complete on its own: it reads the same after the move
	moved := filepath.Join(t.TempDir(), "moved.db")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(moved)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if v, _ := ro.Meta(ctx, "k"); len(v) != 5000 {
		t.Errorf("the moved file lost the last write (len %d)", len(v))
	}
}

// A database another connection is reading cannot be folded for a move: the
// checkpoint reports busy after its 3 s wait and the move is refused.
func TestCheckpointForMoveRefusesADatabaseInUse(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the 3 s busy timeout of the checkpoint")
	}
	ctx := context.Background()
	_, path := givenIndexFile(t, statePopulated)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetMeta(ctx, "k", strings.Repeat("v", 5000)); err != nil { // frames in the write-ahead log
		t.Fatal(err)
	}
	// a reader in the middle of a transaction pins the write-ahead log
	conn, err := st.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var n int
	if _, err := conn.ExecContext(ctx, `BEGIN`); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM meta`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	// and a later write leaves frames the reader has not seen
	if err := st.SetMeta(ctx, "k2", strings.Repeat("w", 5000)); err != nil {
		t.Fatal(err)
	}

	root, err := CheckpointForMove(path)

	if err == nil || root != "" || !strings.Contains(err.Error(), "the database is in use by another process (checkpoint busy)") {
		t.Fatalf("CheckpointForMove = %q, %v; want the in-use refusal", root, err)
	}
	if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	// once the reader is done the same call succeeds
	conn.Close()
	st.Close()
	if root, err := CheckpointForMove(path); err != nil || root != markerValue {
		t.Errorf("after the reader left: %q, %v; want %q", root, err, markerValue)
	}
	thenIsCurrentIndex(t, path, "k2", strings.Repeat("w", 5000))
}

func TestCheckpointForMoveRefusesWhatIsNotAnIndex(t *testing.T) {
	// an index without a root set: "" and no error
	dir, path := givenIndexFile(t, stateEmpty)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if root, err := CheckpointForMove(path); err != nil || root != "" {
		t.Errorf("index without a root: %q, %v", root, err)
	}

	// a missing file is an error and is not created
	missing := filepath.Join(dir, "missing.db")
	if _, err := CheckpointForMove(missing); err == nil {
		t.Error("a missing database was checkpointed")
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("CheckpointForMove created the missing database")
	}

	// a database of something else has no meta table
	other := filepath.Join(dir, "other.db")
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(other))
	if err == nil {
		_, err = db.Exec(`CREATE TABLE t(x)`)
		db.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CheckpointForMove(other); err == nil || !strings.Contains(err.Error(), "not an index database") {
		t.Errorf("foreign database: err = %v", err)
	}

	_, foreign := givenIndexFile(t, stateForeign)
	if _, err := CheckpointForMove(foreign); err == nil {
		t.Error("a text file was checkpointed")
	}
}

func TestUsageCountsPerKindAndUTCDay(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	db := st.DB()
	// 23:30 in New York on the 1st is already the 2nd in UTC
	ny := time.FixedZone("EST", -5*3600)
	lateOnFirst := time.Date(2026, 3, 1, 23, 30, 0, 0, ny)
	if got := UsageKey(UsageEmbed, lateOnFirst); got != "usage:embed:2026-03-02" {
		t.Errorf("UsageKey = %q", got)
	}
	if n, err := UsageToday(ctx, db, UsageEmbed, lateOnFirst); n != 0 || err != nil {
		t.Errorf("before any use: %d, %v", n, err)
	}
	for _, n := range []int{5, 0, -3, 7} { // zero and negative amounts add nothing
		if err := AddUsage(ctx, db, UsageEmbed, n, lateOnFirst); err != nil {
			t.Fatal(err)
		}
	}
	if err := AddUsage(ctx, db, UsageSummarize, 2, lateOnFirst); err != nil {
		t.Fatal(err)
	}
	sameUTCDay := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	nextDay := sameUTCDay.Add(24 * time.Hour)
	for _, c := range []struct {
		kind string
		at   time.Time
		want int
	}{
		{UsageEmbed, sameUTCDay, 12},
		{UsageSummarize, sameUTCDay, 2},
		{UsageEmbed, nextDay, 0},
	} {
		if n, err := UsageToday(ctx, db, c.kind, c.at); n != c.want || err != nil {
			t.Errorf("UsageToday(%s, %s) = %d, %v; want %d", c.kind, c.at.Format("2006-01-02"), n, err, c.want)
		}
	}
	thenCount(t, st, 0, "meta rows of amounts that add nothing", `SELECT count(*) FROM meta WHERE key = ?`, UsageKey("nothing", nextDay))

	// a counter that is not a number is an error, not zero
	if err := st.SetMeta(ctx, UsageKey(UsageEmbed, nextDay), "many"); err != nil {
		t.Fatal(err)
	}
	if _, err := UsageToday(ctx, db, UsageEmbed, nextDay); err == nil {
		t.Error("a counter that is not a number was read")
	}
}

func TestSummaryKeysAndLookups(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	db := st.DB()

	for kind, want := range map[string]bool{"function": true, "method": true, "class": true, "package": true, "property": false, "variable": false, "": false} {
		if IsFunctionKind(kind) != want {
			t.Errorf("IsFunctionKind(%q) = %v", kind, !want)
		}
	}
	// the IN list selects exactly the function kinds
	for _, k := range []string{"function", "enum", "property", "file"} {
		var in bool
		if err := db.QueryRow(`SELECT ? IN (`+FunctionKindsSQL()+`)`, k).Scan(&in); err != nil || in != IsFunctionKind(k) {
			t.Errorf("%q IN (FunctionKindsSQL) = %v, %v", k, in, err)
		}
	}

	fn := SymbolKey("function", "pkg.F", "F()", "doc", "body")
	if fn == SymbolKey("function", "pkg.F", "F()", "doc", "other body") || fn == SymbolKey("method", "pkg.F", "F()", "doc", "body") {
		t.Error("SymbolKey ignores the body or the kind")
	}
	if fn != SymbolKey("function", "pkg.F", "F()", "doc", "body") {
		t.Error("SymbolKey is not stable")
	}
	// the parts are kept apart: moving text between fields changes the key
	if SymbolKey("function", "ab", "c", "", "") == SymbolKey("function", "a", "bc", "", "") {
		t.Error("SymbolKey runs its fields together")
	}
	prop := SymbolKey("property", "pkg.P", "", "", "")
	if got := ChunkKey("symbol", "function", fn, "text1", "file1"); got != fn {
		t.Error("the chunk of a function is not described by the function's summary")
	}
	propChunk := ChunkKey("symbol", "property", prop, "text1", "file1")
	if propChunk == prop || propChunk != ChunkKey("symbol", "property", prop, "text2", "file2") {
		t.Error("the chunk of a property needs a key of its own that does not depend on the chunk text")
	}
	fileChunk := ChunkKey("file", "", "", "text1", "file1")
	if fileChunk == ChunkKey("file", "", "", "text2", "file1") || fileChunk == ChunkKey("file", "", "", "text1", "file2") {
		t.Error("the key of a file's chunk ignores its text or the file hash")
	}
	// a symbol chunk whose symbol has no key yet falls back to the text
	if ChunkKey("symbol", "function", "", "text1", "file1") == ChunkKey("symbol", "function", "", "text2", "file1") {
		t.Error("a symbol chunk without a symbol key ignores its text")
	}

	givenFile(t, db, 1, "a.sh", "ok")
	givenFile(t, db, 2, "b.sh", "ok")
	if _, err := db.Exec(`INSERT INTO symbols(id, file_id, name, qualified_name, kind, summary_key) VALUES (1,1,'F','pkg.F','function',?), (2,1,'G','pkg.G','function','no-summary')`, fn); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO chunks(id, target_kind, target_id, file_id, text, text_sha256, summary_key) VALUES (1,'file',1,1,'t','h',?), (2,'file',2,2,'t','h','failed-key')`, fileChunk); err != nil {
		t.Fatal(err)
	}
	if err := SummaryOK(ctx, db, fn, SummaryFunction, "fp", "does F"); err != nil {
		t.Fatal(err)
	}
	if err := SummaryOK(ctx, db, fileChunk, SummaryChunk, "fp", "holds F and G"); err != nil {
		t.Fatal(err)
	}
	if err := SummaryFail(ctx, db, "failed-key", SummaryChunk, "fp", "refused"); err != nil {
		t.Fatal(err)
	}
	if got := SymbolSummary(ctx, db, 1); got != "does F" {
		t.Errorf("SymbolSummary(1) = %q", got)
	}
	if got := SymbolSummary(ctx, db, 2); got != "" {
		t.Errorf("SymbolSummary of a symbol without one = %q", got)
	}
	if got := FileSummary(ctx, db, 1); got != "holds F and G" {
		t.Errorf("FileSummary(1) = %q", got)
	}
	if got := FileSummary(ctx, db, 2); got != "" {
		t.Errorf("FileSummary of a file whose summary failed = %q", got)
	}
	if got := FileSummary(ctx, db, 99); got != "" {
		t.Errorf("FileSummary of an unknown file = %q", got)
	}
}

func TestFTSCommandRebuildAndIntegrity(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	db := st.DB()
	for i := 1; i <= 20; i++ {
		if _, err := db.Exec(`INSERT INTO chunk_fts(rowid, text) VALUES (?, ?)`, i, "widget number"); err != nil {
			t.Fatal(err)
		}
	}
	if err := FTSCommand(ctx, db, "chunk_fts", "integrity-check"); err != nil {
		t.Fatalf("healthy table: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM chunk_fts_docsize WHERE id < 5`); err != nil {
		t.Fatal(err)
	}
	err := FTSCommand(ctx, db, "chunk_fts", "integrity-check")
	if err == nil || !strings.HasPrefix(err.Error(), "chunk_fts integrity-check: ") {
		t.Fatalf("damaged table: err = %v", err)
	}
	if err := FTSIntegrity(ctx, db, "chunk_fts"); err == nil || !strings.HasPrefix(err.Error(), "chunk_fts integrity-check: ") {
		t.Fatalf("FTSIntegrity on the damaged table: %v", err)
	}
	if err := FTSCommand(ctx, db, "chunk_fts", "rebuild"); err != nil {
		t.Fatal(err)
	}
	if err := FTSCommand(ctx, db, "chunk_fts", "integrity-check"); err != nil {
		t.Errorf("after rebuild: %v", err)
	}
	if err := FTSIntegrity(ctx, db, "chunk_fts"); err != nil {
		t.Errorf("FTSIntegrity after rebuild: %v", err)
	}
	if err := FTSCommand(ctx, db, "no_such_fts", "rebuild"); err == nil || !strings.Contains(err.Error(), "no_such_fts rebuild") {
		t.Errorf("missing table: err = %v", err)
	}
	if err := FTSIntegrity(ctx, db, "no_such_fts"); err == nil {
		t.Error("FTSIntegrity passed a table that does not exist")
	}
}

func TestVectorTableDefinitions(t *testing.T) {
	for p, want := range map[string]int{ProvExact: 3, ProvInferred: 2, ProvUnknown: 1, "": 0, "EXACT": 0} {
		if got := ProvenanceRank(p); got != want {
			t.Errorf("ProvenanceRank(%q) = %d, want %d", p, got, want)
		}
	}
	if MetaText("typeparameter") != "typeparamete" || MetaText("function") != "function" {
		t.Error("MetaText must cut at 12 bytes and keep shorter values")
	}

	ctx := context.Background()
	st := open(t)
	// the CHECK keeps every vector at the size of the index
	if err := st.EnsureVec(ctx, 4); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{ChunkVecTable, SummaryVecTable} {
		if _, err := st.DB().Exec(`INSERT INTO `+table+`(rowid, embedding) VALUES (1, ?)`, vecBytes([]float32{1, 2, 3})); err == nil {
			t.Errorf("%s accepted a vector of another size", table)
		}
		if l, err := VecTableLayout(ctx, st.DB(), table); err != nil || l != VecTable {
			t.Errorf("layout of %s = %v, %v", table, l, err)
		}
	}
	if l, err := VecTableLayout(ctx, st.DB(), "no_such_vec"); err != nil || l != VecNone {
		t.Errorf("layout of a missing table = %v, %v", l, err)
	}
	if err := st.SetMeta(ctx, "vec_dims", "wide"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.VecDims(ctx); err == nil || !strings.Contains(err.Error(), `"wide"`) {
		t.Errorf("VecDims with a meta value that is no number: %v", err)
	}
	if err := st.EnsureVec(ctx, 4); err == nil {
		t.Error("EnsureVec ignored an unreadable vec_dims")
	}
}

// ResetVectors works before any vector table exists, and scanning or dropping
// a table that does not exist is a no-op.
func TestVectorOperationsWithoutVectorTables(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	db := st.DB()
	givenFile(t, db, 1, "a.sh", "ok")
	givenChunk(t, db, 1, 1, "h")
	if _, err := db.Exec(`UPDATE chunks SET embedded_at='failed', embed_fingerprint='fp'`); err != nil {
		t.Fatal(err)
	}
	if err := st.ResetVectors(ctx); err != nil {
		t.Fatal(err)
	}
	thenCount(t, st, 1, "chunks back to pending", `SELECT count(*) FROM chunks WHERE embedded_at IS NULL AND embed_fingerprint IS NULL`)
	calls := 0
	if err := ScanVectors(ctx, db, ChunkVecTable, VecFilter{}, func(*VecRow) error { calls++; return nil }); err != nil || calls != 0 {
		t.Errorf("scan of a missing table: %d rows, %v", calls, err)
	}
	if err := DropVec(ctx, db, ChunkVecTable); err != nil {
		t.Errorf("DropVec of a missing table: %v", err)
	}
	if HasTable(ctx, db, ChunkVecTable) || !HasTable(ctx, db, "chunks") {
		t.Error("HasTable is wrong about chunk_vec or chunks")
	}
}

// Scans select by the metadata as stored and hand the columns back.
func TestScanVectorsFilters(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	db := st.DB()
	if err := st.EnsureVec(ctx, 2); err != nil {
		t.Fatal(err)
	}
	for id, kl := range map[int64][2]string{1: {"function", "bash"}, 2: {"function", "powershell"}, 3: {"class", "powershell"}} {
		if _, err := db.Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?,?,?,?)`, id, vecBytes([]float32{float32(id), 0}), kl[0], kl[1]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO summary_vec(rowid, embedding) VALUES (7, ?)`, vecBytes([]float32{7, 0})); err != nil {
		t.Fatal(err)
	}
	scan := func(table string, f VecFilter) string {
		var out []string
		if err := ScanVectors(ctx, db, table, f, func(r *VecRow) error {
			out = append(out, strings.TrimSpace(strings.Join([]string{string(rune('0' + r.ID)), r.Kind, r.Lang}, " ")))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return strings.Join(out, ", ")
	}
	for _, c := range []struct {
		table string
		f     VecFilter
		want  string
	}{
		{ChunkVecTable, VecFilter{}, "1 function bash, 2 function powershell, 3 class powershell"},
		{ChunkVecTable, VecFilter{Kind: "function"}, "1 function bash, 2 function powershell"},
		{ChunkVecTable, VecFilter{Lang: "powershell"}, "2 function powershell, 3 class powershell"},
		{ChunkVecTable, VecFilter{Kind: "class", Lang: "bash"}, ""},
		{ChunkVecTable, VecFilter{Kind: "function", Lang: "powershell", Meta: true}, "2 function powershell"},
		{SummaryVecTable, VecFilter{Kind: "function"}, "7"}, // summary vectors have no metadata to filter on
	} {
		if got := scan(c.table, c.f); got != c.want {
			t.Errorf("scan %s %+v = %q, want %q", c.table, c.f, got, c.want)
		}
	}
	// the k nearest of a larger set, nearest first
	near, err := Nearest(ctx, db, ChunkVecTable, []float32{3, 0}, 2, VecFilter{})
	if err != nil || len(near) != 2 || near[0].ID != 3 || near[0].Distance != 0 || near[1].ID != 2 || near[1].Distance != 1 {
		t.Errorf("nearest 2 of 3 = %+v, %v", near, err)
	}
}

func TestPruneSummariesTakesVectorsAlong(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	db := st.DB()
	used, orphan := summaryWithVector(t, st, "used"), summaryWithVector(t, st, "orphan")
	givenFile(t, db, 1, "a.sh", "ok")
	if _, err := db.Exec(`INSERT INTO chunks(id, target_kind, target_id, file_id, text, text_sha256, summary_key) VALUES (1,'file',1,1,'t','h','used')`); err != nil {
		t.Fatal(err)
	}
	n, err := PruneSummaries(ctx, db)
	if err != nil || n != 1 {
		t.Fatalf("pruned %d, %v; want 1", n, err)
	}
	for _, table := range []string{"summaries WHERE id", "summary_vec WHERE rowid", "summary_embeds WHERE summary_id", "summary_fts WHERE rowid"} {
		thenCount(t, st, 1, "used summary in "+table, `SELECT count(*) FROM `+table+`=?`, used)
		thenCount(t, st, 0, "orphan summary in "+table, `SELECT count(*) FROM `+table+`=?`, orphan)
	}
	if e, p, f, err := SummaryEmbedCounts(ctx, db, "efp"); err != nil || e != 1 || p != 0 || f != 0 {
		t.Errorf("embed counts for the embedder that made the vector = %d %d %d, %v", e, p, f, err)
	}
	if e, p, f, err := SummaryEmbedCounts(ctx, db, "another"); err != nil || e != 0 || p != 1 || f != 0 {
		t.Errorf("embed counts for another embedder = %d %d %d, %v", e, p, f, err)
	}
}

// Every operation on a store whose database is closed, and on a context that
// has ended, reports an error instead of a zero result.
func TestOperationsFailOnAClosedDatabase(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	db := st.DB()
	if err := st.EnsureVec(ctx, 4); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checks := map[string]func() error{
		"Meta":           func() error { _, err := st.Meta(ctx, "k"); return err },
		"SetMeta":        func() error { return st.SetMeta(ctx, "k", "v") },
		"VecDims":        func() error { _, err := st.VecDims(ctx); return err },
		"EnsureVec":      func() error { return st.EnsureVec(ctx, 8) },
		"ResetVectors":   func() error { return st.ResetVectors(ctx) },
		"RestoreVectors": func() error { _, err := st.RestoreVectors(ctx, false); return err },
		"UsageToday":     func() error { _, err := UsageToday(ctx, db, UsageEmbed, time.Now()); return err },
		"AddUsage":       func() error { return AddUsage(ctx, db, UsageEmbed, 1, time.Now()) },
		"Backfill":       func() error { _, err := BackfillSummaryKeys(ctx, db); return err },
		"Prune":          func() error { _, err := PruneSummaries(ctx, db); return err },
		"SummaryOK":      func() error { return SummaryOK(ctx, db, "k", SummaryChunk, "fp", "t") },
		"SummaryFail":    func() error { return SummaryFail(ctx, db, "k", SummaryChunk, "fp", "r") },
		"Nearest": func() error {
			_, err := Nearest(ctx, db, ChunkVecTable, []float32{1, 2, 3, 4}, 1, VecFilter{})
			return err
		},
		"ScanVectors": func() error {
			return ScanVectors(ctx, db, ChunkVecTable, VecFilter{}, func(*VecRow) error { return nil })
		},
		"DropVec":            func() error { return DropVec(ctx, db, ChunkVecTable) },
		"FTSIntegrity":       func() error { return FTSIntegrity(ctx, db, "chunk_fts") },
		"FTSCommand":         func() error { return FTSCommand(ctx, db, "chunk_fts", "rebuild") },
		"VecTableLayout":     func() error { _, err := VecTableLayout(ctx, db, ChunkVecTable); return err },
		"SummaryEmbedCounts": func() error { _, _, _, err := SummaryEmbedCounts(ctx, db, "fp"); return err },
	}
	for name, run := range checks {
		if err := run(); err == nil {
			t.Errorf("%s succeeded on a closed database", name)
		}
	}
	if HasTable(ctx, db, "chunks") {
		t.Error("HasTable found a table through a closed database")
	}
	if got := SymbolSummary(ctx, db, 1) + FileSummary(ctx, db, 1); got != "" {
		t.Errorf("summary lookups on a closed database = %q", got)
	}
}

// Open cannot create an index below a regular file, and reports the failure.
func TestOpenBelowAFileFails(t *testing.T) {
	file := filepath.Join(t.TempDir(), "plain-file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st, err := Open(filepath.Join(file, "code.db")); err == nil {
		st.Close()
		t.Fatal("opened an index below a regular file")
	}
	if _, err := OpenReadOnly(filepath.Dir(file)); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("read-only open of a directory: %v", err)
	}
	if b, _ := os.ReadFile(file); string(b) != "x" {
		t.Error("the file was changed")
	}
}

// The reader of old vec0 tables supports one float vector column and text or
// integer metadata columns, and says what it cannot read.
func TestParseLegacyDefinitions(t *testing.T) {
	d, err := parseLegacyDef("CREATE VIRTUAL TABLE chunk_vec USING vec0(embedding  float[768], Kind TEXT, lang text, rank INTEGER, n int)")
	if err != nil || d.dims != 768 {
		t.Fatalf("dims = %d, %v", d.dims, err)
	}
	want := []legacyCol{{"kind", metaText}, {"lang", metaText}, {"rank", metaInteger}, {"n", metaInteger}}
	if len(d.meta) != len(want) {
		t.Fatalf("metadata columns = %+v, want %+v", d.meta, want)
	}
	for i := range want {
		if d.meta[i] != want[i] {
			t.Errorf("column %d = %+v, want %+v", i, d.meta[i], want[i])
		}
	}
	for ddl, msg := range map[string]string{
		"CREATE VIRTUAL TABLE v USING vec0": "unreadable vec0 definition",
		") backwards (":                     "unreadable vec0 definition",
		"CREATE VIRTUAL TABLE v USING vec0(embedding float[4], extra blob)":         `unsupported vec0 column "extra blob"`,
		"CREATE VIRTUAL TABLE v USING vec0(embedding float[4], second float[8])":    `unsupported vec0 column "second float[8]"`,
		"CREATE VIRTUAL TABLE v USING vec0(embedding float[4] distance_metric=cos)": "unsupported vec0 column",
		"CREATE VIRTUAL TABLE v USING vec0(kind text)":                              "no float vector column",
		"CREATE VIRTUAL TABLE v USING vec0(embedding float[0])":                     "no float vector column",
	} {
		if _, err := parseLegacyDef(ddl); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("parseLegacyDef(%q) = %v, want an error with %q", ddl, err, msg)
		}
	}
}
