package store

import (
	"context"
	"database/sql"
	"testing"

	"github.com/wamra/code-index/internal/matrixtest"
)

// summaryRow is the stored state of one summary.
type summaryRow struct {
	exists      bool
	status      string
	text        string // "" for NULL
	attempts    int
	fingerprint string
	reason      string // "" for NULL
	ftsRows     int    // rows of summary_fts that hold the summary
	vector      bool   // summary_vec and summary_embeds rows
}

const (
	oldSummary = "does the old thing"
	newSummary = "does the new thing"
	writerFP   = "ollama|writer|p1"
)

// expectedSummary is the oracle of the summary matrix, from the doc comments
// of SummaryOK, SummaryFail, MaxSummaryAttempts and the summary_embeds table:
// a finished summary replaces any earlier row and resets the attempts; a
// failure never replaces a summary that exists; failures in a row are counted
// per summarizer (another fingerprint starts again at one); the vector goes
// when the summary text changes.
func expectedSummary(existing, write string, hadVector bool) summaryRow {
	switch write {
	case "ok-new-text":
		return summaryRow{exists: true, status: StatusOK, text: newSummary, fingerprint: writerFP, ftsRows: 1}
	case "ok-same-text":
		return summaryRow{exists: true, status: StatusOK, text: oldSummary, fingerprint: writerFP, ftsRows: 1, vector: hadVector}
	}
	// a failed attempt
	switch existing {
	case "none":
		return summaryRow{exists: true, status: StatusFailed, attempts: 1, fingerprint: writerFP, reason: "refused"}
	case "ok":
		return summaryRow{exists: true, status: StatusOK, text: oldSummary, fingerprint: "ollama|earlier|p1", ftsRows: 1, vector: hadVector}
	case "failed-same-summarizer":
		return summaryRow{exists: true, status: StatusFailed, attempts: 3, fingerprint: writerFP, reason: "refused"}
	default: // failed-other-summarizer
		return summaryRow{exists: true, status: StatusFailed, attempts: 1, fingerprint: writerFP, reason: "refused"}
	}
}

func readSummary(t *testing.T, st *Store, key string) summaryRow {
	t.Helper()
	var r summaryRow
	var id int64
	var text, reason sql.NullString
	err := st.DB().QueryRow(`SELECT id, status, text, attempts, fingerprint, fail_reason FROM summaries WHERE content_key=?`, key).
		Scan(&id, &r.status, &text, &r.attempts, &r.fingerprint, &reason)
	if err == sql.ErrNoRows {
		return r
	}
	if err != nil {
		t.Fatal(err)
	}
	r.exists, r.text, r.reason = true, text.String, reason.String
	r.ftsRows = scalar(t, st, `SELECT count(*) FROM summary_fts WHERE rowid=? AND text=?`, id, r.text)
	vec := scalar(t, st, `SELECT count(*) FROM summary_vec WHERE rowid=?`, id)
	emb := scalar(t, st, `SELECT count(*) FROM summary_embeds WHERE summary_id=?`, id)
	if vec != emb {
		t.Errorf("summary_vec has %d rows and summary_embeds %d for the summary", vec, emb)
	}
	r.vector = vec == 1
	return r
}

func TestSummaryWriteMatrix(t *testing.T) {
	// Full: 12 combinations after the exclusions; every pair of existing row
	// and write has its own outcome.
	m := matrixtest.Matrix{
		Name: "summary write by existing row",
		Dims: []matrixtest.Dim{
			{Name: "existing", Levels: []string{"none", "ok", "failed-same-summarizer", "failed-other-summarizer"}},
			{Name: "write", Levels: []string{"ok-new-text", "ok-same-text", "failed"}},
			{Name: "vector", Levels: []string{"absent", "present"}},
		},
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{
			{Reason: "only a finished summary has text, so only an existing ok row can have a vector",
				Match: func(c matrixtest.Combo) bool { return c.Is("vector", "present") && !c.Is("existing", "ok") }},
			{Reason: "the same text can only be written again over a row that has text",
				Match: func(c matrixtest.Combo) bool { return c.Is("write", "ok-same-text") && !c.Is("existing", "ok") }},
		},
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		ctx := context.Background()
		const key = "content-key"
		st := open(t)
		if err := st.EnsureVec(ctx, 4); err != nil {
			t.Fatal(err)
		}
		db := st.DB()
		switch c.Get("existing") {
		case "ok":
			if err := SummaryOK(ctx, db, key, SummaryFunction, "ollama|earlier|p1", oldSummary); err != nil {
				t.Fatal(err)
			}
		case "failed-same-summarizer", "failed-other-summarizer":
			fp := writerFP
			if c.Is("existing", "failed-other-summarizer") {
				fp = "ollama|earlier|p1"
			}
			for i := 0; i < 2; i++ {
				if err := SummaryFail(ctx, db, key, SummaryFunction, fp, "timeout"); err != nil {
					t.Fatal(err)
				}
			}
		}
		if c.Is("vector", "present") {
			if _, err := db.Exec(`INSERT INTO summary_vec(rowid, embedding) SELECT id, ? FROM summaries WHERE content_key=?`, vecBytes([]float32{1, 2, 3, 4}), key); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO summary_embeds(summary_id, content_key, embed_fingerprint, embedded_at) SELECT id, content_key, 'efp', 't' FROM summaries WHERE content_key=?`, key); err != nil {
				t.Fatal(err)
			}
		}

		var err error
		switch c.Get("write") {
		case "ok-new-text":
			err = SummaryOK(ctx, db, key, SummaryFunction, writerFP, newSummary)
		case "ok-same-text":
			err = SummaryOK(ctx, db, key, SummaryFunction, writerFP, oldSummary)
		default:
			err = SummaryFail(ctx, db, key, SummaryFunction, writerFP, "refused")
		}
		if err != nil {
			t.Fatal(err)
		}

		want := expectedSummary(c.Get("existing"), c.Get("write"), c.Is("vector", "present"))
		if got := readSummary(t, st, key); got != want {
			t.Errorf("stored summary\n got %+v\nwant %+v", got, want)
		}
		thenCount(t, st, 1, "summaries rows of the key", `SELECT count(*) FROM summaries WHERE content_key=?`, key)
		thenCount(t, st, want.ftsRows, "summary_fts rows in all", `SELECT count(*) FROM summary_fts`)
	})
}
