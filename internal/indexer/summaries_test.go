package indexer_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

// Re-indexing a file rewrites its symbol and chunk rows (new ids) but keeps the
// summaries of code that did not change; a summary of code that changed is
// pruned at the end of the run, and the keys written at index time equal the
// ones computed for rows that have none.
func TestReindexKeepsSummariesOfUnchangedCode(t *testing.T) {
	root := copyTree(t, fixturePS)
	st := openStore(t)
	cfg := fakeCfg("", psExts...)
	run(t, st, cfg, root, false)
	ctx := context.Background()
	db := st.DB()

	keys := map[string]string{} // symbol name -> summary_key
	rows, err := db.Query(`SELECT name, summary_key FROM symbols WHERE kind='function'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n, k string
		rows.Scan(&n, &k)
		if k == "" {
			t.Fatalf("symbol %s was indexed without a summary_key", n)
		}
		keys[n] = k
	}
	rows.Close()
	if len(keys) < 2 {
		t.Fatalf("function symbols: %v", keys)
	}
	for n, k := range keys {
		if err := store.SummaryOK(ctx, db, k, store.SummaryFunction, "fp", "does "+n); err != nil {
			t.Fatal(err)
		}
	}
	var fileKey string
	db.QueryRow(`SELECT summary_key FROM chunks WHERE target_kind='file' AND file_id=(SELECT id FROM files WHERE path='Widgets/Widgets.psm1')`).Scan(&fileKey)
	store.SummaryOK(ctx, db, fileKey, store.SummaryChunk, "fp", "the widget module")
	oldID := scalar(t, st, `SELECT id FROM symbols WHERE name='Get-Widget'`)

	// change New-Widget only
	p := filepath.Join(root, "Widgets", "Widgets.psm1")
	b, _ := os.ReadFile(p)
	changed := strings.Replace(string(b), "Size = $Size }", "Size = $Size; Extra = 1 }", 1)
	if changed == string(b) {
		t.Fatal("the fixture changed")
	}
	if err := os.WriteFile(p, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, st, cfg, root, false)

	if newID := scalar(t, st, `SELECT id FROM symbols WHERE name='Get-Widget'`); newID == oldID {
		t.Fatal("the file was not re-indexed (symbol ids did not change)")
	}
	if got := store.SymbolSummary(ctx, db, mustInt(t, scalar(t, st, `SELECT id FROM symbols WHERE name='Get-Widget'`))); got != "does Get-Widget" {
		t.Errorf("the summary of the unchanged function was lost: %q", got)
	}
	if got := store.SymbolSummary(ctx, db, mustInt(t, scalar(t, st, `SELECT id FROM symbols WHERE name='New-Widget'`))); got != "" {
		t.Errorf("the changed function still shows its old summary: %q", got)
	}
	if n := scalar(t, st, `SELECT count(*) FROM summaries WHERE content_key=?`, keys["New-Widget"]); n != "0" {
		t.Errorf("the summary of the changed function was not pruned")
	}
	if n := scalar(t, st, `SELECT count(*) FROM summaries WHERE content_key=?`, fileKey); n != "0" {
		t.Errorf("the summary of the changed file's chunk was not pruned")
	}
	if a, b := scalar(t, st, `SELECT count(*) FROM summaries`), scalar(t, st, `SELECT count(*) FROM summary_fts`); a != b {
		t.Errorf("summaries %s vs summary_fts %s", a, b)
	}

	// keys at index time == keys computed for rows without one
	before := scalar(t, st, `SELECT group_concat(summary_key) FROM (SELECT summary_key FROM symbols UNION ALL SELECT summary_key FROM chunks ORDER BY 1)`)
	db.Exec(`UPDATE symbols SET summary_key=NULL`)
	db.Exec(`UPDATE chunks SET summary_key=NULL`)
	if n, err := store.BackfillSummaryKeys(ctx, db); err != nil || n == 0 {
		t.Fatalf("backfill %d %v", n, err)
	}
	after := scalar(t, st, `SELECT group_concat(summary_key) FROM (SELECT summary_key FROM symbols UNION ALL SELECT summary_key FROM chunks ORDER BY 1)`)
	if before != after {
		t.Errorf("keys computed by the indexer and by the backfill differ")
	}

	// a deleted file's summaries go too
	os.Remove(filepath.Join(root, "Widgets", "Widgets.psm1"))
	run(t, st, cfg, root, false)
	if n := scalar(t, st, `SELECT count(*) FROM summaries WHERE content_key=?`, keys["Get-Widget"]); n != "0" {
		t.Errorf("the summary of a function of a deleted file is still there")
	}
	if a, b := scalar(t, st, `SELECT count(*) FROM summaries`), scalar(t, st, `SELECT count(*) FROM summary_fts`); a != b {
		t.Errorf("summaries %s vs summary_fts %s", a, b)
	}
}

func mustInt(t *testing.T, s string) int64 {
	t.Helper()
	var n int64
	for _, c := range s {
		n = n*10 + int64(c-'0')
	}
	return n
}

// A file that fails to index loses its rows for a while; its summaries must
// survive that run, so the next successful index finds them again.
func TestFailedFileKeepsItsSummariesUntilItIsIndexedAgain(t *testing.T) {
	root := copyTree(t, fixturePS)
	st := openStore(t)
	run(t, st, fakeCfg("", psExts...), root, false)
	ctx := context.Background()
	db := st.DB()
	key := scalar(t, st, `SELECT summary_key FROM symbols WHERE name='Get-Widget'`)
	if err := store.SummaryOK(ctx, db, key, store.SummaryFunction, "fp", "does Get-Widget"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "Widgets", "Widgets.psm1")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil { // new bytes, same functions
		t.Fatal(err)
	}
	res := run(t, st, fakeCfg("failpath=Widgets.psm1", psExts...), root, false)
	if res.Failed != 1 {
		t.Fatalf("the file was expected to fail: %+v", res)
	}
	if n := scalar(t, st, `SELECT count(*) FROM summaries WHERE content_key=?`, key); n != "1" {
		t.Fatalf("the failed run discarded the summary")
	}
	run(t, st, fakeCfg("", psExts...), root, false)
	id := mustInt(t, scalar(t, st, `SELECT id FROM symbols WHERE name='Get-Widget'`))
	if got := store.SymbolSummary(ctx, db, id); got != "does Get-Widget" {
		t.Errorf("after the file indexed again the summary is %q", got)
	}
}
