package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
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
	graphUsage    = "graph: usage: graph TARGET [--dir in|out|both] [--depth N] [--cap N] [--level symbol|file|package] [--kinds calls,implements,extends,uses (imports too with --level file|package)] [--tests] [--exact] [--summaries] [--budget CHARS] [--json]   (N >= 1; depth is at most 10; --kinds needs not --tests; --tests needs --level symbol and not --dir out; CHARS >= 200)"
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
	// Kinds are the edge kinds of the pair, in graphKindOrder; empty means calls only.
	Kinds []string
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
	// the first type relation of the pair: shown when the pair has no call site, and
	// never counted in Sites
	rel *edgeOut
}

// addKind notes that an edge of this kind is part of the pair.
func (a *edgeAgg) addKind(kind string) {
	for _, k := range a.Kinds {
		if k == kind {
			return
		}
	}
	a.Kinds = append(a.Kinds, kind)
	sort.SliceStable(a.Kinds, func(i, j int) bool { return graphKindRank(a.Kinds[i]) < graphKindRank(a.Kinds[j]) })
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
	// MoreInTests and MoreOutTests are how many of the cut neighbours are test symbols.
	MoreInTests, MoreOutTests int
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
	// CutTests is how many of them are test symbols.
	CutTests int
}

// walkGraph walks breadth-first from root up to depth hops. A node is expanded
// once; per node and direction at most capN neighbours are kept (most call sites
// first, then name, then path) and the rest are counted and not expanded. A
// prefer function puts the nodes it accepts ahead of the others when the cap cuts
// (--tests keeps the test files; without it the production symbols stay).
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
					tests := 0
					for _, nb := range nbrs[capN:] {
						if isTestPath(nb.Node.Path) {
							tests++
						}
					}
					nbrs = nbrs[:capN]
					res.Cut += cut
					res.CutTests += tests
					if dr == "in" {
						n.MoreIn, n.MoreInTests = cut, tests
					} else {
						n.MoreOut, n.MoreOutTests = cut, tests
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
	kinds []string // edge kinds followed, from parseGraphKinds
	syms  map[int64]symRow
}

func newSymGraph(ctx context.Context, db *sql.DB, exact bool, kinds []string) *symGraph {
	return &symGraph{ctx: ctx, db: db, exact: exact, kinds: kinds, syms: map[int64]symRow{}}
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
	es, err := queryEdges(g.ctx, g.db, `WHERE e.kind IN (`+kindList(g.kinds)+`) AND e.`+col+`=?`+exactOnly(g.exact), id)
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
		a.addKind(e.Kind)
		if e.Kind != "calls" && e.Kind != "uses" {
			if a.rel == nil {
				r := e
				a.rel = &r
			}
			continue
		}
		a.add(e.Path, e.Line, e.Confidence, e.Provenance)
	}
	out := make([]gNbr, 0, len(order))
	for _, k := range order {
		if a := aggs[k]; a.Sites == 0 && a.rel != nil { // a type relation only: one declaration, no call site
			a.add(a.rel.Path, a.rel.Line, a.rel.Confidence, a.rel.Provenance)
		}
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
	Target       gNode
	Dir          string
	Depth        int
	Cap          int
	Level        string
	Tests        bool
	Exact        bool
	Res          *walkResult
	Kinds        []string // edge kinds followed (symbol level; calls only at the other levels)
	Roll         bool     // file or package level with --kinds: imports can be among them
	Stale        int
	Summaries    map[string]string         // node key to summary, set by --summaries
	DepthClamped bool                      // the requested depth was above graphMaxDepth
	Notes        []string                  // notes that hold for the whole run
	Sites        func(key string) []string // inbound call sites, symbol level only
	TestsFound   []*walkNode
}

func (n *walkNode) where() string {
	if n.Line > 0 {
		return n.Path + ":" + strconv.Itoa(n.Line)
	}
	return n.Path
}

// text is the node line; withTests adds how many of the cut neighbours are tests.
func (n *walkNode) text(withTests bool) string {
	s := n.ID + " " + n.Kind + " " + n.Name
	if n.Line > 0 {
		s += " " + n.where()
	}
	s += " d" + strconv.Itoa(n.Depth)
	if n.MoreIn > 0 {
		s += " +" + strconv.Itoa(n.MoreIn) + " more in"
		if withTests && n.MoreInTests > 0 {
			s += " (" + strconv.Itoa(n.MoreInTests) + " tests)"
		}
	}
	if n.MoreOut > 0 {
		s += " +" + strconv.Itoa(n.MoreOut) + " more out"
		if withTests && n.MoreOutTests > 0 {
			s += " (" + strconv.Itoa(n.MoreOutTests) + " tests)"
		}
	}
	if n.Unresolved > 0 {
		s += " external/unresolved: " + strconv.Itoa(n.Unresolved)
	}
	return s
}

func (r *graphRun) edgeText(e walkEdge) string {
	from, to := r.Res.Nodes[e.FromIdx].ID, r.Res.Nodes[e.ToIdx].ID
	var s string
	if e.hasRelation() {
		// a type relation is named by its kind; a call keeps its count of sites
		s = fmt.Sprintf("%s -> %s %s", from, to, strings.Join(e.Kinds, "+"))
		if e.hasCalls() {
			s += fmt.Sprintf(" x%d", e.Sites)
		}
		s += fmt.Sprintf(" %s:%d [%s %s]", e.Path, e.Line, e.Confidence, e.Provenance)
	} else {
		s = fmt.Sprintf("%s -> %s x%d %s:%d [%s %s]", from, to, e.Sites, e.Path, e.Line, e.Confidence, e.Provenance)
	}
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
	if (r.Level == "symbol" && !r.Tests && len(r.Kinds) > 0 && !sameKinds(r.Kinds, graphDefaultKinds)) || r.Roll {
		s += " kinds=" + strings.Join(r.Kinds, ",")
	}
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
	if r.Level != "symbol" && !r.Roll {
		s += "\ndependencies are from call edges only (kinds: calls); imports are not included"
	}
	return s
}

// render writes the answer for the nodes marked in show: the header, those nodes,
// the edges whose two ends are both shown, and the notes. An edge is never printed
// without both of its ends.
func (r *graphRun) render(show []bool, budget int) string {
	var nodes []*walkNode
	for i, n := range r.Res.Nodes {
		if show[i] {
			nodes = append(nodes, n)
		}
	}
	var edges []walkEdge
	for _, e := range r.Res.Edges {
		if show[e.FromIdx] && show[e.ToIdx] {
			edges = append(edges, e)
		}
	}
	var b strings.Builder
	b.WriteString(r.header(len(nodes), len(edges), r.leftOut(show, budget)))
	b.WriteByte('\n')
	for _, n := range nodes {
		b.WriteString(n.text(!r.Tests))
		b.WriteByte('\n')
		if s := r.Summaries[n.Key]; s != "" {
			b.WriteString(summaryLine(s) + "\n")
		}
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

// leftOut says, depth by depth, how many nodes and edges the budget kept out.
func (r *graphRun) leftOut(show []bool, budget int) string {
	nodeTotal, nodeShown := map[int]int{}, map[int]int{}
	edgeTotal, edgeShown := map[int]int{}, map[int]int{}
	for i, n := range r.Res.Nodes {
		nodeTotal[n.Depth]++
		if show[i] {
			nodeShown[n.Depth]++
		}
	}
	for _, e := range r.Res.Edges {
		edgeTotal[e.Depth]++
		if show[e.FromIdx] && show[e.ToIdx] {
			edgeShown[e.Depth]++
		}
	}
	var parts []string
	for d := 0; d <= r.maxDepth(); d++ {
		if nodeShown[d] == nodeTotal[d] && edgeShown[d] == edgeTotal[d] {
			continue
		}
		parts = append(parts, fmt.Sprintf("depth %d: %d of %d nodes, %d of %d edges", d, nodeTotal[d]-nodeShown[d], nodeTotal[d], edgeTotal[d]-edgeShown[d], edgeTotal[d]))
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("budget %d: left out %s", budget, strings.Join(parts, "; "))
}

func (r *graphRun) notesFor(nodes []*walkNode) []string {
	notes := append([]string(nil), r.Notes...)
	if r.Sites != nil && !r.Tests && r.Dir != "out" {
		notes = append(notes, twinNotes(nodes, r.Sites)...)
	}
	return notes
}

// text is the answer within budget characters. When the whole walk is longer, the
// nearer levels stay whole, as many as fit; then the nodes of the next level are
// added one by one, those reached by the most call sites first (then name, path),
// each with the edges it closes, while the output still fits. The header says,
// depth by depth, what was left out. Lines are never cut. A budget that not even
// the header and the root meet still gets both.
func (r *graphRun) text(budget int) string {
	if r.Tests {
		return r.testsText(budget)
	}
	n := len(r.Res.Nodes)
	upTo := func(md int) []bool {
		show := make([]bool, n)
		for i, x := range r.Res.Nodes {
			show[i] = x.Depth <= md
		}
		return show
	}
	full := r.render(upTo(r.maxDepth()), budget)
	if len(full) <= budget || r.maxDepth() == 0 {
		return full
	}
	md := r.maxDepth() - 1
	for ; md >= 0; md-- {
		if len(r.render(upTo(md), budget)) <= budget {
			break
		}
	}
	if md < 0 {
		return r.render(upTo(0), budget)
	}
	show := upTo(md)
	best := r.render(show, budget)
	for _, i := range r.nextLevel(md + 1) {
		show[i] = true
		t := r.render(show, budget)
		if len(t) > budget {
			break
		}
		best = t
	}
	return best
}

// nextLevel lists the nodes of one depth in the order a budget takes them: the
// most call sites on any edge of the node first, then name, path, line.
func (r *graphRun) nextLevel(depth int) []int {
	best := map[int]int{}
	for _, e := range r.Res.Edges {
		for _, i := range []int{e.FromIdx, e.ToIdx} {
			best[i] = max(best[i], e.Sites)
		}
	}
	var idx []int
	for i, n := range r.Res.Nodes {
		if n.Depth == depth {
			idx = append(idx, i)
		}
	}
	sort.SliceStable(idx, func(x, y int) bool {
		a, b := r.Res.Nodes[idx[x]], r.Res.Nodes[idx[y]]
		switch {
		case best[idx[x]] != best[idx[y]]:
			return best[idx[x]] > best[idx[y]]
		case a.Name != b.Name:
			return a.Name < b.Name
		case a.Path != b.Path:
			return a.Path < b.Path
		case a.Line != b.Line:
			return a.Line < b.Line
		}
		return idx[x] < idx[y]
	})
	return idx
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
			if s := r.Summaries[n.Key]; s != "" {
				b.WriteString(summaryLine(s) + "\n")
			}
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
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"qualified_name"`
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Depth   int    `json:"depth"`
	MoreIn  int    `json:"more_in"`
	MoreOut int    `json:"more_out"`
	// how many of the cut neighbours are test symbols (not counted with --tests)
	MoreInTests  int    `json:"more_in_tests,omitempty"`
	MoreOutTests int    `json:"more_out_tests,omitempty"`
	Unresolved   int    `json:"unresolved"`
	Summary      string `json:"summary,omitempty"`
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
	Kinds      []string        `json:"kinds"`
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
	// Truncated says in one place whether the answer is a part of the neighbourhood.
	// The budget never applies to JSON.
	Truncated struct {
		ByCap         bool `json:"by_cap"`
		NeighboursCut int  `json:"neighbours_cut"`
		TestsCut      int  `json:"tests_cut"`
		NodesWithMore int  `json:"nodes_with_more"`
		DepthClamped  bool `json:"depth_clamped"`
		Budget        bool `json:"budget"`
	} `json:"truncated"`
}

func (r *graphRun) jsonNode(n *walkNode) graphJSONNode {
	j := jsonNode(n)
	j.Summary = r.Summaries[n.Key]
	return j
}

func (r *graphRun) json() graphJSON {
	j := graphJSON{Schema: graphSchema, Dir: r.Dir, Depth: r.Depth, Cap: r.Cap, Level: r.Level, Exact: r.Exact, Kinds: r.kindsOrCalls(), TestsOnly: r.Tests, StaleFiles: r.Stale,
		Nodes: []graphJSONNode{}, Edges: []graphJSONEdge{}, Notes: []string{}}
	j.Target = r.jsonNode(r.Res.Nodes[0])
	for _, n := range r.Res.Nodes {
		j.Nodes = append(j.Nodes, r.jsonNode(n))
	}
	for _, e := range r.Res.Edges {
		j.Edges = append(j.Edges, graphJSONEdge{r.Res.Nodes[e.FromIdx].ID, r.Res.Nodes[e.ToIdx].ID, e.Sites, e.Path, e.Line, e.Confidence, e.Provenance, e.Mixed, e.kindsOrCalls(), e.Depth})
	}
	for _, n := range r.TestsFound {
		j.Tests = append(j.Tests, r.jsonNode(n))
	}
	j.Notes = append(j.Notes, r.notesFor(r.Res.Nodes)...)
	if r.Level != "symbol" && !r.Roll {
		j.Notes = append(j.Notes, "dependencies are from call edges only (kinds: calls); imports are not included")
	}
	j.Truncation.Cap, j.Truncation.Cut, j.Truncation.DepthLimit = r.Cap, r.Res.Cut, r.Depth
	j.Truncated.ByCap, j.Truncated.NeighboursCut, j.Truncated.TestsCut = r.Res.Cut > 0, r.Res.Cut, r.Res.CutTests
	for _, n := range r.Res.Nodes {
		if n.MoreIn > 0 || n.MoreOut > 0 {
			j.Truncated.NodesWithMore++
		}
	}
	j.Truncated.DepthClamped = r.DepthClamped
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

// callableSymbolKinds are the kinds that can carry call edges of their own.
var callableSymbolKinds = map[string]bool{"function": true, "method": true, "constructor": true}

// climbToCallable handles a symbol-level target that is not callable and has no
// call edge (a parameter or variable a path:line landed on): it returns the
// nearest enclosing function, method or constructor (by parent_id) and a note
// saying so. Otherwise it returns n unchanged and no note.
func climbToCallable(ctx context.Context, db *sql.DB, n gNode, kinds []string) (gNode, string) {
	if callableSymbolKinds[n.Kind] || !strings.HasPrefix(n.Key, "s") {
		return n, ""
	}
	id, err := strconv.ParseInt(n.Key[1:], 10, 64)
	if err != nil {
		return n, ""
	}
	var edges int
	if db.QueryRowContext(ctx, `SELECT count(*) FROM edges WHERE kind IN (`+kindList(kinds)+`) AND (src_symbol_id=?1 OR dst_symbol_id=?1)`, id).Scan(&edges) != nil || edges > 0 {
		return n, ""
	}
	cur := id
	for range 32 { // a parent chain is shallow; the bound only guards a corrupt cycle
		var parent sql.NullInt64
		if db.QueryRowContext(ctx, `SELECT parent_id FROM symbols WHERE id=?`, cur).Scan(&parent) != nil || !parent.Valid {
			return n, ""
		}
		cur = parent.Int64
		rows, err := db.QueryContext(ctx, symSelect+` WHERE s.id=?`, cur)
		if err != nil {
			return n, ""
		}
		got, err := scanSyms(rows)
		if err != nil || len(got) != 1 {
			return n, ""
		}
		if callableSymbolKinds[got[0].Kind] {
			up := symRowNode(got[0])
			return up, fmt.Sprintf("resolved %s to enclosing %s %s", n.Name, up.Kind, up.Name)
		}
	}
	return n, ""
}

// graphAnswer is what a graph answer counts for the savings statistics: its
// results (the neighbours, or with --tests the tests found), the hops the walk
// reached, and the files it names in node order (at package level, where the
// nodes are directories, the files of the first call site of each edge).
func graphAnswer(run *graphRun) (n, hops int, files []string) {
	hops = 1
	for _, nd := range run.Res.Nodes {
		hops = max(hops, nd.Depth)
		if run.Level != "package" {
			files = append(files, nd.Path)
		}
	}
	for _, e := range run.Res.Edges {
		hops = max(hops, e.Depth)
		if run.Level == "package" {
			files = append(files, e.Path)
		}
	}
	n = len(run.Res.Nodes) - 1
	if run.Tests {
		n = len(run.TestsFound)
	}
	return n, hops, files
}

func cmdGraph(args []string, out, errw io.Writer) int {
	fs := newFlags("graph", errw)
	dir := fs.String("dir", "both", "in, out or both")
	depth := fs.Int("depth", 2, "hops to walk (1 to 10)")
	capN := fs.Int("cap", 25, "most neighbours kept per node and direction")
	level := fs.String("level", "symbol", "symbol, file or package")
	kindsFlag := fs.String("kinds", "", "edge kinds to follow, comma list of calls, implements, extends, uses (default calls, implements, extends; uses are the references that are not calls, see `usages`; symbol level only; --level file|package also accepts imports, rolled up from the import edges, and not uses: see deps). implements,extends is the type hierarchy: supertypes with --dir out, subtypes with --dir in")
	tests := fs.Bool("tests", false, "list the test symbols that reach TARGET (inbound only)")
	exact := fs.Bool("exact", false, "follow only edges with provenance exact (edge provenance, extractors/README.md 1.7)")
	summaries := fs.Bool("summaries", false, "show the stored summary of each symbol node (text: an indented line, cut at 120 characters; JSON: a summary field; symbol level)")
	budget := fs.Int("budget", 10000, "most characters of text output; the farthest nodes are left out first, and the header says how many")
	asJSON := fs.Bool("json", false, "print JSON (schema code-graph/1; --budget does not apply: the whole walk is printed, with the cap cuts in more_in/more_out and truncated)")
	pos, err := parseInterspersed(fs, args)
	dirSet, kindsSet := false, false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "dir":
			dirSet = true
		case "kinds":
			kindsSet = true
		}
	})
	kinds, kindsOK := parseGraphKinds(*kindsFlag)
	rollKinds := kindsSet && *level != "symbol" && !*tests // file and package levels follow imports too (see deps)
	if rollKinds {
		kinds, kindsOK = parseDepKinds(*kindsFlag)
	}
	switch {
	case err != nil, len(pos) != 1, *depth < 1, *capN < 1, *budget < 200,
		*dir != "in" && *dir != "out" && *dir != "both",
		*level != "symbol" && *level != "file" && *level != "package",
		!kindsOK, kindsSet && (*tests || (*level != "symbol" && !rollKinds)),
		*tests && (*level != "symbol" || (dirSet && *dir == "out")):
		fmt.Fprintln(errw, graphUsage)
		return 2
	}
	d := min(*depth, graphMaxDepth)
	if *tests {
		*dir = "in"
	}
	if (*level != "symbol" && !rollKinds) || *tests {
		kinds = []string{"calls"} // file, package and tests answers are call graphs
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "graph: %v", err)
	}
	defer st.Close()
	rec, out := newCallRec("graph", out)
	rec.open(st, root, errw)
	defer rec.flush()
	ctx := context.Background()
	target, ok := graphTarget(ctx, st, root, "graph", *level, pos[0], errw)
	if !ok {
		return 1
	}
	climbNote := ""
	if *level == "symbol" {
		target, climbNote = climbToCallable(ctx, st.DB(), target, kinds)
	}
	var src gSource
	var sg *symGraph
	if *level == "symbol" {
		sg = newSymGraph(ctx, st.DB(), *exact, kinds)
		src = sg
	} else {
		if rollKinds {
			dg, err := loadDepGraph(ctx, st.DB(), *level, kinds, *exact)
			if err != nil {
				return fail(errw, "graph: %v", err)
			}
			src = dg
		} else {
			rg, err := loadRollGraph(ctx, st.DB(), *level, *exact)
			if err != nil {
				return fail(errw, "graph: %v", err)
			}
			src = rg
		}
	}
	// when the cap cuts: --tests keeps the test symbols, otherwise the production
	// symbols stay, since callers from production code matter more for impact
	prefer := []func(gNode) bool{func(n gNode) bool { return !isTestPath(n.Path) }}
	if *tests {
		prefer[0] = func(n gNode) bool { return isTestPath(n.Path) }
	}
	res, err := walkGraph(src, target, *dir, d, *capN, prefer...)
	if err != nil {
		return fail(errw, "graph: %v", err)
	}
	if *tests { // --tests keeps its own cap rules and notes
		res.CutTests = 0
		for _, n := range res.Nodes {
			n.MoreInTests, n.MoreOutTests = 0, 0
		}
	}
	run := &graphRun{Target: target, Dir: *dir, Depth: d, Cap: *capN, Level: *level, Tests: *tests, Exact: *exact, Kinds: kinds, Roll: rollKinds, Res: res}
	if sg != nil && slices.Contains(kinds, "calls") { // twin notes compare call sites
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
	if climbNote != "" {
		run.Notes = append(run.Notes, climbNote)
	}
	if *depth > graphMaxDepth {
		run.Notes = append(run.Notes, fmt.Sprintf("depth limited to %d", graphMaxDepth))
		run.DepthClamped = true
	}
	run.Stale = staleCount(ctx, st.DB(), root, *level, res.Nodes)
	if *summaries && *level == "symbol" {
		run.Summaries = nodeSummaries(ctx, st.DB(), res.Nodes)
	}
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
	rec.answer(graphAnswer(run))
	if *asJSON {
		printJSON(out, run.json())
		return 0
	}
	if empty {
		what := "call edges around " + target.Name
		relOnly := !slices.Contains(kinds, "calls")
		if relOnly {
			what = "type relations around " + target.Name
		}
		if *tests {
			what = "tests reaching " + target.Name + " within depth " + strconv.Itoa(d)
		}
		if climbNote != "" {
			fmt.Fprintf(errw, "graph: %s\n", climbNote)
		}
		if relOnly {
			noRelationsNote(ctx, st, errw, what, kinds)
			return 0
		}
		noEdgesNote(ctx, st, errw, what, *exact)
		return 0
	}
	fmt.Fprint(out, run.text(*budget))
	return 0
}

// ---- edge kinds -----------------------------------------------------------------

// graphKindOrder are the edge kinds graph can follow at symbol level, in the order
// they are listed and printed. calls are call sites; implements and extends are the
// type relations (src is the implementing type or method, or the subtype, dst the
// interface or supertype; supertypes are the "out" direction, subtypes "in").
var graphKindOrder = []string{"calls", "implements", "extends", "uses"}

// graphDefaultKinds are the kinds a walk follows without --kinds.
var graphDefaultKinds = []string{"calls", "implements", "extends"}

func graphKindRank(k string) int {
	for i, o := range graphKindOrder {
		if o == k {
			return i
		}
	}
	return len(graphKindOrder)
}

// parseGraphKinds reads a --kinds value: a comma list of graph kinds, each once.
// The empty string is every kind.
func parseGraphKinds(s string) ([]string, bool) {
	if strings.TrimSpace(s) == "" {
		return append([]string(nil), graphDefaultKinds...), true
	}
	seen := map[string]bool{}
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if graphKindRank(p) == len(graphKindOrder) || seen[p] {
			return nil, false
		}
		seen[p] = true
	}
	var out []string
	for _, k := range graphKindOrder {
		if seen[k] {
			out = append(out, k)
		}
	}
	return out, true
}

func sameKinds(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// kindList is the SQL list of quoted kinds; the values come from graphKindOrder only.
func kindList(kinds []string) string {
	q := make([]string, len(kinds))
	for i, k := range kinds {
		q[i] = "'" + k + "'"
	}
	return strings.Join(q, ",")
}

func (e gEdge) hasCalls() bool {
	if len(e.Kinds) == 0 {
		return true
	}
	for _, k := range e.Kinds {
		if k == "calls" || k == "uses" {
			return true
		}
	}
	return false
}

// hasRelation says the edge stands for at least one type relation.
func (e gEdge) hasRelation() bool {
	for _, k := range e.Kinds {
		if k != "calls" {
			return true
		}
	}
	return false
}

func (e gEdge) kindsOrCalls() []string {
	if len(e.Kinds) == 0 {
		return []string{"calls"}
	}
	return e.Kinds
}

func (r *graphRun) kindsOrCalls() []string {
	if len(r.Kinds) == 0 {
		return []string{"calls"}
	}
	return r.Kinds
}

// noRelationsNote explains an empty answer of a walk that follows type relations only.
func noRelationsNote(ctx context.Context, st *store.Store, errw io.Writer, what string, kinds []string) {
	n := count(ctx, st.DB(), `SELECT count(*) FROM edges WHERE kind IN (`+kindList(kinds)+`)`)
	if n == 0 {
		fmt.Fprintf(errw, "no %s found; the index has no %s edges (the language server must advertise implementation or type hierarchy; run `code-index index` without --no-edges)\n", what, strings.Join(kinds, "/"))
		return
	}
	fmt.Fprintf(errw, "no %s found (the index has %d %s edge(s))\n", what, n, strings.Join(kinds, "/"))
}

// Edge kind filters for the counts of status and stats: type relations
// (implements, extends) are counted apart, so the call-graph numbers keep their meaning.
const (
	relationEdgeKinds = `kind IN ('implements','extends')`
	callEdgeKinds     = `kind NOT IN ('implements','extends','uses') AND NOT (kind='imports' AND source='tool')`
	// the imports a provider read from the toolchain (source tool) are counted apart too; the imports
	// of the bash and PowerShell extractors stay among the edges, as before
	importEdgeKinds = `kind='imports' AND source='tool'`
)
