package embed_test

import (
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/store"
)

// An index that loses a table (a damaged or hand-edited file) stops the drain
// with the database's error. What was committed before stays, the batch in
// hand is rolled back whole, and nothing is parked as failed: the chunks are
// not at fault.
func TestDrainOnAnIndexThatLosesATable(t *testing.T) {
	const n = 3
	cases := []struct {
		name string
		// dropBefore is dropped before the drain; dropDuring when the embedder
		// is first asked for a text that matches duringText.
		dropBefore, dropDuring string
		duringText             func(string) bool
		wantChunks             int // chunks embedded and reported
		wantUsage              int // items counted against the day
	}{
		{name: "meta before the drain", dropBefore: "meta"},
		{name: "symbols before the drain", dropBefore: "symbols"},
		{name: "chunk_vec while the chunks are embedded", dropDuring: "chunk_vec", duringText: isChunkText, wantUsage: n},
		{name: "summaries before the drain", dropBefore: "summaries", wantChunks: n, wantUsage: n},
		{name: "summary_vec while the summaries are embedded", dropDuring: "summary_vec",
			duringText: func(s string) bool { return strings.HasPrefix(s, "summary number ") }, wantChunks: n, wantUsage: 2 * n},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := boundedCtx(t)
			st := newStore(t, n)
			givenUsedSummaries(t, st, n)
			if c.dropBefore != "" {
				if _, err := st.DB().Exec(`DROP TABLE ` + c.dropBefore); err != nil {
					t.Fatal(err)
				}
			}
			dropped := false
			e := &scripted{dims: 4, fail: func(texts []string) error {
				if c.dropDuring == "" || dropped || !c.duringText(texts[0]) {
					return nil
				}
				dropped = true
				_, err := st.DB().Exec(`DROP TABLE ` + c.dropDuring)
				return err
			}}

			res, err := embed.DrainAll(ctx, st, e, embed.Opts{Summaries: true, Now: fixedDay})

			lost := c.dropBefore + c.dropDuring
			if err == nil || !strings.Contains(err.Error(), "no such table: "+lost) {
				t.Fatalf("err = %v, want the missing table %s", err, lost)
			}
			if res.Chunks != c.wantChunks || res.Summaries != 0 {
				t.Errorf("result = %+v, want %d chunks and no summaries", res, c.wantChunks)
			}
			if lost == "symbols" || lost == "meta" {
				return // the remaining checks read through the lost table
			}
			if lost == "chunk_vec" {
				// thenChunkStates also counts the vectors, which are gone with the table
				if pending := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`); pending != n {
					t.Errorf("%d chunk(s) pending, want all %d: the batch was rolled back", pending, n)
				}
			} else {
				thenChunkStates(t, st, c.wantChunks, 0, n-c.wantChunks)
			}
			if got := count(t, st, `SELECT count(*) FROM summary_embeds`); got != 0 {
				t.Errorf("summary_embeds holds %d row(s) of a batch that was not committed", got)
			}
			// a batch counts against the day once it is sent, committed or not
			if used, uerr := store.UsageToday(ctx, st.DB(), store.UsageEmbed, fixedDay()); uerr != nil || used != c.wantUsage {
				t.Errorf("usage of the day = %d, %v; want %d", used, uerr, c.wantUsage)
			}
		})
	}
}
