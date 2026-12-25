package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"sort"

	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

// similar is the code nearest to one symbol by stored vector: duplicate
// detection before a refactor. It compares the vectors the index already holds
// (no embedder call), so it works offline.

const (
	similarSchema = "code-similar/1"
	similarUsage  = "similar: usage: similar SYMBOL [--k N] [--path TEXT|GLOB|re:REGEX] [--same-file] [--json]   (N >= 1)"
)

type similarHit struct {
	SymbolID  int64   `json:"symbol_id"`
	Qualified string  `json:"qualified_name"`
	Kind      string  `json:"kind"`
	Path      string  `json:"path"`
	Line      int     `json:"line"`
	Score     float64 `json:"score"`    // 1 - L2 distance, as search scores vectors
	Distance  float64 `json:"distance"` // L2 distance of the closest chunk pair
}

type similarDoc struct {
	Schema     string       `json:"schema"`
	Symbol     symRef       `json:"symbol"`
	Chunks     int          `json:"chunks"`   // the symbol's own embedded chunks compared
	Compared   int          `json:"compared"` // stored vectors scanned (per own chunk)
	SameFile   bool         `json:"same_file"`
	Hits       []similarHit `json:"hits"`
	More       int          `json:"more"` // matches beyond --k
	StaleFiles int          `json:"stale_files"`
}

// nearestChunks is the closest distance from any of own to each other stored
// chunk, among the knn nearest of each (knn <= 0: every chunk), and how many
// vectors one scan compared.
func nearestChunks(ctx context.Context, db *sql.DB, own [][]float32, skip map[int64]bool, knn int) (map[int64]float64, int, error) {
	out := map[int64]float64{}
	compared := 0
	for _, v := range own {
		near, scanned, err := store.NearestScanned(ctx, db, store.ChunkVecTable, v, knn, store.VecFilter{})
		if err != nil {
			return nil, 0, err
		}
		compared = max(compared, scanned)
		for _, n := range near {
			if skip[n.ID] {
				continue
			}
			if d, seen := out[n.ID]; !seen || n.Distance < d {
				out[n.ID] = n.Distance
			}
		}
	}
	return out, compared, nil
}

// similarTargets maps chunks to the symbols they belong to, drops the symbol
// itself, its file (unless sameFile) and files the path filter refuses, keeps the
// closest chunk of each symbol and orders by distance, then path and line.
func similarTargets(ctx context.Context, db *sql.DB, dist map[int64]float64, self symRow, sameFile bool, keep func(string) bool) ([]similarHit, error) {
	best := map[int64]*similarHit{}
	for id, d := range dist {
		var sid int64
		var qn, kind, path string
		var line int
		err := db.QueryRowContext(ctx, `SELECT s.id, s.qualified_name, s.kind, f.path, s.start_line + 1
FROM chunks c JOIN symbols s ON c.target_kind = 'symbol' AND s.id = c.target_id JOIN files f ON f.id = s.file_id WHERE c.id = ?`, id).Scan(&sid, &qn, &kind, &path, &line)
		if err == sql.ErrNoRows {
			continue // a file chunk, or a chunk whose symbol is gone
		}
		if err != nil {
			return nil, err
		}
		if sid == self.ID || (!sameFile && path == self.Path) || !keep(path) {
			continue
		}
		if h := best[sid]; h == nil || d < h.Distance {
			best[sid] = &similarHit{SymbolID: sid, Qualified: qn, Kind: kind, Path: path, Line: line, Score: 1 - d, Distance: d}
		}
	}
	out := make([]similarHit, 0, len(best))
	for _, h := range best {
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.Distance != b.Distance:
			return a.Distance < b.Distance
		case a.Path != b.Path:
			return a.Path < b.Path
		case a.Line != b.Line:
			return a.Line < b.Line
		}
		return a.SymbolID < b.SymbolID
	})
	return out, nil
}

func cmdSimilar(args []string, out, errw io.Writer) int {
	fs := newFlags("similar", errw)
	k := fs.Int("k", 10, "most symbols returned")
	pathSub := fs.String("path", "", "only files whose path matches (same forms as search --path)")
	sameFile := fs.Bool("same-file", false, "also list symbols of the symbol's own file (excluded by default)")
	asJSON := fs.Bool("json", false, "print JSON (schema code-similar/1)")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 1 || *k < 1 {
		fmt.Fprintln(errw, similarUsage)
		return 2
	}
	keep, err := search.PathKeep(*pathSub)
	if err != nil {
		return fail(errw, "similar: %v", err)
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "similar: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	sym, ok := graphSymbol(ctx, st, root, "similar", pos[0], errw)
	if !ok {
		return 1
	}
	db := st.DB()
	total, _ := store.CountVectors(ctx, db, store.ChunkVecTable)
	if total == 0 {
		return fail(errw, "similar: no embeddings stored yet, so there is nothing to compare (run `code-index index --embed`, or enable embeddings in the config)")
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM chunks WHERE target_kind = 'symbol' AND target_id = ? ORDER BY id`, sym.ID)
	if err != nil {
		return fail(errw, "similar: %v", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	skip := map[int64]bool{}
	var vecs [][]float32
	for _, id := range ids {
		skip[id] = true
		if v, ok := store.ReadVector(ctx, db, store.ChunkVecTable, id); ok && len(v) > 0 {
			vecs = append(vecs, v)
		}
	}
	if len(vecs) == 0 {
		return fail(errw, "similar: %s has no embedded chunk yet (%d vectors are stored for other code; run `code-index index --embed`)", sym.Qualified, total)
	}
	knn := max(500, *k*50)
	dist, compared, err := nearestChunks(ctx, db, vecs, skip, knn)
	if err != nil {
		return fail(errw, "similar: %v", err)
	}
	hits, err := similarTargets(ctx, db, dist, sym, *sameFile, keep)
	if err == nil && len(hits) < *k && compared > knn {
		// the filters left too few of the nearest: compare against every vector
		if dist, _, err = nearestChunks(ctx, db, vecs, skip, 0); err == nil {
			hits, err = similarTargets(ctx, db, dist, sym, *sameFile, keep)
		}
	}
	if err != nil {
		return fail(errw, "similar: %v", err)
	}
	doc := similarDoc{Schema: similarSchema, Symbol: ref(sym), Chunks: len(vecs), Compared: compared, SameFile: *sameFile, Hits: []similarHit{}}
	if len(hits) > *k {
		doc.More = len(hits) - *k
		hits = hits[:*k]
	}
	doc.Hits = append(doc.Hits, hits...)
	nodes := []*walkNode{{gNode: gNode{Path: sym.Path}}}
	for _, h := range doc.Hits {
		nodes = append(nodes, &walkNode{gNode: gNode{Path: h.Path}})
	}
	doc.StaleFiles = staleCount(ctx, db, root, "symbol", nodes)
	if *asJSON {
		printJSON(out, doc)
		return 0
	}
	for _, h := range doc.Hits {
		fmt.Fprintf(out, "[%.3f] %s %s  %s:%d\n", h.Score, h.Kind, h.Qualified, h.Path, h.Line)
	}
	if len(doc.Hits) == 0 {
		why := "no other symbol has a stored vector"
		if !*sameFile {
			why = "no other symbol outside its own file has a stored vector (--same-file includes the file)"
		}
		fmt.Fprintf(errw, "similar: nothing near %s: %s\n", sym.Qualified, why)
	}
	if doc.More > 0 {
		fmt.Fprintf(out, "+%d more (raise --k)\n", doc.More)
	}
	fmt.Fprintf(out, "basis: %d chunk(s) of %s against %d stored vectors; score is 1 - L2 distance\n", doc.Chunks, sym.Qualified, doc.Compared)
	if doc.StaleFiles > 0 {
		fmt.Fprintf(out, "note: %d of these files changed since indexing; their vectors may not match the code\n", doc.StaleFiles)
	}
	return 0
}
