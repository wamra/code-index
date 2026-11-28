package store

import (
	"context"
	"testing"
)

func scalar(t *testing.T, st *Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// summaryWithVector stores a summary of key and gives it a vector of dims 4.
func summaryWithVector(t *testing.T, st *Store, key string) int64 {
	t.Helper()
	ctx := context.Background()
	if err := st.EnsureVec(ctx, 4); err != nil {
		t.Fatal(err)
	}
	if err := SummaryOK(ctx, st.DB(), key, SummaryFunction, "fp", "text of "+key); err != nil {
		t.Fatal(err)
	}
	var id int64
	st.DB().QueryRow(`SELECT id FROM summaries WHERE content_key=?`, key).Scan(&id)
	if _, err := st.DB().Exec(`INSERT INTO summary_vec(rowid, embedding) VALUES (?, ?)`, id, []byte("0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO summary_embeds(summary_id, content_key, embed_fingerprint, embedded_at) VALUES (?,?,?,?)`, id, key, "efp", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSummaryVectorsFollowTheSummary(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	db := st.DB()
	db.Exec(`INSERT INTO files(id, path, lang, sha256) VALUES (1,'a.sh','bash','x')`)
	db.Exec(`INSERT INTO chunks(id, target_kind, target_id, file_id, text, text_sha256, summary_key) VALUES (1,'file',1,1,'t','h','keep')`)
	keep := summaryWithVector(t, st, "keep")
	summaryWithVector(t, st, "orphan")

	// deleting a file's rows (a re-index) does not touch the summary vectors
	tx, _ := db.BeginTx(ctx, nil)
	if err := DeleteFileData(ctx, tx, 1, true); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	if n := scalar(t, st, `SELECT count(*) FROM summary_embeds`); n != 2 {
		t.Fatalf("a re-index dropped summary vectors: %d left", n)
	}
	// the chunk comes back with the same key: nothing to do for the summary
	db.Exec(`INSERT INTO chunks(id, target_kind, target_id, file_id, text, text_sha256, summary_key) VALUES (2,'file',1,1,'t','h','keep')`)

	// pruning removes the vector of the orphan only
	n, err := PruneSummaries(ctx, db)
	if err != nil || n != 1 {
		t.Fatalf("pruned %d err=%v", n, err)
	}
	if got := scalar(t, st, `SELECT count(*) FROM summary_embeds`); got != 1 {
		t.Errorf("summary_embeds = %d", got)
	}
	if got := scalar(t, st, `SELECT count(*) FROM summary_vec`); got != 1 {
		t.Errorf("summary_vec = %d", got)
	}
	if got := scalar(t, st, `SELECT count(*) FROM summary_vec WHERE rowid=?`, keep); got != 1 {
		t.Errorf("the vector of the kept summary is gone")
	}
	// the counts see it as embedded for its fingerprint and pending for another
	if e, p, f, _ := SummaryEmbedCounts(ctx, db, "efp"); e != 1 || p != 0 || f != 0 {
		t.Errorf("counts efp = %d %d %d", e, p, f)
	}
	if e, p, f, _ := SummaryEmbedCounts(ctx, db, "other"); e != 0 || p != 1 || f != 0 {
		t.Errorf("counts other = %d %d %d", e, p, f)
	}

	// a changed text drops the vector, the same text keeps it
	SummaryOK(ctx, db, "keep", SummaryFunction, "fp", "text of keep")
	if got := scalar(t, st, `SELECT count(*) FROM summary_embeds`); got != 1 {
		t.Errorf("same text: summary_embeds = %d", got)
	}
	SummaryOK(ctx, db, "keep", SummaryFunction, "fp", "other text")
	if got := scalar(t, st, `SELECT count(*) FROM summary_embeds`) + scalar(t, st, `SELECT count(*) FROM summary_vec`); got != 0 {
		t.Errorf("changed text: %d vector rows left", got)
	}
}

func TestResetAndResizeDropSummaryVectors(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	summaryWithVector(t, st, "a")
	if err := st.ResetVectors(ctx); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, st, `SELECT count(*) FROM summary_embeds`) + scalar(t, st, `SELECT count(*) FROM summary_vec`); got != 0 {
		t.Errorf("ResetVectors left %d rows", got)
	}
	summaryWithVector(t, st, "b")
	if err := st.EnsureVec(ctx, 4); err != nil { // same size: kept
		t.Fatal(err)
	}
	if got := scalar(t, st, `SELECT count(*) FROM summary_embeds`); got != 1 {
		t.Errorf("same size: summary_embeds = %d", got)
	}
	if err := st.EnsureVec(ctx, 8); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, st, `SELECT count(*) FROM summary_embeds`); got != 0 {
		t.Errorf("new size: summary_embeds = %d", got)
	}
	if _, err := st.DB().Exec(`INSERT INTO summary_vec(rowid, embedding) VALUES (1, zeroblob(32))`); err != nil {
		t.Errorf("summary_vec was not recreated at the new size: %v", err)
	}
}
