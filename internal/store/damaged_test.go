package store

import (
	"context"
	"testing"
)

// An index that lost a table (a damaged or hand-edited file) makes the
// operation that needs the table fail, and the transaction it ran in leaves
// nothing half done.
func TestOperationsOnAnIndexWithAMissingTableRollBack(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		dropped string
		run     func(st *Store) error
	}{
		{"EnsureVec at another size", "vec_stash", func(st *Store) error { return st.EnsureVec(ctx, 8) }},
		{"EnsureVec at another size", "summary_embeds", func(st *Store) error { return st.EnsureVec(ctx, 8) }},
		{"EnsureVec at another size", "chunks", func(st *Store) error { return st.EnsureVec(ctx, 8) }},
		{"ResetVectors", "vec_stash", func(st *Store) error { return st.ResetVectors(ctx) }},
		{"ResetVectors", "summary_embeds", func(st *Store) error { return st.ResetVectors(ctx) }},
		{"ResetVectors", "chunks", func(st *Store) error { return st.ResetVectors(ctx) }},
		{"PruneSummaries", "summary_embeds", func(st *Store) error { _, err := PruneSummaries(ctx, st.DB()); return err }},
		{"PruneSummaries", "summary_fts", func(st *Store) error { _, err := PruneSummaries(ctx, st.DB()); return err }},
		{"SummaryOK with other text", "summary_embeds", func(st *Store) error {
			return SummaryOK(ctx, st.DB(), "orphan", SummaryFunction, "fp", "another text")
		}},
		{"SummaryOK with other text", "summary_fts", func(st *Store) error {
			return SummaryOK(ctx, st.DB(), "orphan", SummaryFunction, "fp", "another text")
		}},
		{"DeleteFileData", "body_chunks", func(st *Store) error {
			tx, err := st.DB().BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if err := DeleteFileData(ctx, tx, 1, true); err != nil {
				return err
			}
			return tx.Commit()
		}},
		{"StashFileVectors", "vec_stash", func(st *Store) error {
			tx, err := st.DB().BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if err := StashFileVectors(ctx, tx, 1); err != nil {
				return err
			}
			return tx.Commit()
		}},
	}
	for _, c := range cases {
		t.Run(c.name+" without "+c.dropped, func(t *testing.T) {
			st := open(t)
			db := st.DB()
			givenVectors(t, st, 4, stashFP)
			givenFile(t, db, 1, "a.sh", "ok")
			givenChunk(t, db, 1, 1, "h")
			givenEmbedded(t, db, 1, stashFP, stashTime, []float32{1, 2, 3, 4})
			summaryWithVector(t, st, "orphan")
			if _, err := db.Exec(`DROP TABLE ` + c.dropped); err != nil {
				t.Fatal(err)
			}

			if err := c.run(st); err == nil {
				t.Fatalf("succeeded without the %s table", c.dropped)
			}

			// what the operation would have removed or rewritten is still there
			if d, err := st.VecDims(ctx); err != nil || d != 4 {
				t.Errorf("vec_dims = %d, %v; want 4", d, err)
			}
			thenCount(t, st, 1, "chunk vectors", `SELECT count(*) FROM chunk_vec WHERE length(embedding)=16`)
			thenCount(t, st, 1, "summary vectors", `SELECT count(*) FROM summary_vec`)
			thenCount(t, st, 1, "summaries with the first text", `SELECT count(*) FROM summaries WHERE content_key='orphan' AND text='text of orphan'`)
			if c.dropped != "chunks" {
				thenCount(t, st, 1, "embedded chunks", `SELECT count(*) FROM chunks WHERE embedded_at=?`, stashTime)
			}
		})
	}
}
