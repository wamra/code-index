package main

import (
	"context"
	"database/sql"
	"path"
	"sort"
	"strconv"
	"strings"
)

// The dependency graph of files or packages (directories), rolled up at query time from
// the symbol-level edges (calls, implements, extends) and the import edges. Nothing of
// it is stored.

// depKindOrder are the edge kinds a dependency can have, in the order they are listed.
var depKindOrder = []string{"imports", "calls", "implements", "extends"}

func depKindRank(k string) int {
	for i, o := range depKindOrder {
		if o == k {
			return i
		}
	}
	return len(depKindOrder)
}

// parseDepKinds reads a --kinds value: a comma list of dependency kinds, each once.
// The empty string is every kind.
func parseDepKinds(s string) ([]string, bool) {
	if strings.TrimSpace(s) == "" {
		return append([]string(nil), depKindOrder...), true
	}
	seen := map[string]bool{}
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if depKindRank(p) == len(depKindOrder) || seen[p] {
			return nil, false
		}
		seen[p] = true
	}
	var out []string
	for _, k := range depKindOrder {
		if seen[k] {
			out = append(out, k)
		}
	}
	return out, true
}

// depRow is one edge before it is rolled up.
type depRow struct {
	kind, from, to, path, conf, prov string
	line                             int
}

// extUse is the use of one external module by one unit.
type extUse struct {
	Name  string
	Count int
	Path  string // the first file that imports it
	Line  int
}

// depGraph is a gSource over the rolled-up edges.
type depGraph struct {
	level    string
	kinds    []string
	files    map[string]bool // indexed file paths
	in, out  map[string][]gNbr
	counts   map[string]map[string]int // from \x00 to -> kind -> edges
	ext      map[string]map[string]*extUse
	unres    map[string]int
	testOnly map[string]bool // from \x00 to -> every site of the dependency is in a test file
	selfOnly int
	edges    int // pairs
}

// unit is the node an indexed file or a directory target belongs to at this level.
func (g *depGraph) unitOfFile(p string) string { return rollUnit(g.level, p) }

// unitOfTarget is the node an import target belongs to: a file rolls up like any file;
// a target that is no indexed file is a directory (a Go package), a node of its own.
func (g *depGraph) unitOfTarget(t string) string {
	if g.files[t] {
		return g.unitOfFile(t)
	}
	return path.Clean(strings.TrimSuffix(t, "/"))
}

func (g *depGraph) node(unit string) gNode {
	k := g.level
	if g.level == "file" && !g.files[unit] {
		k = "package"
	}
	return gNode{Key: unit, Kind: k, Name: unit, Path: unit}
}

func (g *depGraph) Neighbours(key, dir string) ([]gNbr, int, error) {
	if dir == "out" {
		return append([]gNbr(nil), g.out[key]...), g.unres[key], nil
	}
	return append([]gNbr(nil), g.in[key]...), 0, nil
}

// loadDepGraph rolls the edges of kinds up to level. With exact only edges whose
// provenance is exact count.
func loadDepGraph(ctx context.Context, db *sql.DB, level string, kinds []string, exact bool) (*depGraph, error) {
	g := &depGraph{level: level, kinds: kinds, files: map[string]bool{}, in: map[string][]gNbr{}, out: map[string][]gNbr{},
		counts: map[string]map[string]int{}, ext: map[string]map[string]*extUse{}, unres: map[string]int{}}
	rows, err := db.QueryContext(ctx, `SELECT path FROM files`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return nil, err
		}
		g.files[p] = true
	}
	rows.Close()

	var all []depRow
	var symKinds []string
	for _, k := range kinds {
		if k != "imports" {
			symKinds = append(symKinds, k)
		}
	}
	if len(symKinds) > 0 {
		rows, err := db.QueryContext(ctx, `SELECT f.path, COALESCE(df.path,''), e.kind, e.line+1, e.confidence, e.provenance
			FROM edges e JOIN files f ON f.id = e.file_id
			LEFT JOIN symbols ds ON ds.id = e.dst_symbol_id LEFT JOIN files df ON df.id = ds.file_id
			WHERE e.kind IN (`+kindList(symKinds)+`)`+exactOnly(exact))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var sp, dp string
			var r depRow
			if err := rows.Scan(&sp, &dp, &r.kind, &r.line, &r.conf, &r.prov); err != nil {
				rows.Close()
				return nil, err
			}
			r.from, r.path = g.unitOfFile(sp), sp
			if dp == "" {
				if r.kind == "calls" {
					g.unres[r.from]++
				}
				continue
			}
			r.to = g.unitOfFile(dp)
			all = append(all, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if containsKind(kinds, "imports") {
		rows, err := db.QueryContext(ctx, `SELECT f.path, COALESCE(e.dst_name,''), COALESCE(e.reason,''), e.source, e.line+1, e.confidence, e.provenance
			FROM edges e JOIN files f ON f.id = e.file_id WHERE e.kind='imports'`+exactOnly(exact))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var sp, dst, reason, source string
			r := depRow{kind: "imports"}
			if err := rows.Scan(&sp, &dst, &reason, &source, &r.line, &r.conf, &r.prov); err != nil {
				rows.Close()
				return nil, err
			}
			if dst == "" {
				continue
			}
			r.from, r.path = g.unitOfFile(sp), sp
			if isExternalImport(source, reason) {
				m := g.ext[r.from]
				if m == nil {
					m = map[string]*extUse{}
					g.ext[r.from] = m
				}
				u := m[dst]
				if u == nil {
					u = &extUse{Name: dst, Path: sp, Line: r.line}
					m[dst] = u
				}
				u.Count++
				continue
			}
			r.to = g.unitOfTarget(dst)
			all = append(all, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		switch {
		case a.path != b.path:
			return a.path < b.path
		case a.line != b.line:
			return a.line < b.line
		}
		return depKindRank(a.kind) < depKindRank(b.kind)
	})
	aggs := map[string]*edgeAgg{}
	nonTest := map[string]bool{}
	var order []string
	for _, r := range all {
		if r.from == r.to {
			g.selfOnly++
			continue
		}
		k := r.from + "\x00" + r.to
		a := aggs[k]
		if a == nil {
			a = &edgeAgg{gEdge: gEdge{From: r.from, To: r.to}}
			aggs[k] = a
			order = append(order, k)
			g.counts[k] = map[string]int{}
		}
		g.counts[k][r.kind]++
		if !isTestPath(r.path) {
			nonTest[k] = true
		}
		a.add(r.path, r.line, r.conf, r.prov)
	}
	g.testOnly = map[string]bool{}
	for _, k := range order {
		g.testOnly[k] = !nonTest[k]
	}
	g.edges = len(order)
	for _, k := range order {
		e := aggs[k].gEdge
		for _, kind := range depKindOrder {
			if g.counts[k][kind] > 0 {
				e.Kinds = append(e.Kinds, kind)
			}
		}
		g.out[e.From] = append(g.out[e.From], gNbr{g.node(e.To), e})
		g.in[e.To] = append(g.in[e.To], gNbr{g.node(e.From), e})
	}
	return g, nil
}

func containsKind(kinds []string, k string) bool {
	for _, x := range kinds {
		if x == k {
			return true
		}
	}
	return false
}

// isExternalImport says an imports row points outside the workspace: written by a
// provider (source tool) with reason external.
func isExternalImport(source, reason string) bool { return source == "tool" && reason == "external" }

// kindCounts is "imports x1, calls x7" for the pair from -> to.
func (g *depGraph) kindCounts(from, to string) string {
	c := g.counts[from+"\x00"+to]
	var parts []string
	for _, k := range depKindOrder {
		if c[k] > 0 {
			parts = append(parts, k+" x"+strconv.Itoa(c[k]))
		}
	}
	return strings.Join(parts, ", ")
}

// externals lists the external modules a unit imports, most used first.
func (g *depGraph) externals(unit string) []*extUse {
	var out []*extUse
	for _, u := range g.ext[unit] {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ---- cycles --------------------------------------------------------------------

// depCycle is a strongly connected group of units, with one shortest cycle through its
// first member.
type depCycle struct {
	Members      []string
	Path         []string // the units of a cycle, the first repeated at the end
	ThroughTests bool     // the group exists only with the dependencies that test files make
}

// cycles finds the groups of units that depend on each other, within scope (a unit is in
// scope when scope accepts it). With withTests false the dependencies that only test files make are left out. Self dependencies are never edges.
func (g *depGraph) cycles(scope func(string) bool, withTests bool) (found []depCycle, nodes int) {
	idx := map[string]int{}
	var units []string
	add := func(u string) {
		if _, ok := idx[u]; !ok {
			idx[u] = len(units)
			units = append(units, u)
		}
	}
	adj := map[string][]string{}
	for from, nbrs := range g.out {
		if !scope(from) {
			continue
		}
		for _, n := range nbrs {
			if !withTests && g.testOnly[from+"\x00"+n.Node.Key] {
				continue
			}
			if scope(n.Node.Key) {
				add(from)
				add(n.Node.Key)
				adj[from] = append(adj[from], n.Node.Key)
			}
		}
	}
	sort.Strings(units)
	for u := range adj {
		sort.Strings(adj[u])
	}
	// Tarjan, in the order of the sorted units
	index, low := map[string]int{}, map[string]int{}
	on := map[string]bool{}
	var stack []string
	next := 0
	var comps [][]string
	var visit func(u string)
	visit = func(u string) {
		index[u], low[u] = next, next
		next++
		stack = append(stack, u)
		on[u] = true
		for _, v := range adj[u] {
			if _, seen := index[v]; !seen {
				visit(v)
				low[u] = min(low[u], low[v])
			} else if on[v] {
				low[u] = min(low[u], index[v])
			}
		}
		if low[u] == index[u] {
			var comp []string
			for {
				v := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				on[v] = false
				comp = append(comp, v)
				if v == u {
					break
				}
			}
			if len(comp) > 1 {
				sort.Strings(comp)
				comps = append(comps, comp)
			}
		}
	}
	for _, u := range units {
		if _, seen := index[u]; !seen {
			visit(u)
		}
	}
	sort.Slice(comps, func(i, j int) bool { return comps[i][0] < comps[j][0] })
	for _, comp := range comps {
		in := map[string]bool{}
		for _, m := range comp {
			in[m] = true
		}
		start := comp[0]
		// shortest way back to start inside the group (breadth first, sorted neighbours)
		prev := map[string]string{}
		queue := []string{start}
		var last string
	bfs:
		for len(queue) > 0 {
			u := queue[0]
			queue = queue[1:]
			for _, v := range adj[u] {
				if !in[v] {
					continue
				}
				if v == start {
					last = u
					break bfs
				}
				if _, seen := prev[v]; !seen && v != start {
					prev[v] = u
					queue = append(queue, v)
				}
			}
		}
		var rev []string
		for u := last; u != ""; u = prev[u] {
			rev = append(rev, u)
			if u == start {
				break
			}
		}
		p := []string{}
		for i := len(rev) - 1; i >= 0; i-- {
			p = append(p, rev[i])
		}
		p = append(p, start)
		found = append(found, depCycle{Members: comp, Path: p})
	}
	return found, len(units)
}
