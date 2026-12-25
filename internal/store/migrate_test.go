package store

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// A database created before edges.reason existed (schema-v1.sql is the schema
// of that release) gets the column on Open, keeps its rows, and a second Open
// is a no-op.
func TestOpenAddsEdgesReasonToOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.sqlite")
	old, err := os.ReadFile("testdata/schema-v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := openDB(path, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(old)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id, path, lang, sha256) VALUES (1, 'a.sh', 'bash', 'x');
		INSERT INTO edges(kind, file_id, line, col, source, confidence) VALUES ('calls', 1, 0, 0, 'lsp', 'exact')`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('edges') WHERE name='reason'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the old schema must not have reason (n=%d err=%v)", n, err)
	}
	db.Close()

	for i := 0; i < 2; i++ {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		var reason sql.NullString
		var conf string
		if err := st.DB().QueryRow(`SELECT confidence, reason FROM edges`).Scan(&conf, &reason); err != nil || conf != "exact" || reason.Valid != (i > 0) {
			t.Fatalf("open %d: row = %q %v err=%v", i, conf, reason, err)
		}
		if _, err := st.DB().Exec(`UPDATE edges SET reason='direct'`); err != nil {
			t.Fatal(err)
		}
		st.Close()
	}
}

// Two processes opening an old database at once can both see the column
// missing; the loser's ALTER fails with "duplicate column name", which means
// the column exists and is not an error.
func TestAlterAddColumnToleratesDuplicateColumn(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "x.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// edges.reason exists after Open: this ALTER is what the losing process runs
	if err := alterAddColumn(st.DB(), "edges", "reason", "TEXT"); err != nil {
		t.Fatalf("duplicate column must be treated as success: %v", err)
	}
	// other ALTER failures are still errors
	if err := alterAddColumn(st.DB(), "no_such_table", "c", "TEXT"); err == nil {
		t.Fatal("an ALTER on a missing table must still fail")
	}
	if err := addColumn(st.DB(), "edges", "reason", "TEXT"); err != nil {
		t.Fatalf("addColumn on an existing column: %v", err)
	}
}

// A database made before summaries were content-addressed (schema-v1.sql) gets
// the summary_key columns, a summaries table of the new shape and summary_fts on
// Open; its other rows stay, and a second Open changes nothing.
func TestOpenMigratesSummariesOfOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.sqlite")
	old, err := os.ReadFile("testdata/schema-v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := openDB(path, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(old)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id, path, lang, sha256) VALUES (1, 'a.sh', 'bash', 'x');
		INSERT INTO symbols(id, file_id, name, qualified_name, kind, signature, body_sha256) VALUES (1, 1, 'f', 'f', 'function', 'f()', 'b');
		INSERT INTO chunks(id, target_kind, target_id, file_id, text, text_sha256) VALUES (1, 'symbol', 1, 1, 'function f', 'h'), (2, 'file', 1, 1, 'file a.sh', 'h2')`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('summaries') WHERE name='content_key'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the old schema must not have content_key (n=%d err=%v)", n, err)
	}
	db.Close()

	for i := 0; i < 2; i++ {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		for _, q := range []string{
			`SELECT count(*) FROM pragma_table_info('summaries') WHERE name IN ('content_key','kind','fingerprint','text','status','fail_reason','attempts','updated_at')`,
		} {
			if err := st.DB().QueryRow(q).Scan(&n); err != nil || n != 8 {
				t.Fatalf("open %d: summaries columns = %d err=%v", i, n, err)
			}
		}
		for _, tbl := range []string{"symbols", "chunks"} {
			if err := st.DB().QueryRow(`SELECT count(*) FROM pragma_table_info('` + tbl + `') WHERE name='summary_key'`).Scan(&n); err != nil || n != 1 {
				t.Fatalf("open %d: %s.summary_key missing (n=%d err=%v)", i, tbl, n, err)
			}
		}
		if err := st.DB().QueryRow(`SELECT count(*) FROM summary_fts`).Scan(&n); err != nil || n != i {
			t.Fatalf("open %d: summary_fts: n=%d err=%v", i, n, err)
		}
		if err := st.DB().QueryRow(`SELECT count(*) FROM symbols WHERE name='f'`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("open %d: the symbol row is gone (n=%d err=%v)", i, n, err)
		}
		if err := SummaryOK(context.Background(), st.DB(), "k1", SummaryFunction, "fp", "does f"); err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		st.Close()
	}

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// the second migration pass must have kept the summary written after the first
	if err := st.DB().QueryRow(`SELECT count(*) FROM summaries WHERE content_key='k1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("a later Open dropped a summary (n=%d err=%v)", n, err)
	}
	// rows indexed before the key existed get one on demand, and the keys agree with SymbolKey / ChunkKey
	filled, err := BackfillSummaryKeys(context.Background(), st.DB())
	if err != nil || filled != 3 {
		t.Fatalf("backfill filled %d (err=%v), want 3", filled, err)
	}
	var symKey, chunkKey, fileKey string
	st.DB().QueryRow(`SELECT summary_key FROM symbols WHERE id=1`).Scan(&symKey)
	st.DB().QueryRow(`SELECT summary_key FROM chunks WHERE id=1`).Scan(&chunkKey)
	st.DB().QueryRow(`SELECT summary_key FROM chunks WHERE id=2`).Scan(&fileKey)
	if symKey != SymbolKey("function", "f", "f()", "", "b") || chunkKey != symKey || fileKey != ChunkKey("file", "", "", "h2", "x") {
		t.Errorf("keys: symbol %q chunk %q file %q", symKey, chunkKey, fileKey)
	}
	if again, _ := BackfillSummaryKeys(context.Background(), st.DB()); again != 0 {
		t.Errorf("a second backfill filled %d rows", again)
	}
}

func TestPruneSummariesRemovesOnlyOrphans(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	db := st.DB()
	db.Exec(`INSERT INTO files(id, path, lang, sha256) VALUES (1,'a.sh','bash','x')`)
	key := SymbolKey("function", "f", "f()", "", "b")
	db.Exec(`INSERT INTO symbols(id, file_id, name, qualified_name, kind, signature, body_sha256, summary_key) VALUES (1,1,'f','f','function','f()','b',?)`, key)
	if err := SummaryOK(ctx, db, key, SummaryFunction, "fp", "does f"); err != nil {
		t.Fatal(err)
	}
	if err := SummaryOK(ctx, db, "gone", SummaryFunction, "fp", "does g"); err != nil {
		t.Fatal(err)
	}
	if err := SummaryFail(ctx, db, "gone2", SummaryChunk, "fp", "http 400"); err != nil {
		t.Fatal(err)
	}
	n, err := PruneSummaries(ctx, db)
	if err != nil || n != 2 {
		t.Fatalf("pruned %d err=%v, want 2", n, err)
	}
	var rows, fts int
	db.QueryRow(`SELECT count(*) FROM summaries`).Scan(&rows)
	db.QueryRow(`SELECT count(*) FROM summary_fts`).Scan(&fts)
	if rows != 1 || fts != 1 {
		t.Errorf("summaries %d, summary_fts %d, want 1 and 1", rows, fts)
	}
	if got := SymbolSummary(ctx, db, 1); got != "does f" {
		t.Errorf("SymbolSummary = %q", got)
	}
}

func TestSummaryFailKeepsAnOlderSummaryAndCountsAttempts(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	db := st.DB()
	SummaryOK(ctx, db, "k", SummaryFunction, "old", "first")
	SummaryFail(ctx, db, "k", SummaryFunction, "new", "http 400")
	var text, status string
	db.QueryRow(`SELECT text, status FROM summaries WHERE content_key='k'`).Scan(&text, &status)
	if text != "first" || status != "ok" {
		t.Errorf("a failed attempt replaced an older summary: %q %q", text, status)
	}
	for i := 1; i <= 3; i++ {
		SummaryFail(ctx, db, "f", SummaryChunk, "fp", "empty")
		var a int
		db.QueryRow(`SELECT attempts FROM summaries WHERE content_key='f'`).Scan(&a)
		if a != i {
			t.Errorf("attempts after %d failures = %d", i, a)
		}
	}
	SummaryFail(ctx, db, "f", SummaryChunk, "other", "empty")
	var a int
	db.QueryRow(`SELECT attempts FROM summaries WHERE content_key='f'`).Scan(&a)
	if a != 1 {
		t.Errorf("a new fingerprint must restart the attempts, got %d", a)
	}
	SummaryOK(ctx, db, "f", SummaryChunk, "other", "now fine")
	db.QueryRow(`SELECT attempts FROM summaries WHERE content_key='f' AND status='ok'`).Scan(&a)
	if a != 0 {
		t.Errorf("attempts after success = %d", a)
	}
}

// A database made before summary vectors existed (schema-v1.sql plus embedded
// chunks) opens with the summary_embeds table added, keeps its embedded chunks and
// vectors as they were, and gets summary_vec the next time an embedder of the
// same size runs (EnsureVec). Nothing is invalidated.
func TestOpenAddsSummaryVectorsWithoutInvalidatingChunks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.sqlite")
	old, err := os.ReadFile("testdata/schema-v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := openDB(path, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(old)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id, path, lang, sha256) VALUES (1, 'a.sh', 'bash', 'x');
		INSERT INTO chunks(id, target_kind, target_id, file_id, text, text_sha256, embed_fingerprint, embedded_at) VALUES (1, 'file', 1, 1, 'file a.sh', 'h', 'fp1', '2026-01-01T00:00:00Z');
		INSERT INTO meta(key, value) VALUES ('embed_fingerprint', 'fp1'), ('vec_dims', '4')`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='summary_embeds'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the old schema must not have summary_embeds (n=%d err=%v)", n, err)
	}
	db.Close()

	for i := 0; i < 2; i++ {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		if err := st.DB().QueryRow(`SELECT count(*) FROM pragma_table_info('summary_embeds')`).Scan(&n); err != nil || n != 4 {
			t.Fatalf("open %d: summary_embeds columns = %d err=%v", i, n, err)
		}
		var fp, at string
		if err := st.DB().QueryRow(`SELECT embed_fingerprint, embedded_at FROM chunks WHERE id=1`).Scan(&fp, &at); err != nil || fp != "fp1" || at != "2026-01-01T00:00:00Z" {
			t.Fatalf("open %d: the embedded chunk was invalidated: %q %q %v", i, fp, at, err)
		}
		if v, _ := st.Meta(context.Background(), "embed_fingerprint"); v != "fp1" {
			t.Fatalf("open %d: meta embed_fingerprint = %q", i, v)
		}
		if HasTable(context.Background(), st.DB(), "summary_vec") {
			t.Fatalf("open %d: summary_vec must wait for EnsureVec", i)
		}
		st.Close()
	}

	// the first embed run after the upgrade (same vector size) creates summary_vec and
	// resets nothing
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.EnsureVec(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	if !HasTable(context.Background(), st.DB(), "summary_vec") {
		t.Fatal("EnsureVec did not create summary_vec in an upgraded database")
	}
	var fp string
	if err := st.DB().QueryRow(`SELECT embed_fingerprint FROM chunks WHERE id=1`).Scan(&fp); err != nil || fp != "fp1" {
		t.Fatalf("EnsureVec reset a chunk: %q %v", fp, err)
	}
}

// A database made before edge provenance (schema-v1.sql) gets edges.provenance on
// Open with every existing edge marked unknown, nothing is dropped, and a second
// Open changes nothing. A new edge that says nothing is unknown too.
func TestOpenAddsEdgeProvenanceToOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.sqlite")
	old, err := os.ReadFile("testdata/schema-v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := openDB(path, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(old)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id, path, lang, sha256) VALUES (1, 'a.sh', 'bash', 'x');
		INSERT INTO edges(kind, file_id, line, col, source, confidence) VALUES ('calls', 1, 0, 0, 'lsp', 'exact'), ('calls', 1, 1, 0, 'ast', 'candidate')`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('edges') WHERE name='provenance'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the old schema must not have provenance (n=%d err=%v)", n, err)
	}
	db.Close()

	for i := 0; i < 2; i++ {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		var unknown, total int
		if err := st.DB().QueryRow(`SELECT count(*), COALESCE(SUM(provenance='unknown'), 0) FROM edges`).Scan(&total, &unknown); err != nil || total != 2 || unknown != 1 {
			t.Fatalf("open %d: %d edges, %d unknown, err=%v", i, total, unknown, err)
		}
		// the language-server edge is exact from the first open; the extractor edge waits for a re-index
		var lsp, ast string
		st.DB().QueryRow(`SELECT provenance FROM edges WHERE source='lsp'`).Scan(&lsp)
		st.DB().QueryRow(`SELECT provenance FROM edges WHERE source='ast'`).Scan(&ast)
		if lsp != ProvExact || ast != ProvUnknown {
			t.Fatalf("open %d: lsp edge %q, ast edge %q", i, lsp, ast)
		}
		if _, err := st.DB().Exec(`INSERT INTO edges(kind, file_id, line, col, source, confidence) VALUES ('calls', 1, 5, 0, 'lsp', 'exact')`); err != nil {
			t.Fatalf("open %d: an insert that names no provenance: %v", i, err)
		}
		st.DB().Exec(`DELETE FROM edges WHERE line=5`)
		st.Close()
	}
	st := open(t) // a new database has the column too, with the same default
	if _, err := st.DB().Exec(`INSERT INTO files(id, path, lang, sha256) VALUES (1,'a.sh','bash','x');
		INSERT INTO edges(kind, file_id, line, col, source, confidence) VALUES ('calls', 1, 0, 0, 'lsp', 'exact')`); err != nil {
		t.Fatal(err)
	}
	var p string
	if err := st.DB().QueryRow(`SELECT provenance FROM edges`).Scan(&p); err != nil || p != ProvUnknown {
		t.Errorf("default provenance = %q err=%v", p, err)
	}
	if ProvenanceRank(ProvExact) <= ProvenanceRank(ProvInferred) || ProvenanceRank(ProvInferred) <= ProvenanceRank(ProvUnknown) || ProvenanceRank(ProvUnknown) <= ProvenanceRank("other") {
		t.Error("ranks must order exact > inferred > unknown > anything else")
	}
}

// A database made before edges.usage existed gets the column on Open, keeps every
// row (kind, reason, provenance untouched, usage NULL), and a second Open changes
// nothing. The old kind 'references' of the first release stays a plain row.
func TestOpenAddsEdgesUsageToOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.sqlite")
	old, err := os.ReadFile("testdata/schema-v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := openDB(path, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(old)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id, path, lang, sha256) VALUES (1, 'a.sh', 'bash', 'x');
		INSERT INTO edges(kind, file_id, line, col, source, confidence) VALUES ('calls', 1, 3, 4, 'lsp', 'exact'), ('references', 1, 5, 6, 'lsp', 'candidate')`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('edges') WHERE name='usage'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the old schema must not have usage (n=%d err=%v)", n, err)
	}
	db.Close()

	for i := 0; i < 2; i++ {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		var got string
		if err := st.DB().QueryRow(`SELECT group_concat(kind || ':' || line || ':' || col || ':' || source || ':' || confidence || ':' || COALESCE(usage,'NULL'), ',') FROM (SELECT * FROM edges ORDER BY id)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		want := "calls:3:4:lsp:exact:NULL,references:5:6:lsp:candidate:NULL"
		if i > 0 {
			want += ",uses:7:8:lsp:exact:write" // written after the first open: the second open changes nothing
		}
		if got != want {
			t.Fatalf("open %d: rows %q, want %q", i, got, want)
		}
		if i == 0 {
			if _, err := st.DB().Exec(`INSERT INTO edges(kind, file_id, line, col, source, confidence, usage) VALUES ('uses', 1, 7, 8, 'lsp', 'exact', 'write')`); err != nil {
				t.Fatal(err)
			}
		}
		st.Close()
	}
}
