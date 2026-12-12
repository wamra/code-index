// Command mkvec0 writes the legacy-vec0 fixtures of internal/store. It must be
// built inside a checkout of code-index v3.1.1 (the last release that stores
// vectors in sqlite-vec vec0 tables), because it opens the index with that
// release's store package:
//
//	git archive v3.1.1 | tar -x -C /tmp/v311
//	mkdir /tmp/v311/internal/mkvec0 && cp this-file /tmp/v311/internal/mkvec0/main.go
//	cd /tmp/v311 && go run ./internal/mkvec0 small  OUT.db   # an index made by `code-index index --embed`; adds summaries and dead slots
//	cd /tmp/v311 && go run ./internal/mkvec0 multi  OUT.db   # a generated index: three vec0 chunks, deleted slots
//
// "small" expects OUT.db to exist already: the index that v3.1.1 wrote for a
// few files with embeddinggemma (768 dimensions). It adds summaries with their
// vectors and deletes a few chunk vectors. "multi" builds a database of
// 4 dimensions with 2,300 chunk vectors (every 5th deleted, 40 re-inserted)
// and 1,100 summary vectors. Both print the digest lines of the vectors as
// the vec0 module returns them; the tests carry those lines.
//
// "knn-small" and "knn-multi" only print the KNN answers (see knn).
//
// Compress the result with gzip -9 into testdata/legacy-vec0-small.db.gz and
// legacy-vec0-multi.db.gz.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"strings"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/store"
)

func vb(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(x))
	}
	return b
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	mode, path := os.Args[1], os.Args[2]
	st, err := store.Open(path)
	must(err)
	ctx := context.Background()
	db := st.DB()
	switch mode {
	case "knn-small", "knn-multi":
		knn(db, strings.TrimPrefix(mode, "knn-"))
		return
	case "small":
		small(ctx, st, db)
	case "big":
		big(ctx, st, db)
	case "multi":
		multi(ctx, st, db)
	}
	digest(db, "chunk_vec", true)
	digest(db, "summary_vec", false)
	must(st.Close())
}

func small(ctx context.Context, st *store.Store, db *sql.DB) {
	fp, err := st.Meta(ctx, "embed_fingerprint")
	must(err)
	rows, err := db.Query(`SELECT id FROM chunks ORDER BY id`)
	must(err)
	var chunkIDs []int64
	for rows.Next() {
		var id int64
		must(rows.Scan(&id))
		chunkIDs = append(chunkIDs, id)
	}
	rows.Close()
	// summaries (with vectors) for the first six chunks
	for i, id := range chunkIDs[:6] {
		key := fmt.Sprintf("fixture-key-%d", i)
		text := fmt.Sprintf("summary %d of the fixture chunk: it takes a lock and returns", i)
		must(store.SummaryOK(ctx, db, key, "function", "fixture", text))
		_, err := db.Exec(`UPDATE chunks SET summary_key=? WHERE id=?`, key, id)
		must(err)
		var sid int64
		must(db.QueryRow(`SELECT id FROM summaries WHERE content_key=?`, key).Scan(&sid))
		_, err = db.Exec(`INSERT INTO summary_vec(rowid, embedding) VALUES (?,?)`, sid, vb(embedtest.Vector(text, 768)))
		must(err)
		_, err = db.Exec(`INSERT OR REPLACE INTO summary_embeds(summary_id, content_key, embed_fingerprint, embedded_at) VALUES (?,?,?,?)`, sid, key, fp, "2026-12-11T00:00:00Z")
		must(err)
	}
	// dead slots: three chunk vectors are removed and their chunks go back to pending
	for _, id := range []int64{chunkIDs[2], chunkIDs[7], chunkIDs[11]} {
		_, err := db.Exec(`DELETE FROM chunk_vec WHERE rowid=?`, id)
		must(err)
		_, err = db.Exec(`UPDATE chunks SET embedded_at=NULL, embed_fingerprint=NULL WHERE id=?`, id)
		must(err)
	}
}

func multi(ctx context.Context, st *store.Store, db *sql.DB) {
	const dims = 4
	must(st.EnsureVec(ctx, dims))
	r := rand.New(rand.NewSource(11))
	mk := func() []float32 {
		v := make([]float32, dims)
		for i := range v {
			v[i] = float32(r.NormFloat64())
		}
		return v
	}
	kinds := []string{"function", "method", "struct", "typeparameter", "a-kind-longer-than-12-bytes"}
	langs := []string{"go", "bash", "powershell", "typescript-react-long"}
	ins := func(i int) {
		_, err := db.Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?,?,?,?)`,
			i, vb(mk()), store.MetaText(kinds[i%len(kinds)]), store.MetaText(langs[i%len(langs)]))
		must(err)
	}
	for i := 1; i <= 2300; i++ {
		ins(i)
	}
	for i := 5; i <= 2300; i += 5 {
		_, err := db.Exec(`DELETE FROM chunk_vec WHERE rowid=?`, i)
		must(err)
	}
	for i := 5; i <= 200; i += 5 { // 40 rows come back and take the freed slots
		ins(i)
	}
	for i := 1; i <= 1100; i++ {
		_, err := db.Exec(`INSERT INTO summary_vec(rowid, embedding) VALUES (?,?)`, i, vb(mk()))
		must(err)
	}
	for i := 3; i <= 1100; i += 7 {
		_, err := db.Exec(`DELETE FROM summary_vec WHERE rowid=?`, i)
		must(err)
	}
}

// digest prints the rows of the vec0 table in rowid order as the vec0 module
// returns them: the line format of the test's digest, then count and sha256.
func digest(db *sql.DB, table string, meta bool) {
	q := `SELECT rowid, embedding FROM ` + table + ` ORDER BY rowid`
	if meta {
		q = `SELECT rowid, embedding, kind, lang FROM ` + table + ` ORDER BY rowid`
	}
	rows, err := db.Query(q)
	must(err)
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id int64
		var emb []byte
		var kind, lang sql.NullString
		if meta {
			must(rows.Scan(&id, &emb, &kind, &lang))
		} else {
			must(rows.Scan(&id, &emb))
		}
		s := sha256.Sum256(emb)
		lines = append(lines, fmt.Sprintf("%d %s %s %s\n", id, hex.EncodeToString(s[:]), kind.String, lang.String))
	}
	must(rows.Err())
	sort.Strings(lines)
	h := sha256.New()
	h.Write([]byte(strings.Join(lines, "")))
	fmt.Printf("%s: rows=%d digest=%s\n", table, len(lines), hex.EncodeToString(h.Sum(nil)))
}

// knn prints the vec0 KNN answers the tests compare Nearest with: ids and
// distances (float32 as vec0 gives them) of the ten nearest rows to a fixed
// query, unfiltered, filtered by kind and filtered by lang, and of summary_vec.
// "small" queries with the hashed bag-of-words vector of a phrase (768
// dimensions), "multi" with a vector from a seeded generator (4 dimensions).
func knn(db *sql.DB, which string) {
	var q []float32
	if which == "small" {
		q = embedtest.Vector("acquire the lock then release it", 768)
	} else {
		r := rand.New(rand.NewSource(99))
		q = make([]float32, 4)
		for i := range q {
			q[i] = float32(r.NormFloat64())
		}
	}
	run := func(name, sqlText string, args ...any) {
		rows, err := db.Query(sqlText, append([]any{vb(q)}, args...)...)
		must(err)
		defer rows.Close()
		fmt.Printf("KNN %s %s:", which, name)
		for rows.Next() {
			var id int64
			var d float64
			must(rows.Scan(&id, &d))
			fmt.Printf(" %d:%g", id, d)
		}
		fmt.Println()
	}
	base := `SELECT rowid, distance FROM chunk_vec WHERE embedding MATCH ? AND k = 10`
	run("all", base)
	if which == "small" {
		run("kind=function", base+` AND kind = ?`, "function")
		run("lang=go", base+` AND lang = ?`, "go")
	} else {
		run("kind=typeparamete", base+` AND kind = ?`, store.MetaText("typeparameter"))
		run("lang=go", base+` AND lang = ?`, "go")
	}
	run("summaries", `SELECT rowid, distance FROM summary_vec WHERE embedding MATCH ? AND k = 10`)
}

// big fills chunk_vec with N (default 100000) vectors of 768 dimensions and
// summary_vec with N/10, in transactions, for timing the conversion at scale
// (not a committed fixture: it is 300 MB). N comes from the environment
// variable BIG_N.
func big(ctx context.Context, st *store.Store, db *sql.DB) {
	const dims = 768
	n := 100000
	if s := os.Getenv("BIG_N"); s != "" {
		fmt.Sscan(s, &n)
	}
	must(st.EnsureVec(ctx, dims))
	r := rand.New(rand.NewSource(5))
	mk := func() []float32 {
		v := make([]float32, dims)
		for i := range v {
			v[i] = float32(r.NormFloat64())
		}
		return v
	}
	fill := func(table string, count int, meta bool) {
		for start := 1; start <= count; start += 5000 {
			tx, err := db.Begin()
			must(err)
			for i := start; i < start+5000 && i <= count; i++ {
				if meta {
					_, err = tx.Exec(`INSERT INTO `+table+`(rowid, embedding, kind, lang) VALUES (?,?,?,?)`, i, vb(mk()), "function", "go")
				} else {
					_, err = tx.Exec(`INSERT INTO `+table+`(rowid, embedding) VALUES (?,?)`, i, vb(mk()))
				}
				must(err)
			}
			must(tx.Commit())
		}
	}
	fill("chunk_vec", n, true)
	fill("summary_vec", n/10, false)
}
