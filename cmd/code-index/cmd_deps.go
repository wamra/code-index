package main

import (
	"context"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"

	"github.com/wamra/code-index/internal/store"
)

// deps answers what a file or a package depends on and who depends on it, from the
// import edges and the symbol-level edges rolled up at query time. It only reads the index.

const (
	depsSchema = "code-deps/1"
	depsUsage  = "deps: usage: deps TARGET [--dir in|out|both] [--depth N] [--level file|package] [--kinds imports,calls,implements,extends] [--external] [--cycles [--tests]] [--cap N] [--budget CHARS] [--exact] [--json]   (N >= 1; depth is at most 10; CHARS >= 200; --cycles takes a directory as TARGET, . for all)"
)

type depsRun struct {
	Target   gNode
	Dir      string
	Depth    int
	Cap      int
	Level    string
	Exact    bool
	Kinds    []string
	External bool
	Res      *walkResult
	G        *depGraph
	Stale    int
	Notes    []string
}

func (r *depsRun) edgeText(e walkEdge) string {
	from, to := r.Res.Nodes[e.FromIdx].ID, r.Res.Nodes[e.ToIdx].ID
	s := fmt.Sprintf("%s -> %s %s %s:%d [%s %s]", from, to, r.G.kindCounts(e.From, e.To), e.Path, e.Line, e.Confidence, e.Provenance)
	if e.Mixed {
		s += " mixed"
	}
	return s
}

func (r *depsRun) header(nNodes, nEdges int, drop string) string {
	t := r.Target
	s := fmt.Sprintf("deps %s (%s) dir=%s depth=%d level=%s kinds=%s | %d nodes, %d edges | changed since index: %d files",
		t.Name, t.Kind, r.Dir, r.Depth, r.Level, strings.Join(r.Kinds, ","), nNodes, nEdges, r.Stale)
	if r.Res.Cut > 0 {
		s += fmt.Sprintf(" | cap %d cut %d neighbours", r.Cap, r.Res.Cut)
	}
	if drop != "" {
		s += " | " + drop
	}
	return s
}

// externalLines is the external modules of the shown nodes, one line per node.
func (r *depsRun) externalLines(nodes []*walkNode) []string {
	var out []string
	for _, n := range nodes {
		ext := r.G.externals(n.Key)
		if len(ext) == 0 {
			continue
		}
		var parts []string
		for i, u := range ext {
			if i == r.Cap {
				parts = append(parts, fmt.Sprintf("+%d more", len(ext)-r.Cap))
				break
			}
			parts = append(parts, fmt.Sprintf("%s x%d", u.Name, u.Count))
		}
		out = append(out, fmt.Sprintf("external %s %s: %s", n.ID, n.Name, strings.Join(parts, ", ")))
	}
	return out
}

func (r *depsRun) render(show []bool, budget int) string {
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
		b.WriteString(n.text(false))
		b.WriteByte('\n')
	}
	for _, e := range edges {
		b.WriteString(r.edgeText(e))
		b.WriteByte('\n')
	}
	if r.External {
		for _, l := range r.externalLines(nodes) {
			b.WriteString(l + "\n")
		}
	}
	for _, n := range r.Notes {
		b.WriteString("note: " + n + "\n")
	}
	return b.String()
}

func (r *depsRun) leftOut(show []bool, budget int) string {
	nodeTotal, nodeShown := map[int]int{}, map[int]int{}
	edgeTotal, edgeShown := map[int]int{}, map[int]int{}
	maxd := 0
	for i, n := range r.Res.Nodes {
		nodeTotal[n.Depth]++
		maxd = max(maxd, n.Depth)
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
	for d := 0; d <= maxd; d++ {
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

// text is the answer within budget characters: the nearer levels whole, then the nodes
// of the next level one by one (most dependencies first) while the output fits.
func (r *depsRun) text(budget int) string {
	n := len(r.Res.Nodes)
	maxd := 0
	for _, x := range r.Res.Nodes {
		maxd = max(maxd, x.Depth)
	}
	upTo := func(md int) []bool {
		show := make([]bool, n)
		for i, x := range r.Res.Nodes {
			show[i] = x.Depth <= md
		}
		return show
	}
	full := r.render(upTo(maxd), budget)
	if len(full) <= budget || maxd == 0 {
		return full
	}
	md := maxd - 1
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
	weight := map[int]int{}
	for _, e := range r.Res.Edges {
		for _, i := range []int{e.FromIdx, e.ToIdx} {
			weight[i] = max(weight[i], e.Sites)
		}
	}
	var idx []int
	for i, x := range r.Res.Nodes {
		if x.Depth == md+1 {
			idx = append(idx, i)
		}
	}
	sort.SliceStable(idx, func(a, b int) bool {
		if weight[idx[a]] != weight[idx[b]] {
			return weight[idx[a]] > weight[idx[b]]
		}
		return r.Res.Nodes[idx[a]].Name < r.Res.Nodes[idx[b]].Name
	})
	for _, i := range idx {
		show[i] = true
		t := r.render(show, budget)
		if len(t) > budget {
			break
		}
		best = t
	}
	return best
}

// ---- JSON ----------------------------------------------------------------------

type depsJSONEdge struct {
	From       string         `json:"from"`
	To         string         `json:"to"`
	Kinds      map[string]int `json:"kinds"` // edges per kind that make up the dependency
	Sites      int            `json:"sites"`
	Path       string         `json:"path"`
	Line       int            `json:"line"`
	Confidence string         `json:"confidence"`
	Provenance string         `json:"provenance"`
	Mixed      bool           `json:"mixed"`
	Depth      int            `json:"depth"`
	TestOnly   bool           `json:"test_only,omitempty"` // every site of the dependency is in a test file
}

type depsJSONExternal struct {
	Node  string `json:"node"`
	Name  string `json:"name"`
	Count int    `json:"count"`
	Path  string `json:"path"`
	Line  int    `json:"line"`
}

type depsJSONCycle struct {
	Members      []string `json:"members"`
	ThroughTests bool     `json:"through_tests"`
	Path         []string `json:"path"`
	Edges        []struct {
		From  string         `json:"from"`
		To    string         `json:"to"`
		Kinds map[string]int `json:"kinds"`
	} `json:"edges"`
}

type depsJSON struct {
	Schema     string             `json:"schema"`
	Target     graphJSONNode      `json:"target"`
	Dir        string             `json:"dir"`
	Depth      int                `json:"depth"`
	Cap        int                `json:"cap"`
	Level      string             `json:"level"`
	Exact      bool               `json:"exact"`
	Kinds      []string           `json:"kinds"`
	StaleFiles int                `json:"stale_files"`
	Nodes      []graphJSONNode    `json:"nodes"`
	Edges      []depsJSONEdge     `json:"edges"`
	External   []depsJSONExternal `json:"external,omitempty"`
	Notes      []string           `json:"notes"`
	Truncated  struct {
		ByCap         bool `json:"by_cap"`
		NeighboursCut int  `json:"neighbours_cut"`
		NodesWithMore int  `json:"nodes_with_more"`
		DepthClamped  bool `json:"depth_clamped"`
	} `json:"truncated"`
}

type depsCyclesJSON struct {
	Schema                string          `json:"schema"`
	Scope                 string          `json:"scope"`
	Level                 string          `json:"level"`
	Exact                 bool            `json:"exact"`
	Kinds                 []string        `json:"kinds"`
	Units                 int             `json:"units"`
	Cycles                []depsJSONCycle `json:"cycles"`
	Notes                 []string        `json:"notes"`
	StaleFiles            int             `json:"stale_files"`
	Tests                 bool            `json:"tests"`
	TestOnlyCyclesLeftOut int             `json:"test_only_cycles_left_out"`
}

func (r *depsRun) json(clamped bool) depsJSON {
	j := depsJSON{Schema: depsSchema, Dir: r.Dir, Depth: r.Depth, Cap: r.Cap, Level: r.Level, Exact: r.Exact, Kinds: r.Kinds, StaleFiles: r.Stale,
		Nodes: []graphJSONNode{}, Edges: []depsJSONEdge{}, Notes: append([]string{}, r.Notes...)}
	j.Target = jsonNode(r.Res.Nodes[0])
	for _, n := range r.Res.Nodes {
		j.Nodes = append(j.Nodes, jsonNode(n))
		if n.MoreIn > 0 || n.MoreOut > 0 {
			j.Truncated.NodesWithMore++
		}
	}
	for _, e := range r.Res.Edges {
		j.Edges = append(j.Edges, depsJSONEdge{r.Res.Nodes[e.FromIdx].ID, r.Res.Nodes[e.ToIdx].ID, r.G.counts[e.From+"\x00"+e.To], e.Sites, e.Path, e.Line, e.Confidence, e.Provenance, e.Mixed, e.Depth, r.G.testOnly[e.From+"\x00"+e.To]})
	}
	if r.External {
		for _, n := range r.Res.Nodes {
			for _, u := range r.G.externals(n.Key) {
				j.External = append(j.External, depsJSONExternal{n.ID, u.Name, u.Count, u.Path, u.Line})
			}
		}
	}
	j.Truncated.ByCap, j.Truncated.NeighboursCut, j.Truncated.DepthClamped = r.Res.Cut > 0, r.Res.Cut, clamped
	return j
}

// ---- the command ------------------------------------------------------------------

func cmdDeps(args []string, out, errw io.Writer) int {
	fs := newFlags("deps", errw)
	dir := fs.String("dir", "both", "in (who depends on TARGET), out (what TARGET depends on) or both")
	depth := fs.Int("depth", 2, "hops to walk (1 to 10)")
	capN := fs.Int("cap", 25, "most neighbours kept per node and direction")
	level := fs.String("level", "package", "file or package (a directory)")
	kindsFlag := fs.String("kinds", "", "edge kinds that make a dependency, comma list of imports, calls, implements, extends (default all four)")
	external := fs.Bool("external", false, "also list the modules outside the workspace that the nodes import")
	cycles := fs.Bool("cycles", false, "report the cycles between packages (or files with --level file) under TARGET, a directory (. for all), on the chosen kinds")
	tests := fs.Bool("tests", false, "with --cycles: also count the dependencies that only test files make, and mark the cycles that depend on them [through tests]")
	exact := fs.Bool("exact", false, "follow only edges with provenance exact (edge provenance, extractors/README.md 1.7)")
	budget := fs.Int("budget", 10000, "most characters of text output; the farthest nodes are left out first, and the header says how many")
	asJSON := fs.Bool("json", false, "print JSON (schema code-deps/1; --budget does not apply)")
	pos, err := parseInterspersed(fs, args)
	kinds, kindsOK := parseDepKinds(*kindsFlag)
	if err != nil || len(pos) != 1 || *depth < 1 || *capN < 1 || *budget < 200 || !kindsOK ||
		(*dir != "in" && *dir != "out" && *dir != "both") || (*level != "file" && *level != "package") {
		fmt.Fprintln(errw, depsUsage)
		return 2
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "deps: %v", err)
	}
	defer st.Close()
	rec, out := newCallRec("deps", out)
	rec.open(st, root, errw)
	defer rec.flush()
	ctx := context.Background()
	g, err := loadDepGraph(ctx, st.DB(), *level, kinds, *exact)
	if err != nil {
		return fail(errw, "deps: %v", err)
	}
	if *cycles {
		return depsCycles(ctx, st, root, g, pos[0], *exact, *tests, *asJSON, out, errw, rec)
	}
	target, ok := graphTarget(ctx, st, root, "deps", *level, pos[0], errw)
	if !ok {
		return 1
	}
	if *level == "file" && target.Kind != "file" && !g.files[target.Key] {
		target.Kind = "package"
	}
	d := min(*depth, graphMaxDepth)
	prefer := []func(gNode) bool{func(n gNode) bool { return !isTestPath(n.Path) }}
	res, err := walkGraph(g, target, *dir, d, *capN, prefer...)
	if err != nil {
		return fail(errw, "deps: %v", err)
	}
	run := &depsRun{Target: target, Dir: *dir, Depth: d, Cap: *capN, Level: *level, Exact: *exact, Kinds: kinds, External: *external, Res: res, G: g}
	run.Stale = staleCount(ctx, st.DB(), root, *level, res.Nodes)
	clamped := *depth > graphMaxDepth
	if clamped {
		run.Notes = append(run.Notes, fmt.Sprintf("depth limited to %d", graphMaxDepth))
	}
	if g.selfOnly > 0 {
		run.Notes = append(run.Notes, fmt.Sprintf("%d edge(s) stay inside one %s and are not dependencies", g.selfOnly, *level))
	}
	if containsKind(kinds, "imports") {
		if n := count(ctx, st.DB(), `SELECT count(*) FROM edges WHERE kind='imports'`); n == 0 {
			run.Notes = append(run.Notes, "the index has no import edges (index.imports is off, the language has no provider, or its tool is missing: see `code-index doctor`)")
		}
	}
	files := []string{}
	for _, n := range res.Nodes {
		files = append(files, n.Path)
	}
	hops := 1
	for _, e := range res.Edges {
		hops = max(hops, e.Depth)
	}
	rec.answer(len(res.Nodes)-1, hops, files)
	if *asJSON {
		printJSON(out, run.json(clamped))
		return 0
	}
	if len(res.Edges) == 0 && len(g.ext[target.Key]) == 0 {
		fmt.Fprint(out, run.text(*budget))
		fmt.Fprintf(errw, "no dependencies found around %s (kinds %s); %s\n", target.Name, strings.Join(kinds, ","), emptyHint())
		return 0
	}
	fmt.Fprint(out, run.text(*budget))
	return 0
}

// depsCycles reports the cycles of the graph under scope.
func depsCycles(ctx context.Context, st *store.Store, root string, g *depGraph, scopeArg string, exact, withTests, asJSON bool, out, errw io.Writer, rec *callRec) int {
	scope := strings.TrimSuffix(strings.TrimPrefix(path.Clean(strings.ReplaceAll(scopeArg, "\\", "/")), "./"), "/")
	in := func(u string) bool {
		return scope == "." || scope == "" || u == scope || strings.HasPrefix(u, scope+"/")
	}
	found, nodes := g.cycles(in, false)
	leftOut := 0
	all, allNodes := g.cycles(in, true)
	flagThroughTests(all, found)
	if withTests {
		found, nodes = all, allNodes
	} else {
		for _, c := range all {
			if c.ThroughTests {
				leftOut++
			}
		}
	}
	j := depsCyclesJSON{Schema: depsSchema, Scope: scope, Level: g.level, Exact: exact, Kinds: g.kinds, Units: nodes, Cycles: []depsJSONCycle{}, Notes: []string{}, Tests: withTests, TestOnlyCyclesLeftOut: leftOut}
	for _, c := range found {
		jc := depsJSONCycle{Members: c.Members, ThroughTests: c.ThroughTests, Path: c.Path}
		for i := 0; i+1 < len(c.Path); i++ {
			jc.Edges = append(jc.Edges, struct {
				From  string         `json:"from"`
				To    string         `json:"to"`
				Kinds map[string]int `json:"kinds"`
			}{c.Path[i], c.Path[i+1], g.counts[c.Path[i]+"\x00"+c.Path[i+1]]})
		}
		j.Cycles = append(j.Cycles, jc)
	}
	var seen []*walkNode
	for _, c := range found {
		for _, m := range c.Members {
			seen = append(seen, &walkNode{gNode: gNode{Path: m}})
		}
	}
	j.StaleFiles = staleCount(ctx, st.DB(), root, g.level, seen)
	files := []string{}
	for _, n := range seen {
		files = append(files, n.Path)
	}
	rec.answer(len(found), 1, files)
	if asJSON {
		printJSON(out, j)
		return 0
	}
	fmt.Fprintf(out, "deps %s --cycles level=%s kinds=%s | %d cycle(s) among %d %ss with dependencies | changed since index: %d files\n",
		scope, g.level, strings.Join(g.kinds, ","), len(found), nodes, g.level, j.StaleFiles)
	for i, c := range found {
		mark := ""
		if c.ThroughTests {
			mark = " [through tests]"
		}
		fmt.Fprintf(out, "cycle %d: %d %ss: %s%s\n", i+1, len(c.Members), g.level, strings.Join(c.Members, ", "), mark)
		for k := 0; k+1 < len(c.Path); k++ {
			fmt.Fprintf(out, "  %s -> %s %s\n", c.Path[k], c.Path[k+1], g.kindCounts(c.Path[k], c.Path[k+1]))
		}
	}
	if leftOut > 0 {
		fmt.Fprintf(out, "%d cycle(s) exist only through test files and are left out; --tests lists them\n", leftOut)
	}
	if len(found) == 0 {
		fmt.Fprintf(errw, "no cycles under %s on kinds %s\n", scope, strings.Join(g.kinds, ","))
	}
	return 0
}

// emptyHint says what to check when TARGET has no dependency.
func emptyHint() string {
	return "check that TARGET is an indexed file or directory (a directory is one package: its subdirectories are other packages)"
}

// flagThroughTests marks each cycle of all whose group of units is not also a group of
// base, the cycles found without the dependencies that only test files make.
func flagThroughTests(all, base []depCycle) {
	have := map[string]bool{}
	for _, c := range base {
		have[strings.Join(c.Members, "\x00")] = true
	}
	for i := range all {
		all[i].ThroughTests = !have[strings.Join(all[i].Members, "\x00")]
	}
}
