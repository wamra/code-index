package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

// graph is the neighbourhood of one symbol (or file, or directory) in the call
// graph: both directions, a few hops, one deduplicated edge per pair, in one
// small answer. It only reads the index.

const (
	graphSchema   = "code-graph/1"
	graphMaxDepth = 10
	graphUsage    = "graph: usage: graph TARGET [--dir in|out|both] [--depth N] [--cap N] [--level symbol|file|package] [--tests] [--exact] [--budget CHARS] [--json]   (N >= 1; depth is at most 10; --tests needs --level symbol and not --dir out; CHARS >= 200)"
)

// testFileGlobs name the files that hold tests, matched against the base name
// of an indexed path. This is the one place that says what a test file is.
var testFileGlobs = []string{
	"*_test.go", "test_*.py", "*_test.py",
	"*.test.ts", "*.test.tsx", "*.test.js", "*.test.jsx", "*.test.mjs",
	"*.spec.ts", "*.spec.tsx", "*.spec.js", "*.spec.jsx",
	"*.Tests.ps1",
}

func isTestPath(p string) bool {
	base := path.Base(filepath.ToSlash(p))
	for _, g := range testFileGlobs {
		if ok, _ := path.Match(g, base); ok {
			return true
		}
	}
	return false
}

// gNode is a node of the walked graph. Key is unique within one run; Leaf marks
// a node that is never expanded (top-level code of a file).
type gNode struct {
	Key, Kind, Name, Path string
	Line                  int
	Leaf                  bool
}

// gEdge is the one edge between two nodes: how many call sites it stands for,
// the first of them by path and line, and the most trustworthy provenance among
// them with the confidence of that site. Mixed says the sites do not agree.
type gEdge struct {
	From, To               string
	Sites                  int
	Path                   string
	Line                   int
	Confidence, Provenance string
	Mixed                  bool
}

type gNbr struct {
	Node gNode
	Edge gEdge
}

// gSource answers "who is next to this node" for one direction ("in": edges that
// end at the key, "out": edges that start there). unresolved counts the call
// sites of an out walk that reach no node of the workspace.
type gSource interface {
	Neighbours(key, dir string) (nbrs []gNbr, unresolved int, err error)
}

// edgeAgg merges the call sites of one pair into a gEdge. Sites must be added in
// path, line order: the first one is the example.
type edgeAgg struct {
	gEdge
	rank             int
	firstConf, first string
}

func (a *edgeAgg) add(p string, line int, conf, prov string) {
	a.Sites++
	r := store.ProvenanceRank(prov)
	if a.Sites == 1 {
		a.Path, a.Line, a.Confidence, a.Provenance, a.rank = p, line, conf, prov, r
		a.firstConf, a.first = conf, prov
		return
	}
	if conf != a.firstConf || prov != a.first {
		a.Mixed = true
	}
	if r > a.rank {
		a.rank, a.Confidence, a.Provenance = r, conf, prov
	}
}

type walkNode struct {
	gNode
	ID                          string
	Depth                       int
	MoreIn, MoreOut, Unresolved int
}

type walkEdge struct {
	gEdge
	FromIdx, ToIdx int
	Depth          int
}

type walkResult struct {
	Nodes []*walkNode
	Edges []walkEdge
	Cut   int // neighbours left out by the cap
}

// walkGraph walks breadth-first from root up to depth hops. A node is expanded
// once; per node and direction at most capN neighbours are kept (most call sites
// first, then name, then path) and the rest are counted and not expanded. A
// prefer function puts the nodes it accepts ahead of the others when the cap cuts
// (--tests keeps the test files).
func walkGraph(src gSource, root gNode, dir string, depth, capN int, prefer ...func(gNode) bool) (*walkResult, error) {
	res := &walkResult{}
	idx := map[string]int{}
	add := func(n gNode, d int) int {
		i := len(res.Nodes)
		idx[n.Key] = i
		res.Nodes = append(res.Nodes, &walkNode{gNode: n, ID: "n" + strconv.Itoa(i+1), Depth: d})
		return i
	}
	add(root, 0)
	var dirs []string
	if dir != "out" {
		dirs = append(dirs, "in")
	}
	if dir != "in" {
		dirs = append(dirs, "out")
	}
	seen := map[string]bool{}
	frontier := []int{0}
	for d := 0; d < depth && len(frontier) > 0; d++ {
		var next []int
		for _, ni := range frontier {
			n := res.Nodes[ni]
			if n.Leaf {
				continue
			}
			for _, dr := range dirs {
				nbrs, unres, err := src.Neighbours(n.Key, dr)
				if err != nil {
					return nil, err
				}
				if dr == "out" {
					n.Unresolved = unres
				}
				sort.SliceStable(nbrs, func(i, j int) bool {
					a, b := nbrs[i], nbrs[j]
					switch {
					case len(prefer) > 0 && prefer[0](a.Node) != prefer[0](b.Node):
						return prefer[0](a.Node)
					case a.Edge.Sites != b.Edge.Sites:
						return a.Edge.Sites > b.Edge.Sites
					case a.Node.Name != b.Node.Name:
						return a.Node.Name < b.Node.Name
					case a.Node.Path != b.Node.Path:
						return a.Node.Path < b.Node.Path
					case a.Node.Line != b.Node.Line:
						return a.Node.Line < b.Node.Line
					}
					return a.Node.Key < b.Node.Key
				})
				if len(nbrs) > capN {
					cut := len(nbrs) - capN
					nbrs = nbrs[:capN]
					res.Cut += cut
					if dr == "in" {
						n.MoreIn = cut
					} else {
						n.MoreOut = cut
					}
				}
				for _, nb := range nbrs {
					if _, ok := idx[nb.Node.Key]; !ok {
						next = append(next, add(nb.Node, d+1))
					}
					if k := nb.Edge.From + "\x00" + nb.Edge.To; !seen[k] {
						seen[k] = true
						res.Edges = append(res.Edges, walkEdge{gEdge: nb.Edge})
					}
				}
			}
		}
		frontier = next
	}
	for i := range res.Edges {
		e := &res.Edges[i]
		e.FromIdx, e.ToIdx = idx[e.From], idx[e.To]
		e.Depth = max(res.Nodes[e.FromIdx].Depth, res.Nodes[e.ToIdx].Depth)
	}
	sort.SliceStable(res.Edges, func(i, j int) bool {
		a, b := res.Edges[i], res.Edges[j]
		switch {
		case a.Depth != b.Depth:
			return a.Depth < b.Depth
		case a.FromIdx != b.FromIdx:
			return a.FromIdx < b.FromIdx
		}
		return a.ToIdx < b.ToIdx
	})
	return res, nil
}

// twinNotes names the nodes that have exactly the same inbound call sites. It
// states that fact only.
func twinNotes(nodes []*walkNode, sites func(key string) []string) []string {
	groups := map[string][]*walkNode{}
	var order []string
	for _, n := range nodes {
		s := append([]string(nil), sites(n.Key)...)
		if len(s) == 0 {
			continue
		}
		sort.Strings(s)
		k := strings.Join(s, "|")
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], n)
	}
	var notes []string
	for _, k := range order {
		g := groups[k]
		if len(g) < 2 {
			continue
		}
		count := map[string]int{}
		for _, n := range g {
			count[n.Name]++
		}
		var nm []string
		for _, n := range g {
			if count[n.Name] > 1 {
				nm = append(nm, n.Name+" ("+n.Path+")")
			} else {
				nm = append(nm, n.Name)
			}
		}
		notes = append(notes, strings.Join(nm[:len(nm)-1], ", ")+" and "+nm[len(nm)-1]+" have identical call sites")
	}
	return notes
}

// ---- symbol level: edges read from the index per node -----------------------

type symGraph struct {
	ctx   context.Context
	db    *sql.DB
	exact bool
	syms  map[int64]symRow
}

func newSymGraph(ctx context.Context, db *sql.DB, exact bool) *symGraph {
	return &symGraph{ctx: ctx, db: db, exact: exact, syms: map[int64]symRow{}}
}

func symKey(id int64) string { return "s" + strconv.FormatInt(id, 10) }

func fileNode(p string) gNode {
	return gNode{Key: "f:" + p, Kind: "file", Name: p, Path: p, Leaf: true}
}

func (g *symGraph) symNode(id int64) (gNode, error) {
	r, ok := g.syms[id]
	if !ok {
		rows, err := g.db.QueryContext(g.ctx, symSelect+` WHERE s.id=?`, id)
		if err != nil {
			return gNode{}, err
		}
		got, err := scanSyms(rows)
		if err != nil || len(got) != 1 {
			return gNode{}, fmt.Errorf("symbol %d not found: %v", id, err)
		}
		r = got[0]
		g.syms[id] = r
	}
	return symRowNode(r), nil
}

func symRowNode(r symRow) gNode {
	return gNode{Key: symKey(r.ID), Kind: r.Kind, Name: r.Qualified, Path: r.Path, Line: r.StartLine}
}

func (g *symGraph) Neighbours(key, dir string) ([]gNbr, int, error) {
	if !strings.HasPrefix(key, "s") {
		return nil, 0, nil
	}
	id, err := strconv.ParseInt(key[1:], 10, 64)
	if err != nil {
		return nil, 0, nil
	}
	col := "dst_symbol_id"
	if dir == "out" {
		col = "src_symbol_id"
	}
	es, err := queryEdges(g.ctx, g.db, `WHERE e.kind='calls' AND e.`+col+`=?`+exactOnly(g.exact), id)
	if err != nil {
		return nil, 0, err
	}
	aggs := map[string]*edgeAgg{}
	nodes := map[string]gNode{}
	var order []string
	unres := 0
	for _, e := range es {
		var other gNode
		var from, to string
		if dir == "out" {
			if e.dstID == 0 {
				unres++
				continue
			}
			if e.dstID == id {
				continue
			}
			if other, err = g.symNode(e.dstID); err != nil {
				return nil, 0, err
			}
			from, to = key, other.Key
		} else {
			if e.srcID == id {
				continue
			}
			if e.srcID == 0 {
				other = fileNode(e.Path)
			} else if other, err = g.symNode(e.srcID); err != nil {
				return nil, 0, err
			}
			from, to = other.Key, key
		}
		k := from + "\x00" + to
		a := aggs[k]
		if a == nil {
			a = &edgeAgg{gEdge: gEdge{From: from, To: to}}
			aggs[k] = a
			nodes[k] = other
			order = append(order, k)
		}
		a.add(e.Path, e.Line, e.Confidence, e.Provenance)
	}
	out := make([]gNbr, 0, len(order))
	for _, k := range order {
		out = append(out, gNbr{nodes[k], aggs[k].gEdge})
	}
	return out, unres, nil
}

// inboundSites lists the call sites (path:line:col) that call the symbol.
func (g *symGraph) inboundSites(key string) []string {
	if !strings.HasPrefix(key, "s") {
		return nil
	}
	id, err := strconv.ParseInt(key[1:], 10, 64)
	if err != nil {
		return nil
	}
	es, err := queryEdges(g.ctx, g.db, `WHERE e.kind='calls' AND e.dst_symbol_id=?`+exactOnly(g.exact), id)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, fmt.Sprintf("%s:%d:%d", e.Path, e.Line, e.Col))
	}
	return out
}

// ---- file and package level: symbols rolled up -------------------------------

// rollGraph holds the call graph with every symbol replaced by its file or by
// the directory of its file. Self-edges are dropped, calls that reach no
// workspace symbol are counted per node.
type rollGraph struct {
	level    string // file | package
	in, out  map[string][]gNbr
	unres    map[string]int
	selfOnly int // call sites that stay inside one node
}

func rollUnit(level, p string) string {
	if level == "package" {
		return path.Dir(p)
	}
	return p
}

func loadRollGraph(ctx context.Context, db *sql.DB, level string, exact bool) (*rollGraph, error) {
	rows, err := db.QueryContext(ctx, `SELECT f.path, COALESCE(df.path,''), e.line+1, e.confidence, e.provenance
		FROM edges e JOIN files f ON f.id = e.file_id
		LEFT JOIN symbols ds ON ds.id = e.dst_symbol_id LEFT JOIN files df ON df.id = ds.file_id
		WHERE e.kind='calls'`+exactOnly(exact)+` ORDER BY f.path, e.line, e.col, e.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	g := &rollGraph{level: level, in: map[string][]gNbr{}, out: map[string][]gNbr{}, unres: map[string]int{}}
	aggs := map[string]*edgeAgg{}
	var order []string
	for rows.Next() {
		var sp, dp, conf, prov string
		var line int
		if err := rows.Scan(&sp, &dp, &line, &conf, &prov); err != nil {
			return nil, err
		}
		from := rollUnit(level, sp)
		if dp == "" {
			g.unres[from]++
			continue
		}
		to := rollUnit(level, dp)
		if from == to {
			g.selfOnly++
			continue
		}
		k := from + "\x00" + to
		a := aggs[k]
		if a == nil {
			a = &edgeAgg{gEdge: gEdge{From: from, To: to}}
			aggs[k] = a
			order = append(order, k)
		}
		a.add(sp, line, conf, prov)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, k := range order {
		e := aggs[k].gEdge
		g.out[e.From] = append(g.out[e.From], gNbr{g.node(e.To), e})
		g.in[e.To] = append(g.in[e.To], gNbr{g.node(e.From), e})
	}
	return g, nil
}

func (g *rollGraph) node(unit string) gNode {
	return gNode{Key: unit, Kind: g.level, Name: unit, Path: unit}
}

func (g *rollGraph) Neighbours(key, dir string) ([]gNbr, int, error) {
	if dir == "out" {
		return append([]gNbr(nil), g.out[key]...), g.unres[key], nil
	}
	return append([]gNbr(nil), g.in[key]...), 0, nil
}

// ---- the report ---------------------------------------------------------------

type graphRun struct {
	Target     gNode
	Dir        string
	Depth      int
	Cap        int
	Level      string
	Tests      bool
	Exact      bool
	Res        *walkResult
	Stale      int
	Notes      []string                  // notes that hold for the whole run
	Sites      func(key string) []string // inbound call sites, symbol level only
	TestsFound []*walkNode
}

func (n *walkNode) where() string {
	if n.Line > 0 {
		return n.Path + ":" + strconv.Itoa(n.Line)
	}
	return n.Path
}

func (n *walkNode) text() string {
	s := n.ID + " " + n.Kind + " " + n.Name
	if n.Line > 0 {
		s += " " + n.where()
	}
	s += " d" + strconv.Itoa(n.Depth)
	if n.MoreIn > 0 {
		s += " +" + strconv.Itoa(n.MoreIn) + " more in"
	}
	if n.MoreOut > 0 {
		s += " +" + strconv.Itoa(n.MoreOut) + " more out"
	}
	if n.Unresolved > 0 {
		s += " external/unresolved: " + strconv.Itoa(n.Unresolved)
	}
	return s
}

func (r *graphRun) edgeText(e walkEdge) string {
	s := fmt.Sprintf("%s -> %s x%d %s:%d [%s %s]", r.Res.Nodes[e.FromIdx].ID, r.Res.Nodes[e.ToIdx].ID, e.Sites, e.Path, e.Line, e.Confidence, e.Provenance)
	if e.Mixed {
		s += " mixed"
	}
	return s
}

func (r *graphRun) maxDepth() int {
	d := 0
	for _, n := range r.Res.Nodes {
		d = max(d, n.Depth)
	}
	return d
}

// view is the part of the walk a text answer shows: nodes and edges down to
// maxDepth, and with keep >= 0 only the first keep edges and the nodes they use.
func (r *graphRun) view(md, keep int) (nodes []*walkNode, edges []walkEdge) {
	for _, e := range r.Res.Edges {
		if e.Depth <= md {
			edges = append(edges, e)
		}
	}
	if keep >= 0 && keep < len(edges) {
		edges = edges[:keep]
	}
	used := map[int]bool{0: true}
	for _, e := range edges {
		used[e.FromIdx], used[e.ToIdx] = true, true
	}
	for i, n := range r.Res.Nodes {
		if n.Depth <= md && (keep < 0 || used[i]) {
			nodes = append(nodes, n)
		}
	}
	return
}

func (r *graphRun) header(nNodes, nEdges int, drop string) string {
	t := r.Target
	s := fmt.Sprintf("graph %s", t.Name)
	if t.Kind != "" {
		s += " (" + t.Kind
		if t.Line > 0 {
			s += " " + t.Path + ":" + strconv.Itoa(t.Line)
		}
		s += ")"
	}
	if r.Tests {
		s = "graph tests of " + s[len("graph "):]
	}
	s += fmt.Sprintf(" dir=%s depth=%d level=%s", r.Dir, r.Depth, r.Level)
	if r.Tests {
		s += fmt.Sprintf(" | %d tests", len(r.TestsFound))
	} else {
		s += fmt.Sprintf(" | %d nodes, %d edges", nNodes, nEdges)
	}
	s += fmt.Sprintf(" | changed since index: %d files", r.Stale)
	if r.Res.Cut > 0 {
		s += fmt.Sprintf(" | cap %d cut %d neighbours", r.Cap, r.Res.Cut)
	}
	if drop != "" {
		s += " | " + drop
	}
	if r.Level != "symbol" {
		s += "\ndependencies are from call edges only (kinds: calls); imports are not included"
	}
	return s
}

// render writes the answer for a view: the header, nodes, edges and notes.
func (r *graphRun) render(md, keep int, budget int) string {
	nodes, edges := r.view(md, keep)
	var drop string
	if dn, de := len(r.Res.Nodes)-len(nodes), len(r.Res.Edges)-len(edges); dn > 0 || de > 0 {
		switch {
		case keep >= 0 && keep < countEdgesTo(r.Res.Edges, md):
			drop = fmt.Sprintf("budget %d: dropped depth %d and deeper, and all but the first %d edges (%d nodes, %d edges)", budget, md+1, keep, dn, de)
		case md >= r.maxDepth():
			drop = fmt.Sprintf("budget %d: dropped %d nodes, %d edges", budget, dn, de)
		default:
			lo := md + 1
			rng := fmt.Sprintf("depth %d", lo)
			if hi := r.maxDepth(); hi > lo {
				rng = fmt.Sprintf("depth %d-%d", lo, hi)
			}
			drop = fmt.Sprintf("budget %d: dropped %s (%d nodes, %d edges)", budget, rng, dn, de)
		}
	}
	var b strings.Builder
	b.WriteString(r.header(len(nodes), len(edges), drop))
	b.WriteByte('\n')
	for _, n := range nodes {
		b.WriteString(n.text())
		b.WriteByte('\n')
	}
	for _, e := range edges {
		b.WriteString(r.edgeText(e))
		b.WriteByte('\n')
	}
	for _, n := range r.notesFor(nodes) {
		b.WriteString("note: " + n + "\n")
	}
	return b.String()
}

func countEdgesTo(edges []walkEdge, md int) int {
	n := 0
	for _, e := range edges {
		if e.Depth <= md {
			n++
		}
	}
	return n
}

func (r *graphRun) notesFor(nodes []*walkNode) []string {
	notes := append([]string(nil), r.Notes...)
	if r.Sites != nil && !r.Tests && r.Dir != "out" {
		notes = append(notes, twinNotes(nodes, r.Sites)...)
	}
	return notes
}

// text is the answer within budget characters: when the whole walk is longer, the
// deepest level goes first, one level at a time, then edges from the end; the
// header says what was dropped. Lines are never cut.
func (r *graphRun) text(budget int) string {
	if r.Tests {
		return r.testsText(budget)
	}
	full := r.render(r.maxDepth(), -1, budget)
	if len(full) <= budget {
		return full
	}
	for md := r.maxDepth() - 1; md >= 1; md-- {
		if t := r.render(md, -1, budget); len(t) <= budget {
			return t
		}
	}
	lo, hi := 0, countEdgesTo(r.Res.Edges, 1)
	if r.maxDepth() == 0 {
		return full
	}
	for lo < hi { // the most edges of depth 1 that fit
		mid := (lo + hi + 1) / 2
		if len(r.render(1, mid, budget)) <= budget {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return r.render(1, lo, budget)
}

func (r *graphRun) testsText(budget int) string {
	build := func(md, keep int) string {
		var shown []*walkNode
		for _, n := range r.TestsFound {
			if n.Depth <= md {
				shown = append(shown, n)
			}
		}
		drop := ""
		if keep >= 0 && keep < len(shown) {
			shown = shown[:keep]
		}
		if len(shown) < len(r.TestsFound) {
			drop = fmt.Sprintf("budget %d: showing %d of %d tests, the nearest first", budget, len(shown), len(r.TestsFound))
		}
		var b strings.Builder
		b.WriteString(r.header(0, 0, drop))
		b.WriteByte('\n')
		for _, n := range shown {
			fmt.Fprintf(&b, "%s %s %s d%d\n", n.Kind, n.Name, n.where(), n.Depth)
		}
		return b.String()
	}
	if t := build(r.maxDepth(), -1); len(t) <= budget {
		return t
	}
	lo, hi := 0, len(r.TestsFound)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if len(build(r.maxDepth(), mid)) <= budget {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return build(r.maxDepth(), lo)
}

// ---- JSON ---------------------------------------------------------------------

type graphJSONNode struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Name       string `json:"qualified_name"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Depth      int    `json:"depth"`
	MoreIn     int    `json:"more_in"`
	MoreOut    int    `json:"more_out"`
	Unresolved int    `json:"unresolved"`
}

type graphJSONEdge struct {
	From       string   `json:"from"`
	To         string   `json:"to"`
	Sites      int      `json:"sites"`
	Path       string   `json:"path"`
	Line       int      `json:"line"`
	Confidence string   `json:"confidence"`
	Provenance string   `json:"provenance"`
	Mixed      bool     `json:"mixed"`
	Kinds      []string `json:"kinds"`
	Depth      int      `json:"depth"`
}

type graphJSON struct {
	Schema     string          `json:"schema"`
	Target     graphJSONNode   `json:"target"`
	Dir        string          `json:"dir"`
	Depth      int             `json:"depth"`
	Cap        int             `json:"cap"`
	Level      string          `json:"level"`
	Exact      bool            `json:"exact"`
	TestsOnly  bool            `json:"tests_only"`
	StaleFiles int             `json:"stale_files"`
	Nodes      []graphJSONNode `json:"nodes"`
	Edges      []graphJSONEdge `json:"edges"`
	Tests      []graphJSONNode `json:"tests,omitempty"`
	Notes      []string        `json:"notes"`
	Truncation struct {
		Cap        int `json:"cap"`
		Cut        int `json:"neighbours_cut"`
		DepthLimit int `json:"depth_limit"`
	} `json:"truncation"`
}

func jsonNode(n *walkNode) graphJSONNode {
	return graphJSONNode{n.ID, n.Kind, n.Name, n.Path, n.Line, n.Depth, n.MoreIn, n.MoreOut, n.Unresolved}
}

func (r *graphRun) json() graphJSON {
	j := graphJSON{Schema: graphSchema, Dir: r.Dir, Depth: r.Depth, Cap: r.Cap, Level: r.Level, Exact: r.Exact, TestsOnly: r.Tests, StaleFiles: r.Stale,
		Nodes: []graphJSONNode{}, Edges: []graphJSONEdge{}, Notes: []string{}}
	j.Target = jsonNode(r.Res.Nodes[0])
	for _, n := range r.Res.Nodes {
		j.Nodes = append(j.Nodes, jsonNode(n))
	}
	for _, e := range r.Res.Edges {
		j.Edges = append(j.Edges, graphJSONEdge{r.Res.Nodes[e.FromIdx].ID, r.Res.Nodes[e.ToIdx].ID, e.Sites, e.Path, e.Line, e.Confidence, e.Provenance, e.Mixed, []string{"calls"}, e.Depth})
	}
	for _, n := range r.TestsFound {
		j.Tests = append(j.Tests, jsonNode(n))
	}
	j.Notes = append(j.Notes, r.notesFor(r.Res.Nodes)...)
	if r.Level != "symbol" {
		j.Notes = append(j.Notes, "dependencies are from call edges only (kinds: calls); imports are not included")
	}
	j.Truncation.Cap, j.Truncation.Cut, j.Truncation.DepthLimit = r.Cap, r.Res.Cut, r.Depth
	return j
}

// ---- the command --------------------------------------------------------------

// staleCount is how many of the files behind the result changed on disk since
// they were indexed (modified or deleted).
func staleCount(ctx context.Context, db *sql.DB, root string, level string, nodes []*walkNode) int {
	want := map[string]bool{}
	for _, n := range nodes {
		want[n.Path] = true
	}
	rows, err := db.QueryContext(ctx, `SELECT path, COALESCE(mtime,0), COALESCE(size,0), sha256 FROM files`)
	if err != nil {
		return 0
	}
	defer rows.Close()
	stale := 0
	for rows.Next() {
		var p, sha string
		var mtime, size int64
		if rows.Scan(&p, &mtime, &size, &sha) != nil {
			continue
		}
		hit := want[p]
		if level == "package" {
			hit = want[path.Dir(p)]
		}
		if hit && search.Staleness(root, p, mtime, size, sha) != "" {
			stale++
		}
	}
	return stale
}

// graphTarget resolves TARGET. At symbol level it is a symbol, resolved like
// callers. At file and package level a file or directory path wins when it names
// an indexed one; otherwise it is a symbol, rolled up to its file or directory.
func graphTarget(ctx context.Context, st *store.Store, root, cmd, level, arg string, errw io.Writer) (gNode, bool) {
	if level != "symbol" {
		p := filepath.ToSlash(arg)
		if filepath.IsAbs(arg) {
			if rel, err := filepath.Rel(root, arg); err == nil {
				p = filepath.ToSlash(rel)
			}
		}
		p = strings.TrimSuffix(strings.TrimPrefix(path.Clean(p), "./"), "/")
		var one int
		if st.DB().QueryRowContext(ctx, `SELECT 1 FROM files WHERE path = ?`, p).Scan(&one) == nil {
			if level == "file" {
				return (&rollGraph{level: level}).node(p), true
			}
			return (&rollGraph{level: level}).node(path.Dir(p)), true
		}
		pre := p + "/"
		if p == "." {
			pre = ""
		}
		if st.DB().QueryRowContext(ctx, `SELECT 1 FROM files WHERE substr(path,1,?)=? LIMIT 1`, len(pre), pre).Scan(&one) == nil {
			if level == "file" {
				fmt.Fprintf(errw, "%s: %q is a directory; --level file needs a symbol or a file path (use --level package for a directory)\n", cmd, arg)
				return gNode{}, false
			}
			return (&rollGraph{level: level}).node(p), true
		}
	}
	sym, ok := graphSymbol(ctx, st, root, cmd, arg, errw)
	if !ok {
		return gNode{}, false
	}
	if level == "symbol" {
		return symRowNode(sym), true
	}
	return (&rollGraph{level: level}).node(rollUnit(level, sym.Path)), true
}

func cmdGraph(args []string, out, errw io.Writer) int {
	fs := newFlags("graph", errw)
	dir := fs.String("dir", "both", "in, out or both")
	depth := fs.Int("depth", 2, "hops to walk (1 to 10)")
	capN := fs.Int("cap", 25, "most neighbours kept per node and direction")
	level := fs.String("level", "symbol", "symbol, file or package")
	tests := fs.Bool("tests", false, "list the test symbols that reach TARGET (inbound only)")
	exact := fs.Bool("exact", false, "follow only edges with provenance exact (edge provenance, extractors/README.md 1.7)")
	budget := fs.Int("budget", 10000, "most characters of text output; deeper levels are dropped first")
	asJSON := fs.Bool("json", false, "print JSON (schema code-graph/1; the budget does not apply)")
	pos, err := parseInterspersed(fs, args)
	dirSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "dir" {
			dirSet = true
		}
	})
	switch {
	case err != nil, len(pos) != 1, *depth < 1, *capN < 1, *budget < 200,
		*dir != "in" && *dir != "out" && *dir != "both",
		*level != "symbol" && *level != "file" && *level != "package",
		*tests && (*level != "symbol" || (dirSet && *dir == "out")):
		fmt.Fprintln(errw, graphUsage)
		return 2
	}
	d := min(*depth, graphMaxDepth)
	if *tests {
		*dir = "in"
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "graph: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	target, ok := graphTarget(ctx, st, root, "graph", *level, pos[0], errw)
	if !ok {
		return 1
	}
	var src gSource
	var sg *symGraph
	if *level == "symbol" {
		sg = newSymGraph(ctx, st.DB(), *exact)
		src = sg
	} else {
		rg, err := loadRollGraph(ctx, st.DB(), *level, *exact)
		if err != nil {
			return fail(errw, "graph: %v", err)
		}
		src = rg
	}
	var prefer []func(gNode) bool
	if *tests {
		prefer = append(prefer, func(n gNode) bool { return isTestPath(n.Path) })
	}
	res, err := walkGraph(src, target, *dir, d, *capN, prefer...)
	if err != nil {
		return fail(errw, "graph: %v", err)
	}
	run := &graphRun{Target: target, Dir: *dir, Depth: d, Cap: *capN, Level: *level, Tests: *tests, Exact: *exact, Res: res}
	if sg != nil {
		memo := map[string][]string{}
		run.Sites = func(k string) []string {
			if s, ok := memo[k]; ok {
				return s
			}
			s := sg.inboundSites(k)
			memo[k] = s
			return s
		}
	}
	if *depth > graphMaxDepth {
		run.Notes = append(run.Notes, fmt.Sprintf("depth limited to %d", graphMaxDepth))
	}
	run.Stale = staleCount(ctx, st.DB(), root, *level, res.Nodes)
	if *tests {
		for _, n := range res.Nodes[1:] {
			if isTestPath(n.Path) {
				run.TestsFound = append(run.TestsFound, n)
			}
		}
		sort.SliceStable(run.TestsFound, func(i, j int) bool {
			a, b := run.TestsFound[i], run.TestsFound[j]
			if a.Depth != b.Depth {
				return a.Depth < b.Depth
			}
			if a.Name != b.Name {
				return a.Name < b.Name
			}
			return a.Path < b.Path
		})
	}
	empty := len(res.Edges) == 0 && res.Nodes[0].Unresolved == 0
	if *tests {
		empty = len(run.TestsFound) == 0
	}
	if *asJSON {
		printJSON(out, run.json())
		return 0
	}
	if empty {
		what := "call edges around " + target.Name
		if *tests {
			what = "tests reaching " + target.Name + " within depth " + strconv.Itoa(d)
		}
		noEdgesNote(ctx, st, errw, what, *exact)
		return 0
	}
	fmt.Fprint(out, run.text(*budget))
	return 0
}
