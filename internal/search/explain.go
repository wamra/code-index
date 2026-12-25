package search

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/vecmap"
)

// Explain records how one search ran, for `search --json --explain`. Set
// Opts.Explain to a new Explain before Run; every method is safe on a nil
// pointer, so the search code calls them unconditionally and a plain search
// pays nothing. It changes no ranking: it only watches the legs, their timing
// and the lists they return.

// ExplainSchema is the schema string of the explain object.
const ExplainSchema = "search-explain/1"

// maxExplainCandidates caps the candidates the explain object lists.
const maxExplainCandidates = 200

// Explain is the recorder; Build turns it into an ExplainDoc.
type Explain struct {
	reason   string
	routeMS  float64
	legs     []*legRun
	qvec     []float32
	embed    *ExplainEmbed
	embedFP  string
	fuseMS   float64
	ranked   []cand
	hitCands []cand
	hydrate  float64
	rows     map[string]int // rows a vector scan compared, by table
	rrfK     int            // search.rrf_k in force
	stale    bool           // set when the fts leg fused chunk and summary text
}

type legRun struct {
	id      string // name, fts, body, vector, summary_vector
	ms      float64
	cands   []cand
	scanned string // table counted for rows_in
	note    string
}

// ExplainEmbed is the query embedding.
type ExplainEmbed struct {
	Model string  `json:"model"`
	Dims  int     `json:"dims"`
	MS    float64 `json:"ms"`
	OK    bool    `json:"ok"`
	Error string  `json:"error"`
}

// ExplainStage is one step of the search.
type ExplainStage struct {
	ID      string  `json:"id"`
	Label   string  `json:"label"`
	MS      float64 `json:"ms"`
	RowsIn  int     `json:"rows_in"`
	RowsOut int     `json:"rows_out"`
	Note    string  `json:"note"`
}

// ExplainLeg describes one leg that ran.
type ExplainLeg struct {
	ID             string `json:"id"`
	Metric         string `json:"metric"`
	HigherIsBetter bool   `json:"higher_is_better"`
	Scanned        int    `json:"scanned"`
	Candidates     int    `json:"candidates"`
}

// ExplainLegHit is what one leg said about one hit: its rank in the leg, its
// own number, and for the vector legs the cosine to the query.
type ExplainLegHit struct {
	Rank   int      `json:"rank"`
	Raw    float64  `json:"raw"`
	Cosine *float64 `json:"cosine,omitempty"`
}

// ExplainHit is one hit or candidate.
type ExplainHit struct {
	Key   string                   `json:"key"`
	Rank  int                      `json:"rank"`
	Score float64                  `json:"score"`
	Legs  map[string]ExplainLegHit `json:"legs"`
	XY    []float64                `json:"xy,omitempty"`
}

// ExplainCosine holds the cosines between the query and the hits that have a
// stored vector, in rank order.
type ExplainCosine struct {
	Keys   []string    `json:"keys"`
	Query  []float64   `json:"query"`
	Matrix [][]float64 `json:"matrix"`
}

// ExplainTerms holds the cosine of each query term, embedded on its own, to
// the hits of ExplainCosine.
type ExplainTerms struct {
	Terms  []string    `json:"terms"`
	Matrix [][]float64 `json:"matrix"`
	MS     float64     `json:"ms"`
}

// ExplainDoc is the explain object (search-explain/1).
type ExplainDoc struct {
	Schema     string         `json:"schema"`
	Mode       string         `json:"mode"`
	Route      string         `json:"route"`
	Reason     string         `json:"reason"`
	TotalMS    float64        `json:"total_ms"`
	Embed      *ExplainEmbed  `json:"embed,omitempty"`
	Normalized *bool          `json:"normalized,omitempty"`
	Stages     []ExplainStage `json:"stages"`
	Edges      [][2]string    `json:"edges"`
	Legs       []ExplainLeg   `json:"legs"`
	Hits       []ExplainHit   `json:"hits"`
	Candidates []ExplainHit   `json:"candidates"`
	QueryXY    []float64      `json:"query_xy,omitempty"`
	Cosine     *ExplainCosine `json:"cosine,omitempty"`
	Terms      *ExplainTerms  `json:"terms,omitempty"`

	hitVecs [][]float32 // vectors behind Cosine.Keys
}

func ms(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/10) / 100 }

func (x *Explain) begin() time.Time {
	if x == nil {
		return time.Time{}
	}
	return time.Now()
}

// setReason records the one-line reason of the route.
func (x *Explain) setReason(format string, a ...any) {
	if x != nil {
		x.reason = fmt.Sprintf(format, a...)
	}
}

func (x *Explain) routed(start time.Time) {
	if x != nil {
		x.routeMS = ms(time.Since(start))
	}
}

// leg records the candidates of a leg that ran.
func (x *Explain) leg(id string, start time.Time, cands []cand, scanned, note string) {
	if x == nil || (len(cands) == 0 && (id == "body" || id == "summary_vector" || id == "centrality")) {
		return // a leg that is often switched off or empty is listed only when it found something
	}
	x.legs = append(x.legs, &legRun{id: id, ms: ms(time.Since(start)), cands: cands, scanned: scanned, note: note})
}

// scanned notes how many rows a scan of table compared.
func (x *Explain) scanned(table string, n int) {
	if x == nil {
		return
	}
	if x.rows == nil {
		x.rows = map[string]int{}
	}
	x.rows[table] = n
}

// fused adds the time of one rank fusion pass.
func (x *Explain) fused(start time.Time) {
	if x != nil {
		x.fuseMS = math.Round((x.fuseMS+ms(time.Since(start)))*100) / 100
	}
}

// summaryText notes that the full-text leg also fused summary text.
func (x *Explain) summaryText() {
	if x != nil {
		x.stale = true
	}
}

func (x *Explain) embedDone(e provider.Embedder, d time.Duration, v []float32, err error) {
	if x == nil {
		return
	}
	em := &ExplainEmbed{MS: ms(d), OK: err == nil}
	if e != nil {
		em.Model, em.Dims = ShortFingerprint(e.Fingerprint()), e.Dims()
	}
	if err != nil {
		em.Error = err.Error()
	} else {
		x.qvec = v
		em.Dims = len(v)
	}
	x.embed = em
}

// ShortFingerprint is "provider|model|dims" of an embedder fingerprint.
func ShortFingerprint(fp string) string {
	p := strings.Split(fp, "|")
	if len(p) > 3 {
		p = p[:3]
	}
	return strings.Join(p, "|")
}

// setRanked records the fused list the hits are cut from.
func (x *Explain) setRanked(c []cand, rrfK int) {
	if x != nil {
		x.ranked, x.rrfK = c, rrfK
	}
}

func (x *Explain) hit(c cand) {
	if x != nil {
		x.hitCands = append(x.hitCands, c)
	}
}

func (x *Explain) hydrated(start time.Time) {
	if x != nil {
		x.hydrate = ms(time.Since(start))
	}
}

// ExplainKey names a hit the same way in the explain object and in
// `vectors --json`: ItemID for a symbol or file (path::qualified, or the path),
// path:start-end for a window of body text.
func (h Hit) ExplainKey() string {
	if h.TargetKind == "text" {
		return h.Qualified
	}
	return h.ID()
}

// ChunkKey is ExplainKey of a symbol or file known by its path and qualified
// name.
func ChunkKey(path, qualified string) string { return ItemID(path, qualified) }

func legMeta(id string, fused bool) (metric string, higher bool) {
	switch id {
	case "vector", "summary_vector":
		return "l2", false
	case "centrality":
		return "fan_in", true
	}
	if fused {
		return "rrf", true
	}
	return "bm25", false
}

func legLabel(id string) string {
	switch id {
	case "name":
		return "Name (trigram)"
	case "fts":
		return "Full text"
	case "body":
		return "Body text"
	case "vector":
		return "Vector scan"
	case "summary_vector":
		return "Summary vectors"
	case "centrality":
		return "Call-graph fan-in"
	}
	return id
}

// rawOf is the leg's own number for a candidate score.
func rawOf(id string, score float64, fused bool) float64 {
	switch id {
	case "vector", "summary_vector":
		return 1 - score
	case "centrality":
		return score
	}
	if fused {
		return score
	}
	return -score
}

func r4(x float64) float64 { return math.Round(x*1e6) / 1e6 }

// Build assembles the explain object after the search ran: hits are what Run
// returned (in order), total how long Run took. st is the index searched, dir
// the folder of its database (where the projection basis may be cached), embedder
// the one the query was embedded with (nil when none).
func (x *Explain) Build(ctx context.Context, st *store.Store, mode, route string, hits []Hit, total time.Duration) *ExplainDoc {
	db := st.DB()
	d := &ExplainDoc{Schema: ExplainSchema, Mode: mode, Route: route, Reason: x.reason, TotalMS: ms(total), Embed: x.embed,
		Stages: []ExplainStage{}, Edges: [][2]string{}, Legs: []ExplainLeg{}, Hits: []ExplainHit{}, Candidates: []ExplainHit{}}
	counts := map[string]int{}
	count := func(table string) int {
		if n, ok := x.rows[table]; ok {
			return n // a vector scan counted the rows it compared
		}
		if n, ok := counts[table]; ok {
			return n
		}
		n := 0
		switch table {
		case store.ChunkVecTable, store.SummaryVecTable:
			n, _ = store.CountVectors(ctx, db, table)
		default:
			_ = db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n)
		}
		counts[table] = n
		return n
	}

	// stages and edges, in execution order
	d.Stages = append(d.Stages, ExplainStage{ID: "route", Label: "Route", MS: x.routeMS, Note: route})
	embedStage := x.embed != nil
	if embedStage {
		note := ""
		if !x.embed.OK {
			note = "failed: " + x.embed.Error
		}
		out := 0
		if x.embed.OK {
			out = 1
		}
		d.Stages = append(d.Stages, ExplainStage{ID: "embed", Label: "Embed query", MS: x.embed.MS, RowsIn: 1, RowsOut: out, Note: note})
		d.Edges = append(d.Edges, [2]string{"route", "embed"})
	}
	fusedLegs := 0
	for _, l := range x.legs {
		fused := (l.id == "fts" && x.stale)
		metric, higher := legMeta(l.id, fused)
		scanned := count(l.scanned)
		d.Legs = append(d.Legs, ExplainLeg{ID: l.id, Metric: metric, HigherIsBetter: higher, Scanned: scanned, Candidates: len(l.cands)})
		note := l.note
		if note == "" {
			note = metric
		}
		d.Stages = append(d.Stages, ExplainStage{ID: "leg:" + l.id, Label: legLabel(l.id), MS: l.ms, RowsIn: scanned, RowsOut: len(l.cands), Note: note})
		from := "route"
		if (l.id == "vector" || l.id == "summary_vector") && embedStage {
			from = "embed"
		}
		d.Edges = append(d.Edges, [2]string{from, "leg:" + l.id}, [2]string{"leg:" + l.id, "fuse"})
		fusedLegs += len(l.cands)
	}
	note := fmt.Sprintf("RRF k=%d", x.rrfK)
	if len(x.legs) <= 1 {
		note = "one leg: its own order"
	}
	d.Stages = append(d.Stages,
		ExplainStage{ID: "fuse", Label: "Rank fusion", MS: x.fuseMS, RowsIn: fusedLegs, RowsOut: len(x.ranked), Note: note},
		ExplainStage{ID: "hydrate", Label: "Load rows", MS: x.hydrate, RowsIn: len(x.ranked), RowsOut: len(hits), Note: "filters, duplicate windows, cut to k"})
	d.Edges = append(d.Edges, [2]string{"fuse", "hydrate"})

	// per-leg lookup of rank and raw by candidate key
	type pos struct {
		rank int
		raw  float64
	}
	lookup := map[string]map[string]pos{}
	for _, l := range x.legs {
		m := map[string]pos{}
		fused := l.id == "fts" && x.stale
		for i, c := range l.cands {
			if _, ok := m[c.key()]; !ok {
				m[c.key()] = pos{i + 1, r4(rawOf(l.id, c.score, fused))}
			}
		}
		lookup[l.id] = m
	}
	legsOf := func(c cand) map[string]ExplainLegHit {
		out := map[string]ExplainLegHit{}
		for _, l := range x.legs {
			if p, ok := lookup[l.id][c.key()]; ok {
				out[l.id] = ExplainLegHit{Rank: p.rank, Raw: p.raw}
			}
		}
		return out
	}

	// candidates: the fused list before the cut to k
	for i, c := range x.ranked {
		if i >= maxExplainCandidates {
			break
		}
		key, ok := candKey(ctx, db, c)
		if !ok {
			continue
		}
		d.Candidates = append(d.Candidates, ExplainHit{Key: key, Rank: i + 1, Score: r4(c.score), Legs: legsOf(c)})
	}
	for i, h := range hits {
		eh := ExplainHit{Key: h.ExplainKey(), Rank: i + 1, Score: r4(h.Score), Legs: map[string]ExplainLegHit{}}
		if i < len(x.hitCands) {
			eh.Legs = legsOf(x.hitCands[i])
		}
		d.Hits = append(d.Hits, eh)
	}

	// vectors: cosines, projection
	x.vectorFacts(ctx, st, d)
	if x.qvec == nil {
		return d
	}
	var basis *vecmap.Basis
	fp, _ := st.Meta(ctx, "embed_fingerprint")
	if b, ok := vecmap.Load(filepath.Dir(st.Path()), fp); ok && b.Dims == len(x.qvec) {
		basis = b
		d.QueryXY = b.Project(x.qvec, 2)
	}
	cos := &ExplainCosine{Keys: []string{}, Query: []float64{}}
	for i, h := range hits {
		if i >= len(x.hitCands) {
			break
		}
		c := x.hitCands[i]
		if c.kind != "symbol" && c.kind != "file" {
			continue
		}
		v, ok := bestChunkVector(ctx, db, c, x.qvec)
		lh := d.Hits[i].Legs
		if sv, found := lh["summary_vector"]; found {
			if v2, ok2 := bestSummaryVector(ctx, db, c, x.qvec); ok2 {
				cs := r4(cosine(x.qvec, v2))
				sv.Cosine = &cs
				lh["summary_vector"] = sv
			}
		}
		if !ok {
			continue
		}
		cs := r4(cosine(x.qvec, v))
		if vh, found := lh["vector"]; found {
			vh.Cosine = &cs
			lh["vector"] = vh
		}
		if basis != nil {
			d.Hits[i].XY = basis.Project(v, 2)
		}
		cos.Keys = append(cos.Keys, h.ExplainKey())
		cos.Query = append(cos.Query, cs)
		d.hitVecs = append(d.hitVecs, v)
	}
	if len(cos.Keys) > 0 {
		for i := range d.hitVecs {
			row := make([]float64, len(d.hitVecs))
			for j := range d.hitVecs {
				row[j] = r4(cosine(d.hitVecs[i], d.hitVecs[j]))
			}
			cos.Matrix = append(cos.Matrix, row)
		}
		d.Cosine = cos
	}
	return d
}

// vectorFacts sets whether the stored vectors are unit length, measured on a
// sample.
func (x *Explain) vectorFacts(ctx context.Context, st *store.Store, d *ExplainDoc) {
	rows, err := st.DB().QueryContext(ctx, `SELECT embedding FROM chunk_vec LIMIT 64`)
	if err != nil {
		return
	}
	defer rows.Close()
	n, ok := 0, true
	for rows.Next() {
		var b []byte
		if rows.Scan(&b) != nil {
			return
		}
		var s float64
		for _, f := range store.DecodeVector(b) {
			s += float64(f) * float64(f)
		}
		n++
		if math.Abs(math.Sqrt(s)-1) > 1e-3 {
			ok = false
		}
	}
	if n > 0 {
		d.Normalized = &ok
	}
}

// Terms embeds each term of the query on its own and adds the cosine of each
// to the hits of the explain object's cosine block.
func (d *ExplainDoc) AddTerms(ctx context.Context, e provider.Embedder, query string) {
	if d.Cosine == nil || e == nil {
		return
	}
	var terms []string
	seen := map[string]bool{}
	for _, t := range strings.Fields(strings.ToLower(query)) {
		t = strings.Trim(t, `.,;:!?()[]{}"'`)
		if len([]rune(t)) < 2 || seen[t] {
			continue
		}
		seen[t] = true
		terms = append(terms, t)
		if len(terms) == 12 {
			break
		}
	}
	if len(terms) == 0 {
		return
	}
	start := time.Now()
	out := &ExplainTerms{Terms: terms, Matrix: [][]float64{}}
	for _, t := range terms {
		v, err := embed.Query(ctx, e, t)
		if err != nil {
			return
		}
		row := make([]float64, len(d.hitVecs))
		for j, hv := range d.hitVecs {
			row[j] = r4(cosine(v, hv))
		}
		out.Matrix = append(out.Matrix, row)
	}
	out.MS = ms(time.Since(start))
	d.Terms = out
}

// cosine of two vectors (0 for different sizes or a zero vector).
func cosine(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// candKey is the explain key of a candidate (see Hit.ExplainKey).
func candKey(ctx context.Context, db *sql.DB, c cand) (string, bool) {
	switch c.kind {
	case "symbol":
		var path, q string
		if db.QueryRowContext(ctx, `SELECT f.path, s.qualified_name FROM symbols s JOIN files f ON f.id = s.file_id WHERE s.id = ?`, c.id).Scan(&path, &q) != nil {
			return "", false
		}
		return ItemID(path, q), true
	case "file":
		var path string
		if db.QueryRowContext(ctx, `SELECT path FROM files WHERE id = ?`, c.id).Scan(&path) != nil {
			return "", false
		}
		return path, true
	case "text":
		var path string
		var a, b int
		if db.QueryRowContext(ctx, `SELECT f.path, b.start_line, b.end_line FROM body_chunks b JOIN files f ON f.id = b.file_id WHERE b.id = ?`, c.id).Scan(&path, &a, &b) != nil {
			return "", false
		}
		return fmt.Sprintf("%s:%d-%d", path, a, b), true
	}
	return "", false
}

// bestChunkVector is the stored vector, among the chunks of a symbol or file
// candidate, that is most like q.
func bestChunkVector(ctx context.Context, db *sql.DB, c cand, q []float32) ([]float32, bool) {
	rows, err := db.QueryContext(ctx, `SELECT v.embedding FROM chunks k JOIN chunk_vec v ON v.id = k.id WHERE k.target_kind = ? AND k.target_id = ? ORDER BY k.id LIMIT 16`, c.kind, c.id)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	return bestOf(rows, q)
}

// bestSummaryVector is the same for the summary vector of the candidate's chunks.
func bestSummaryVector(ctx context.Context, db *sql.DB, c cand, q []float32) ([]float32, bool) {
	rows, err := db.QueryContext(ctx, `SELECT v.embedding FROM chunks k JOIN summaries m ON m.content_key = k.summary_key AND m.status = 'ok'
JOIN summary_vec v ON v.id = m.id WHERE k.target_kind = ? AND k.target_id = ? ORDER BY k.id LIMIT 16`, c.kind, c.id)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	return bestOf(rows, q)
}

func bestOf(rows *sql.Rows, q []float32) ([]float32, bool) {
	var best []float32
	bestCos := math.Inf(-1)
	for rows.Next() {
		var b []byte
		if rows.Scan(&b) != nil || len(b) != 4*len(q) {
			continue
		}
		v := store.DecodeVector(b)
		if cs := cosine(q, v); cs > bestCos {
			best, bestCos = v, cs
		}
	}
	return best, best != nil
}

// timed runs one leg and records it for the explain object (when asked for).
func (o Opts) timed(id, table, note string, f func() ([]cand, error)) ([]cand, error) {
	start := o.Explain.begin()
	cs, err := f()
	if err == nil {
		o.Explain.leg(id, start, cs, table, note)
	}
	return cs, err
}
