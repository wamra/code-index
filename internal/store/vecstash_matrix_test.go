package store

import (
	"bytes"
	"context"
	"testing"

	"github.com/wamra/code-index/internal/matrixtest"
)

const (
	stashFP   = "provider|model|v1"
	stashTime = "2026-01-02T03:04:05Z"
)

// restoreOutcome is what RestoreVectors must leave behind for one pending
// chunk whose file has (or has not) a stashed vector.
type restoreOutcome struct {
	restored  int // vectors restored, as returned
	stashLeft int // rows left in vec_stash
}

// expectedRestore is the oracle of the restore matrix, from the doc comment
// of RestoreVectors and of the vec_stash table: a pending chunk gets back the
// stashed vector of its file and text hash when the stash was made with the
// current embedder; afterwards the stash of every file that is not failed is
// emptied unless keepAll is set; a vector of another size than chunk_vec is
// dropped instead of restored.
func expectedRestore(stash, status string, keepAll bool) restoreOutcome {
	var o restoreOutcome
	kept := keepAll || status == "failed"
	switch stash {
	case "none":
	case "matching":
		o.restored = 1
		if kept {
			o.stashLeft = 1
		}
	case "other-embedder":
		if kept {
			o.stashLeft = 1
		}
	case "wrong-size":
		// dropped while restoring, whatever the file's state
	}
	return o
}

func TestRestoreVectorsMatrix(t *testing.T) {
	// Full: 16 combinations; whether a stash row survives depends on all three conditions.
	m := matrixtest.Matrix{
		Name: "restore stashed vectors",
		Dims: []matrixtest.Dim{
			{Name: "stash", Levels: []string{"none", "matching", "other-embedder", "wrong-size"}},
			{Name: "file", Levels: []string{"ok", "failed"}},
			{Name: "keep-all", Levels: []string{"no", "yes"}},
		},
		Strategy: matrixtest.Full,
	}
	vec := []float32{1, 2, 3, 4}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		ctx := context.Background()
		keepAll := c.Is("keep-all", "yes")
		want := expectedRestore(c.Get("stash"), c.Get("file"), keepAll)

		st := open(t)
		givenVectors(t, st, 4, stashFP)
		givenFile(t, st.DB(), 1, "a.sh", c.Get("file"))
		givenChunk(t, st.DB(), 10, 1, "sha-of-text")
		fp, emb := stashFP, vecBytes(vec)
		switch c.Get("stash") {
		case "other-embedder":
			fp = "provider|another-model|v1"
		case "wrong-size":
			emb = emb[:8]
		}
		if !c.Is("stash", "none") {
			if _, err := st.DB().Exec(`INSERT INTO vec_stash(file_id, text_sha256, embed_fingerprint, embedded_at, embedding) VALUES (1,'sha-of-text',?,?,?)`, fp, stashTime, emb); err != nil {
				t.Fatal(err)
			}
		}

		n, err := st.RestoreVectors(ctx, keepAll)
		if err != nil {
			t.Fatal(err)
		}
		if n != want.restored {
			t.Errorf("restored %d vectors, want %d", n, want.restored)
		}
		thenCount(t, st, want.stashLeft, "rows left in the stash", `SELECT count(*) FROM vec_stash`)
		thenCount(t, st, want.restored, "chunks marked embedded as before",
			`SELECT count(*) FROM chunks WHERE id=10 AND embedded_at=? AND embed_fingerprint=?`, stashTime, stashFP)
		thenCount(t, st, 1-want.restored, "chunks still pending", `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`)
		thenCount(t, st, want.restored, "vectors of the chunk with its metadata",
			`SELECT count(*) FROM chunk_vec WHERE rowid=10 AND kind='file' AND lang='bash'`)
		if want.restored == 1 {
			var got []byte
			if err := st.DB().QueryRow(`SELECT embedding FROM chunk_vec WHERE rowid=10`).Scan(&got); err != nil || !bytes.Equal(got, vecBytes(vec)) {
				t.Errorf("restored vector = %v, %v", got, err)
			}
		}
	})
}

// The whole round trip a re-index makes: stash the vectors of a file's
// embedded chunks, rewrite the chunks under new ids, restore.
func TestStashThenRestoreKeepsTheVectorOfUnchangedText(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	db := st.DB()
	givenVectors(t, st, 4, stashFP)
	givenFile(t, db, 1, "a.sh", "ok")
	givenFile(t, db, 2, "b.sh", "ok")
	givenChunk(t, db, 1, 1, "same")
	givenChunk(t, db, 2, 1, "changes")
	givenChunk(t, db, 3, 1, "parked")
	givenChunk(t, db, 4, 1, "never-embedded")
	givenChunk(t, db, 5, 2, "other-file")
	givenEmbedded(t, db, 1, stashFP, stashTime, []float32{1, 0, 0, 0})
	givenEmbedded(t, db, 2, stashFP, stashTime, []float32{0, 1, 0, 0})
	givenEmbedded(t, db, 5, stashFP, stashTime, []float32{0, 0, 1, 0})
	if _, err := db.Exec(`UPDATE chunks SET embedded_at='failed' WHERE id=3`); err != nil {
		t.Fatal(err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := StashFileVectors(ctx, tx, 1); err != nil {
		t.Fatal(err)
	}
	if err := DeleteFileData(ctx, tx, 1, true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// only the embedded chunks of file 1 were stashed: not the parked one, not
	// the pending one, not the other file's
	thenCount(t, st, 2, "stashed vectors", `SELECT count(*) FROM vec_stash`)
	thenCount(t, st, 2, "stashed vectors of file 1", `SELECT count(*) FROM vec_stash WHERE file_id=1 AND text_sha256 IN ('same','changes')`)
	thenCount(t, st, 1, "vectors left in chunk_vec (the other file's)", `SELECT count(*) FROM chunk_vec`)

	// the re-index writes new chunk rows: one text is the same, one is new
	givenChunk(t, db, 21, 1, "same")
	givenChunk(t, db, 22, 1, "brand-new")
	n, err := st.RestoreVectors(ctx, false)
	if err != nil || n != 1 {
		t.Fatalf("restored %d, %v; want 1", n, err)
	}
	var got []byte
	if err := db.QueryRow(`SELECT embedding FROM chunk_vec WHERE rowid=21`).Scan(&got); err != nil || !bytes.Equal(got, vecBytes([]float32{1, 0, 0, 0})) {
		t.Errorf("vector of the unchanged text = %v, %v", got, err)
	}
	thenCount(t, st, 1, "pending chunks (the new text)", `SELECT count(*) FROM chunks WHERE embedded_at IS NULL AND id=22`)
	thenCount(t, st, 0, "stash rows after a finished run", `SELECT count(*) FROM vec_stash`)
}

// Without vector tables, or without a recorded embedder, there is nothing to restore.
func TestRestoreVectorsWithoutVectorsOrFingerprint(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	givenFile(t, st.DB(), 1, "a.sh", "ok")
	givenChunk(t, st.DB(), 1, 1, "sha")
	if _, err := st.DB().Exec(`INSERT INTO vec_stash VALUES (1,'sha','','t',?)`, vecBytes([]float32{1, 2, 3, 4})); err != nil {
		t.Fatal(err)
	}
	// an index without vector tables has nothing to restore into, and must
	// not throw the stash away either
	if n, err := st.RestoreVectors(ctx, false); n != 0 || err != nil {
		t.Errorf("no vector table: %d, %v", n, err)
	}
	thenCount(t, st, 1, "stash rows kept without vector tables", `SELECT count(*) FROM vec_stash`)
	if err := st.EnsureVec(ctx, 4); err != nil {
		t.Fatal(err)
	}
	thenCount(t, st, 1, "stash rows", `SELECT count(*) FROM vec_stash`)
	if n, err := st.RestoreVectors(ctx, true); n != 0 || err != nil {
		t.Errorf("no fingerprint: %d, %v", n, err)
	}
	thenCount(t, st, 1, "stash rows kept", `SELECT count(*) FROM vec_stash`)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := st.RestoreVectors(cancelled, false); err == nil {
		t.Error("a cancelled restore reported success")
	}
	thenCount(t, st, 1, "stash rows after a cancelled restore", `SELECT count(*) FROM vec_stash`)
}
