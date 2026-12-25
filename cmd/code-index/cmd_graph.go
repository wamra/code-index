package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"

	"github.com/wamra/code-index/internal/store"
)

// edgeOut is one call edge as printed. Line and Col are 1-based and point at
// the call site (Path is the file that contains it).
type edgeOut struct {
	Kind       string `json:"kind"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Col        int    `json:"col"`
	From       string `json:"from"`      // caller qualified name; the file path for top-level code
	FromKind   string `json:"from_kind"` // symbol kind, or "file"
	To         string `json:"to"`        // callee qualified name; the expression text for dynamic calls
	ToKind     string `json:"to_kind"`   // symbol kind, or "" when no workspace symbol
	Via        string `json:"via,omitempty"`
	Source     string `json:"source"`
	Confidence string `json:"confidence"`
	Reason     string `json:"reason,omitempty"` // why the extractor chose the edge; empty when it said nothing
	// Provenance is how the destination was found: exact, inferred or unknown (an edge
	// written before provenance existed, until its language is indexed again).
	Provenance string `json:"provenance"`
	Depth      int    `json:"depth,omitempty"`
	srcID      int64
	dstID      int64
	// Risk is set by impact only (see cmd_impact_risk.go).
	Risk *edgeRisk `json:"risk,omitempty"`
	// Summary is set by --summaries: the summary of the symbol the text line names
	// (the calling side for callers and impact, the called one for callees).
	Summary string `json:"summary,omitempty"`
}

const edgeSelect = `SELECT COALESCE(e.src_symbol_id,0), COALESCE(e.dst_symbol_id,0), COALESCE(e.dst_name,''), e.kind, f.path, e.line+1, e.col+1,
	e.source, e.confidence, COALESCE(e.reason,''), e.provenance, COALESCE(ss.qualified_name,''), COALESCE(ss.kind,''), COALESCE(ds.qualified_name,''), COALESCE(ds.kind,'')
	FROM edges e JOIN files f ON f.id = e.file_id
	LEFT JOIN symbols ss ON ss.id = e.src_symbol_id LEFT JOIN symbols ds ON ds.id = e.dst_symbol_id`

func queryEdges(ctx context.Context, db *sql.DB, where string, args ...any) ([]edgeOut, error) {
	rows, err := db.QueryContext(ctx, edgeSelect+" "+where+" ORDER BY f.path, e.line, e.col, e.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []edgeOut
	for rows.Next() {
		var e edgeOut
		var dstName string
		if err := rows.Scan(&e.srcID, &e.dstID, &dstName, &e.Kind, &e.Path, &e.Line, &e.Col, &e.Source, &e.Confidence, &e.Reason, &e.Provenance, &e.From, &e.FromKind, &e.To, &e.ToKind); err != nil {
			return nil, err
		}
		if e.srcID == 0 {
			e.From, e.FromKind = e.Path, "file"
		}
		if e.dstID == 0 {
			e.To = dstName
		}
		if e.Confidence == "alias" && dstName != "" {
			e.Via = dstName
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// tag is "[source confidence] [provenance]", or "[source confidence reason] [provenance]"
// when the edge has a reason.
func (e edgeOut) tag() string {
	t := e.Source + " " + e.Confidence
	if e.Reason != "" {
		t += " " + e.Reason
	}
	return "[" + t + "] [" + e.Provenance + "]"
}

// exactOnly is the extra WHERE condition of the --exact flag.
func exactOnly(exact bool) string {
	if exact {
		return " AND e.provenance = 'exact'"
	}
	return ""
}

func (e edgeOut) name(callers bool) string {
	n := e.To
	if callers {
		n = e.From
		if e.FromKind == "file" {
			n += " (top level)"
		}
	}
	if e.Via != "" {
		n += " (via " + e.Via + ")"
	}
	return n
}

// graphSymbol resolves the SYMBOL argument like `show`; an alias is followed
// to the function it stands for. It prints the candidates on ambiguity and
// returns ok=false after printing its own error.
func graphSymbol(ctx context.Context, st *store.Store, root, cmd, arg string, errw io.Writer) (symRow, bool) {
	got, err := resolveSymbol(ctx, st, root, arg)
	switch {
	case err != nil:
		fmt.Fprintf(errw, "%s: %v\n", cmd, err)
		return symRow{}, false
	case len(got) == 0:
		fmt.Fprintf(errw, "%s: no symbol matches %q\n", cmd, arg)
		return symRow{}, false
	case len(got) > 1:
		fmt.Fprintf(errw, "%s: %q is ambiguous (%d candidates); pick one by qualified name or path:line\n", cmd, arg, len(got))
		for _, g := range got {
			fmt.Fprintf(errw, "  %s %s  %s:%d\n", g.Kind, g.Qualified, g.Path, g.StartLine)
		}
		return symRow{}, false
	}
	r := got[0]
	if r.Kind == "alias" {
		var dst int64
		_ = st.DB().QueryRowContext(ctx, `SELECT COALESCE(dst_symbol_id,0) FROM edges WHERE kind='alias_of' AND src_symbol_id=?`, r.ID).Scan(&dst)
		if dst != 0 {
			rows, err := st.DB().QueryContext(ctx, symSelect+` WHERE s.id=?`, dst)
			if err == nil {
				if t, _ := scanSyms(rows); len(t) == 1 {
					fmt.Fprintf(errw, "%s: %s is an alias of %s\n", cmd, r.Qualified, t[0].Qualified)
					return t[0], true
				}
			}
		}
	}
	return r, true
}

type symRef struct {
	Qualified string `json:"qualified_name"`
	Kind      string `json:"kind"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
}

func ref(r symRow) symRef { return symRef{r.Qualified, r.Kind, r.Path, r.StartLine} }

func printJSON(out io.Writer, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Fprintln(out, string(b))
}

func noEdgesNote(ctx context.Context, st *store.Store, errw io.Writer, what string, exact bool) {
	n := count(ctx, st.DB(), `SELECT count(*) FROM edges WHERE kind='calls'`)
	switch {
	case n == 0:
		fmt.Fprintf(errw, "no %s found; the index has no call edges (run `code-index index` without --no-edges)\n", what)
	case exact:
		ex := count(ctx, st.DB(), `SELECT count(*) FROM edges WHERE kind='calls' AND provenance='exact'`)
		unk := count(ctx, st.DB(), `SELECT count(*) FROM edges WHERE kind='calls' AND provenance='unknown'`)
		fmt.Fprintf(errw, "no %s found with --exact (the index has %d call edge(s): %d exact, %d unknown)\n", what, n, ex, unk)
		if unk > 0 {
			fmt.Fprintln(errw, "unknown edges were written before provenance existed; they get a provenance when a file of their language is indexed again (a changed file, or `code-index index --force`)")
		}
	default:
		fmt.Fprintf(errw, "no %s found (the index has %d call edge(s))\n", what, n)
	}
}

// edgePaths are the files of the call sites of edges, in the order given.
func edgePaths(edges []edgeOut) []string {
	p := make([]string, 0, len(edges))
	for _, e := range edges {
		p = append(p, e.Path)
	}
	return p
}

// maxDepth is the deepest level any of edges was reached at, at least 1.
func maxDepth(edges []edgeOut) int {
	d := 1
	for _, e := range edges {
		d = max(d, e.Depth)
	}
	return d
}

func cmdCallers(args []string, out, errw io.Writer) int {
	return cmdNeighbors("callers", true, args, out, errw)
}
func cmdCallees(args []string, out, errw io.Writer) int {
	return cmdNeighbors("callees", false, args, out, errw)
}

func cmdNeighbors(name string, callers bool, args []string, out, errw io.Writer) int {
	fs := newFlags(name, errw)
	asJSON := fs.Bool("json", false, "print JSON")
	exact := fs.Bool("exact", false, "follow only edges with provenance exact (edge provenance, extractors/README.md 1.7)")
	summaries := fs.Bool("summaries", false, "show the stored summary of each symbol listed (text: an indented line, cut at 120 characters; JSON: a summary field)")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 1 {
		fmt.Fprintf(errw, "%s: exactly one SYMBOL is required\n", name)
		return 2
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "%s: %v", name, err)
	}
	defer st.Close()
	rec, out := newCallRec(name, out)
	rec.open(st, root, errw)
	defer rec.flush()
	ctx := context.Background()
	var sym symRow
	var edges []edgeOut
	var fileID int64
	if !callers {
		// A file path names the calls made at the top level of that file.
		p := filepath.ToSlash(pos[0])
		_ = st.DB().QueryRowContext(ctx, `SELECT id FROM files WHERE path = ?1 OR path LIKE '%/' || ?1`, p).Scan(&fileID)
		if fileID != 0 {
			if g, _ := resolveSymbol(ctx, st, root, pos[0]); len(g) > 0 {
				fileID = 0 // a symbol of that name wins
			}
		}
	}
	if fileID != 0 {
		sym = symRow{Qualified: pos[0], Kind: "file", Path: pos[0], StartLine: 1}
		edges, err = queryEdges(ctx, st.DB(), `WHERE e.kind='calls' AND e.src_symbol_id IS NULL AND e.file_id=?`+exactOnly(*exact), fileID)
	} else {
		var ok bool
		if sym, ok = graphSymbol(ctx, st, root, name, pos[0], errw); !ok {
			return 1
		}
		where := `WHERE e.kind='calls' AND e.src_symbol_id=?`
		if callers {
			where = `WHERE e.kind='calls' AND e.dst_symbol_id=?`
		}
		where += exactOnly(*exact)
		edges, err = queryEdges(ctx, st.DB(), where, sym.ID)
	}
	if err != nil {
		return fail(errw, "%s: %v", name, err)
	}
	rec.answer(len(edges), 1, edgePaths(edges))
	if *summaries {
		addEdgeSummaries(ctx, st.DB(), edges, callers)
	}
	stale := staleAmong(ctx, st.DB(), root, append(edgePaths(edges), sym.Path)...)
	if *asJSON {
		if edges == nil {
			edges = []edgeOut{}
		}
		printJSON(out, struct {
			Symbol     symRef    `json:"symbol"`
			Edges      []edgeOut `json:"edges"`
			StaleFiles int       `json:"stale_files,omitempty"`
		}{ref(sym), edges, stale})
		return 0
	}
	for _, e := range edges {
		fmt.Fprintf(out, "%s:%d  %s  %s\n", e.Path, e.Line, e.name(callers), e.tag())
		if e.Summary != "" {
			fmt.Fprintln(out, summaryLine(e.Summary))
		}
	}
	if len(edges) == 0 {
		noEdgesNote(ctx, st, errw, name+" of "+sym.Qualified, *exact)
	}
	printStaleNote(out, stale)
	return 0
}

// callerEdges is the transitive callers of the symbol id, up to depth levels:
// every call edge into the symbol, then into each caller, with Depth set, sorted
// by depth. Breadth-first; a symbol is expanded once, so cycles end and every
// edge is listed once; top-level code (no symbol) has no callers. With exact only
// edges whose provenance is exact are followed.
func callerEdges(ctx context.Context, db *sql.DB, id int64, depth int, exact bool) ([]edgeOut, error) {
	visited := map[int64]bool{id: true}
	frontier := []int64{id}
	var edges []edgeOut
	for level := 1; level <= depth && len(frontier) > 0; level++ {
		var next []int64
		for _, id := range frontier {
			es, err := queryEdges(ctx, db, `WHERE e.kind='calls' AND e.dst_symbol_id=?`+exactOnly(exact), id)
			if err != nil {
				return nil, err
			}
			for _, e := range es {
				e.Depth = level
				edges = append(edges, e)
				if e.srcID != 0 && !visited[e.srcID] {
					visited[e.srcID] = true
					next = append(next, e.srcID)
				}
			}
		}
		frontier = next
	}
	sort.SliceStable(edges, func(i, j int) bool { return edges[i].Depth < edges[j].Depth })
	return edges, nil
}

const impactUsage = "impact: usage: impact SYMBOL [--depth N] [--kinds calls,implements,extends,imports] [--exact] [--summaries] [--json]   |   impact --diff [REF] [--depth N] [--kinds calls,implements,extends,imports] [--limit N] [--exact] [--json]   (N >= 1; --summaries needs a SYMBOL, not --diff; --limit needs --diff; --kinds default calls)"

func cmdImpact(args []string, out, errw io.Writer) int {
	fs := newFlags("impact", errw)
	depth := fs.Int("depth", 3, "how many caller levels to follow")
	kindsFlag := fs.String("kinds", "", "edge kinds to follow, comma list of calls, implements, extends, imports (default calls); imports add the files that import the file or package of the symbol")
	asJSON := fs.Bool("json", false, "print JSON")
	exact := fs.Bool("exact", false, "follow only edges with provenance exact (edge provenance, extractors/README.md 1.7)")
	summaries := fs.Bool("summaries", false, "show the stored summary of each caller listed (text: an indented line, cut at 120 characters; JSON: a summary field)")
	var diff optionalValue
	fs.Var(&diff, "diff", "impact of the changed symbols of a git diff (against REF, default HEAD)")
	limit := fs.Int("limit", 0, "with --diff: most call sites listed per changed symbol (0 = all)")
	pos, err := parseInterspersed(fs, args)
	kinds, kindsOK := parseImpactKinds(*kindsFlag)
	if err != nil || *depth < 1 || *limit < 0 || !kindsOK || (diff.set && *summaries) {
		fmt.Fprintln(errw, impactUsage)
		return 2
	}
	d := min(*depth, 25)
	if diff.set {
		return cmdImpactDiff(diff, pos, d, *limit, kinds, *exact, *asJSON, out, errw)
	}
	if len(pos) != 1 || *limit != 0 {
		fmt.Fprintln(errw, impactUsage)
		return 2
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "impact: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	rec, out := newCallRec("impact", out)
	rec.open(st, root, errw)
	defer rec.flush()
	sym, ok := graphSymbol(ctx, st, root, "impact", pos[0], errw)
	if !ok {
		return 1
	}
	edges, err := impactEdgesKinds(ctx, st.DB(), sym.ID, sym.Path, d, *exact, kinds)
	if err != nil {
		return fail(errw, "impact: %v", err)
	}
	rec.answer(len(edges), maxDepth(edges), edgePaths(edges))
	if *summaries {
		addEdgeSummaries(ctx, st.DB(), edges, true)
	}
	stale := staleAmong(ctx, st.DB(), root, append(edgePaths(edges), sym.Path)...)
	if *asJSON {
		if edges == nil {
			edges = []edgeOut{}
		}
		printJSON(out, struct {
			Symbol     symRef    `json:"symbol"`
			Depth      int       `json:"depth"`
			Kinds      []string  `json:"kinds,omitempty"`
			Edges      []edgeOut `json:"edges"`
			StaleFiles int       `json:"stale_files,omitempty"`
		}{ref(sym), d, jsonKinds(kinds), edges, stale})
		return 0
	}
	for _, e := range edges {
		fmt.Fprintf(out, "d%d  %s:%d  %s -> %s  %s%s\n", e.Depth, e.Path, e.Line, e.name(true), e.To, e.tag(), e.riskTag())
		if e.Summary != "" {
			fmt.Fprintln(out, summaryLine(e.Summary))
		}
	}
	if len(edges) == 0 {
		noEdgesNote(ctx, st, errw, "callers of "+sym.Qualified, *exact)
	}
	printStaleNote(out, stale)
	return 0
}

func cmdPath(args []string, out, errw io.Writer) int {
	fs := newFlags("path", errw)
	asJSON := fs.Bool("json", false, "print JSON")
	exact := fs.Bool("exact", false, "follow only edges with provenance exact (edge provenance, extractors/README.md 1.7)")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 2 {
		fmt.Fprintln(errw, "path: usage: path FROM TO [--exact] [--json]")
		return 2
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "path: %v", err)
	}
	defer st.Close()
	rec, out := newCallRec("path", out)
	rec.open(st, root, errw)
	defer rec.flush()
	ctx := context.Background()
	from, ok := graphSymbol(ctx, st, root, "path", pos[0], errw)
	if !ok {
		return 1
	}
	to, ok := graphSymbol(ctx, st, root, "path", pos[1], errw)
	if !ok {
		return 1
	}
	adj := map[int64][]int64{}
	adjQuery := `SELECT DISTINCT src_symbol_id, dst_symbol_id FROM edges
		WHERE kind='calls' AND src_symbol_id IS NOT NULL AND dst_symbol_id IS NOT NULL`
	if *exact {
		adjQuery += ` AND provenance = 'exact'`
	}
	rows, err := st.DB().QueryContext(ctx, adjQuery+` ORDER BY 1, 2`)
	if err != nil {
		return fail(errw, "path: %v", err)
	}
	for rows.Next() {
		var a, b int64
		if rows.Scan(&a, &b) == nil {
			adj[a] = append(adj[a], b)
		}
	}
	rows.Close()
	prev := map[int64]int64{from.ID: 0}
	queue := []int64{from.ID}
	for len(queue) > 0 {
		if _, reached := prev[to.ID]; reached {
			break
		}
		cur := queue[0]
		queue = queue[1:]
		for _, n := range adj[cur] {
			if _, seen := prev[n]; !seen {
				prev[n] = cur
				queue = append(queue, n)
			}
		}
	}
	if _, reached := prev[to.ID]; !reached || from.ID == to.ID {
		if *exact {
			noEdgesNote(ctx, st, errw, "call path from "+from.Qualified+" to "+to.Qualified, true)
			return 1
		}
		fmt.Fprintf(errw, "path: no call path from %s to %s\n", from.Qualified, to.Qualified)
		return 1
	}
	var chain []int64
	for n := to.ID; n != from.ID; n = prev[n] {
		chain = append([]int64{n}, chain...)
	}
	var edges []edgeOut
	at := from.ID
	for i, n := range chain {
		es, err := queryEdges(ctx, st.DB(), `WHERE e.kind='calls' AND e.src_symbol_id=? AND e.dst_symbol_id=?`+exactOnly(*exact), at, n)
		if err != nil || len(es) == 0 {
			return fail(errw, "path: lost the edge %d -> %d", at, n)
		}
		// several call sites can join the same two symbols: show the most trustworthy one
		best := es[0]
		for _, e := range es[1:] {
			if store.ProvenanceRank(e.Provenance) > store.ProvenanceRank(best.Provenance) {
				best = e
			}
		}
		best.Depth = i + 1
		edges = append(edges, best)
		at = n
	}
	// the weakest hop: the lowest provenance rank, the first one when several tie
	weakest := 0
	for i, e := range edges {
		if store.ProvenanceRank(e.Provenance) < store.ProvenanceRank(edges[weakest].Provenance) {
			weakest = i
		}
	}
	rec.answer(len(edges), len(edges), edgePaths(edges))
	stale := staleAmong(ctx, st.DB(), root, append(edgePaths(edges), from.Path, to.Path)...)
	if *asJSON {
		printJSON(out, struct {
			From              symRef    `json:"from"`
			To                symRef    `json:"to"`
			Edges             []edgeOut `json:"edges"`
			WeakestProvenance string    `json:"weakest_provenance"`
			WeakestHop        int       `json:"weakest_hop"`
			StaleFiles        int       `json:"stale_files,omitempty"`
		}{ref(from), ref(to), edges, edges[weakest].Provenance, weakest + 1, stale})
		return 0
	}
	for _, e := range edges {
		fmt.Fprintf(out, "%s:%d  %s -> %s  %s\n", e.Path, e.Line, e.From, e.name(false), e.tag())
	}
	w := edges[weakest]
	fmt.Fprintf(out, "weakest hop: [%s] hop %d of %d, %s -> %s (%s:%d)\n", w.Provenance, weakest+1, len(edges), w.From, w.name(false), w.Path, w.Line)
	printStaleNote(out, stale)
	return 0
}
