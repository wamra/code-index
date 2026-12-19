package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/vecmap"
)

// vectors exports a sample of the stored chunk vectors, reduced to a few
// dimensions by a principal component analysis, for a map of the index. It
// reads the index and writes nothing to it; the basis of the reduction is cached
// in <index folder>/vectors-basis.json so that `search --explain` projects the
// query and its hits into the same space.

const (
	vectorsSchema       = "vectors/1"
	defaultVectorsLimit = 20000
	maxVectorsLimit     = 200000
	vectorsFitRows      = 3000 // vectors the basis is fitted on
	vectorsLabelRunes   = 80
)

type vectorPoint struct {
	Key string    `json:"key"`
	V   []float64 `json:"v"`
	G   int       `json:"g"`
	K   int       `json:"k"`
	T   string    `json:"t"`
	TS  string    `json:"ts,omitempty"`
}

type vectorsDoc struct {
	Schema  string        `json:"schema"`
	Model   string        `json:"model"`
	Dims    int           `json:"dims"`
	Total   int           `json:"total"`
	Count   int           `json:"count"`
	Method  string        `json:"method"`
	OutDims int           `json:"out_dims"`
	Var     []float64     `json:"variance"`
	Groups  []string      `json:"groups"`
	Kinds   []string      `json:"kinds"`
	Points  []vectorPoint `json:"points"`
}

func cmdVectors(args []string, out, errw io.Writer) int {
	fs := newFlags("vectors", errw)
	asJSON := fs.Bool("json", false, "print the vectors/1 JSON")
	limit := fs.Int("limit", defaultVectorsLimit, "points to return (an evenly spread sample when the index holds more), at most 200000")
	dims := fs.Int("dims", 2, "dimensions of the projection, 1 to 32")
	if _, err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if *limit < 1 || *limit > maxVectorsLimit {
		fmt.Fprintf(errw, "vectors: --limit must be 1 to %d\n", maxVectorsLimit)
		return 2
	}
	if *dims < 1 || *dims > vecmap.MaxDims {
		fmt.Fprintf(errw, "vectors: --dims must be 1 to %d\n", vecmap.MaxDims)
		return 2
	}
	st, _, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "vectors: %v", err)
	}
	defer st.Close()
	doc, err := buildVectors(context.Background(), st, *limit, *dims, errw)
	if err != nil {
		return fail(errw, "vectors: %v", err)
	}
	if !*asJSON {
		fmt.Fprintf(out, "%d of %d vectors (%s), %d-dimensional projection, variance %v\n", doc.Count, doc.Total, doc.Model, doc.OutDims, doc.Var)
		return 0
	}
	enc := json.NewEncoder(out)
	if err := enc.Encode(doc); err != nil {
		return fail(errw, "vectors: %v", err)
	}
	return 0
}

// buildVectors scans chunk_vec in id order, twice at most: once to take the
// vectors the basis is fitted on (skipped when the cached basis fits this
// embedder and a vector count within 10% of the current one; it does not depend
// on limit or dims) and once to project the evenly spread
// sample. Only the fit rows and the projected points are kept in memory.
func buildVectors(ctx context.Context, st *store.Store, limit, dims int, errw io.Writer) (*vectorsDoc, error) {
	doc := &vectorsDoc{Schema: vectorsSchema, Method: "pca", Groups: []string{}, Kinds: []string{}, Points: []vectorPoint{}, Var: []float64{}}
	fp, _ := st.Meta(ctx, "embed_fingerprint")
	doc.Model = search.ShortFingerprint(fp)
	vd, err := st.VecDims(ctx)
	if err != nil {
		return nil, err
	}
	doc.Dims = vd
	db := st.DB()
	total, err := store.CountVectors(ctx, db, store.ChunkVecTable)
	if err != nil {
		return nil, err
	}
	doc.Total = total
	if total == 0 || vd == 0 {
		doc.OutDims = dims
		return doc, nil
	}
	count := min(limit, total)
	dir := filepath.Dir(st.Path())
	basis, ok := vecmap.Load(dir, fp)
	if !ok || !basis.Fresh(fp, total) || basis.Dims != vd {
		var rows [][]float32
		fitN := min(vectorsFitRows, total)
		i := 0
		err := store.ScanVectors(ctx, db, store.ChunkVecTable, store.VecFilter{}, func(r *store.VecRow) error {
			if len(r.Embedding) == 4*vd && vecmap.Pick(i, total, fitN) {
				rows = append(rows, store.DecodeVector(r.Embedding))
			}
			i++
			return ctx.Err()
		})
		if err != nil {
			return nil, err
		}
		if basis, err = vecmap.Fit(rows, vecmap.MaxDims, fp, total); err != nil {
			return nil, fmt.Errorf("projection: %w", err)
		}
		if err := basis.Save(dir); err != nil {
			fmt.Fprintf(errw, "vectors: warning: the projection basis could not be cached, search --explain will not place hits: %v\n", err)
		}
	}
	type point struct {
		id int64
		v  []float64
	}
	var pts []point
	i := 0
	err = store.ScanVectors(ctx, db, store.ChunkVecTable, store.VecFilter{}, func(r *store.VecRow) error {
		if vecmap.Pick(i, total, count) && len(r.Embedding) == 4*vd {
			if v := basis.Project(store.DecodeVector(r.Embedding), dims); v != nil {
				pts = append(pts, point{r.ID, v})
			}
		}
		i++
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	doc.OutDims = min(dims, len(basis.Components))
	doc.Var = basis.Variance[:doc.OutDims]

	// what each point is: language, kind, a label and the file's date
	type info struct {
		key, lang, kind, label, ts string
	}
	infos := map[int64]info{}
	for lo := 0; lo < len(pts); lo += 400 {
		hi := min(lo+400, len(pts))
		ph := make([]string, hi-lo)
		args := make([]any, hi-lo)
		for j := lo; j < hi; j++ {
			ph[j-lo], args[j-lo] = "?", pts[j].id
		}
		rows, err := db.QueryContext(ctx, `SELECT c.id, f.path, f.lang, COALESCE(s.kind, c.target_kind), COALESCE(s.qualified_name, ''), COALESCE(f.mtime, 0)
FROM chunks c JOIN files f ON f.id = c.file_id
LEFT JOIN symbols s ON c.target_kind = 'symbol' AND s.id = c.target_id
WHERE c.id IN (`+strings.Join(ph, ",")+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, mtime int64
			var path, lang, kind, qual string
			if err := rows.Scan(&id, &path, &lang, &kind, &qual, &mtime); err != nil {
				rows.Close()
				return nil, err
			}
			in := info{key: search.ItemID(path, orPath(qual, path)), lang: lang, kind: kind, label: orPath(qual, path)}
			if mtime > 0 {
				in.ts = time.Unix(0, mtime).UTC().Format("2006-01-02")
			}
			infos[id] = in
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	langs, kinds := map[string]bool{}, map[string]bool{}
	for _, p := range pts {
		if in, ok := infos[p.id]; ok {
			langs[in.lang], kinds[in.kind] = true, true
		}
	}
	doc.Groups, doc.Kinds = sortedSet(langs), sortedSet(kinds)
	gi, ki := indexOf(doc.Groups), indexOf(doc.Kinds)
	for _, p := range pts {
		in, ok := infos[p.id]
		if !ok {
			continue // the chunk is gone since the vector was read
		}
		doc.Points = append(doc.Points, vectorPoint{Key: in.key, V: p.v, G: gi[in.lang], K: ki[in.kind], T: capLabel(in.label), TS: in.ts})
	}
	doc.Count = len(doc.Points)
	return doc, nil
}

func orPath(qual, path string) string {
	if qual == "" {
		return path
	}
	return qual
}

func capLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > vectorsLabelRunes {
		return string(r[:vectorsLabelRunes-3]) + "..."
	}
	return s
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func indexOf(l []string) map[string]int {
	m := make(map[string]int, len(l))
	for i, s := range l {
		m[s] = i
	}
	return m
}
