package main

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/wamra/code-index/internal/community"
)

// mapSym is a symbol that takes part in the subsystem map.
type mapSym struct {
	ID        int64
	Qualified string
	Kind      string
	Path      string
	Line      int // 1-based
}

// mapEdge is one caller -> callee pair (one per pair, however many call sites).
type mapEdge struct{ Src, Dst int64 }

type mapSymbolOut struct {
	Qualified string `json:"qualified_name"`
	Kind      string `json:"kind"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	In        int    `json:"in"`  // distinct callers
	Out       int    `json:"out"` // distinct callees
	Community string `json:"community,omitempty"`
}

type mapFileOut struct {
	Path    string `json:"path"`
	Symbols int    `json:"symbols"`
}

type mapLinkOut struct {
	To       string `json:"to"` // community id
	Label    string `json:"label"`
	Calls    int    `json:"calls"`     // caller -> callee pairs from this community into that one
	CalledBy int    `json:"called_by"` // pairs from that community into this one
	rank     int
}

type mapCommunity struct {
	ID        string         `json:"id"`   // C1... for call-graph clusters, D1... for directory groups
	Kind      string         `json:"kind"` // cluster, or directory (symbols with no call edge)
	Label     string         `json:"label"`
	Size      int            `json:"size"`
	Directory string         `json:"directory"`
	Central   string         `json:"central,omitempty"`
	Top       []mapSymbolOut `json:"top_symbols"`
	Files     []mapFileOut   `json:"files"`
	FileCount int            `json:"file_count"`
	Links     []mapLinkOut   `json:"links"`

	members []int
}

type mapReport struct {
	Symbols         int            `json:"symbols"`
	LinkedSymbols   int            `json:"linked_symbols"`
	Edges           int            `json:"edges"`
	ExactOnly       bool           `json:"exact_only,omitempty"`
	Resolution      float64        `json:"resolution"`
	Modularity      float64        `json:"modularity"`
	ClusterTotal    int            `json:"communities_total"`
	DirectoryTotal  int            `json:"directory_groups_total"`
	Communities     []mapCommunity `json:"communities"`
	DirectoryGroups []mapCommunity `json:"directory_groups"`
	Hubs            []mapSymbolOut `json:"hubs"`
}

const (
	mapTopSymbols = 5
	mapTopFiles   = 5
	mapTopLinks   = 3
)

// dirOf is the directory of an index path; "." for a file at the root.
func dirOf(p string) string { return path.Dir(p) }

func dirLabel(d string) string {
	if d == "." || d == "" {
		return "(root)"
	}
	return d
}

// buildMap clusters the call graph of syms and edges and describes the result.
// limit caps the communities, directory groups and hubs listed (0 = all); the
// totals still count everything. The result depends only on the input.
func buildMap(syms []mapSym, edges []mapEdge, resolution float64, limit int) mapReport {
	// A stable order: node numbers follow (path, line, name, id).
	sorted := append([]mapSym(nil), syms...)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Qualified != b.Qualified {
			return a.Qualified < b.Qualified
		}
		return a.ID < b.ID
	})
	idx := make(map[int64]int, len(sorted))
	for i, s := range sorted {
		idx[s.ID] = i
	}
	type pair struct{ a, b int }
	seen := map[pair]bool{}
	var directed []pair
	for _, e := range edges {
		a, ok1 := idx[e.Src]
		b, ok2 := idx[e.Dst]
		if !ok1 || !ok2 || a == b || seen[pair{a, b}] {
			continue
		}
		seen[pair{a, b}] = true
		directed = append(directed, pair{a, b})
	}
	sort.Slice(directed, func(i, j int) bool {
		if directed[i].a != directed[j].a {
			return directed[i].a < directed[j].a
		}
		return directed[i].b < directed[j].b
	})
	n := len(sorted)
	in := make([]int, n)
	out := make([]int, n)
	for _, p := range directed {
		out[p.a]++
		in[p.b]++
	}

	// Linked symbols are the nodes of the graph; the rest are grouped by directory.
	node := make([]int, n) // symbol index -> node number, -1 when unlinked
	var linked []int
	for i := range sorted {
		node[i] = -1
		if in[i]+out[i] > 0 {
			node[i] = len(linked)
			linked = append(linked, i)
		}
	}
	und := map[pair]float64{}
	for _, p := range directed {
		a, b := node[p.a], node[p.b]
		if a > b {
			a, b = b, a
		}
		und[pair{a, b}]++
	}
	cedges := make([]community.Edge, 0, len(und))
	for p, w := range und {
		cedges = append(cedges, community.Edge{A: p.a, B: p.b, W: w})
	}
	assign := community.Detect(len(linked), cedges, resolution)
	rep := mapReport{Symbols: n, LinkedSymbols: len(linked), Edges: len(directed), Resolution: resolution,
		Modularity:  community.Modularity(len(linked), cedges, assign, resolution),
		Communities: []mapCommunity{}, DirectoryGroups: []mapCommunity{}, Hubs: []mapSymbolOut{}}
	if resolution <= 0 {
		rep.Resolution = 1
	}

	commOf := make([]int, n) // symbol index -> cluster number, -1 when unlinked
	var clusters []*mapCommunity
	for i := range commOf {
		commOf[i] = -1
	}
	for ni, si := range linked {
		c := assign[ni]
		for len(clusters) <= c {
			clusters = append(clusters, &mapCommunity{Kind: "cluster"})
		}
		clusters[c].members = append(clusters[c].members, si)
		commOf[si] = c
	}
	sort.SliceStable(clusters, func(i, j int) bool { return len(clusters[i].members) > len(clusters[j].members) })
	// after sorting, find each cluster's new position for the link tables
	pos := map[int]int{}
	for i, c := range clusters {
		pos[commOf[c.members[0]]] = i
	}
	for si, c := range commOf {
		if c >= 0 {
			commOf[si] = pos[c]
		}
	}
	for i, c := range clusters {
		c.ID = fmt.Sprintf("C%d", i+1)
	}

	symOut := func(si int) mapSymbolOut {
		s := sorted[si]
		o := mapSymbolOut{Qualified: s.Qualified, Kind: s.Kind, Path: s.Path, Line: s.Line, In: in[si], Out: out[si]}
		if commOf[si] >= 0 {
			o.Community = clusters[commOf[si]].ID
		}
		return o
	}
	// internal degree: pairs with both ends in the member's own cluster
	internal := make([]int, n)
	linkCalls := map[pair]int{} // (from cluster, to cluster) -> pairs
	for _, p := range directed {
		ca, cb := commOf[p.a], commOf[p.b]
		if ca == cb {
			internal[p.a]++
			internal[p.b]++
		} else {
			linkCalls[pair{ca, cb}]++
		}
	}
	for _, c := range clusters {
		describe(c, sorted, in, out, internal)
	}
	linksOf := make([]map[int]bool, len(clusters))
	for p := range linkCalls {
		for _, ends := range [][2]int{{p.a, p.b}, {p.b, p.a}} {
			if linksOf[ends[0]] == nil {
				linksOf[ends[0]] = map[int]bool{}
			}
			linksOf[ends[0]][ends[1]] = true
		}
	}
	for ci, c := range clusters {
		var links []mapLinkOut
		for other := range linksOf[ci] {
			links = append(links, mapLinkOut{To: clusters[other].ID, Label: clusters[other].Label,
				Calls: linkCalls[pair{ci, other}], CalledBy: linkCalls[pair{other, ci}], rank: other})
		}
		sort.Slice(links, func(a, b int) bool {
			wa, wb := links[a].Calls+links[a].CalledBy, links[b].Calls+links[b].CalledBy
			if wa != wb {
				return wa > wb
			}
			return links[a].rank < links[b].rank
		})
		if len(links) > mapTopLinks {
			links = links[:mapTopLinks]
		}
		c.Links = links
	}

	// Symbols without any call edge: one group per directory.
	byDir := map[string][]int{}
	var dirs []string
	for si := range sorted {
		if node[si] >= 0 || !callableKinds[sorted[si].Kind] {
			continue
		}
		d := dirOf(sorted[si].Path)
		if _, ok := byDir[d]; !ok {
			dirs = append(dirs, d)
		}
		byDir[d] = append(byDir[d], si)
	}
	var dgroups []*mapCommunity
	for _, d := range dirs {
		dgroups = append(dgroups, &mapCommunity{Kind: "directory", members: byDir[d], Directory: d, Label: dirLabel(d)})
	}
	sort.SliceStable(dgroups, func(i, j int) bool {
		if len(dgroups[i].members) != len(dgroups[j].members) {
			return len(dgroups[i].members) > len(dgroups[j].members)
		}
		return dgroups[i].Directory < dgroups[j].Directory
	})
	for i, g := range dgroups {
		g.ID = fmt.Sprintf("D%d", i+1)
		describe(g, sorted, in, out, internal)
		g.Links = []mapLinkOut{}
	}

	rep.ClusterTotal, rep.DirectoryTotal = len(clusters), len(dgroups)
	for i, c := range clusters {
		if limit == 0 || i < limit {
			rep.Communities = append(rep.Communities, *c)
		}
	}
	for i, g := range dgroups {
		if limit == 0 || i < limit {
			rep.DirectoryGroups = append(rep.DirectoryGroups, *g)
		}
	}

	hubs := append([]int(nil), linked...)
	sort.SliceStable(hubs, func(a, b int) bool {
		x, y := hubs[a], hubs[b]
		if in[x]+out[x] != in[y]+out[y] {
			return in[x]+out[x] > in[y]+out[y]
		}
		if in[x] != in[y] {
			return in[x] > in[y]
		}
		return x < y // path, line, name order
	})
	for i, si := range hubs {
		if limit != 0 && i >= limit {
			break
		}
		rep.Hubs = append(rep.Hubs, symOut(si))
	}
	return rep
}

// callableKinds are the symbol kinds that count as code (the kinds the
// summarizer calls functions); a symbol of another kind (a property, a
// variable) only joins the map when something calls it.
var callableKinds = map[string]bool{
	"function": true, "method": true, "constructor": true, "operator": true, "class": true, "interface": true,
	"struct": true, "enum": true, "module": true, "namespace": true, "package": true,
}

// describe fills the size, directory, central symbol, label, top symbols and
// files of c from its members.
func describe(c *mapCommunity, syms []mapSym, in, out, internal []int) {
	c.Size = len(c.members)
	dirCount := map[string]int{}
	fileCount := map[string]int{}
	for _, si := range c.members {
		dirCount[dirOf(syms[si].Path)]++
		fileCount[syms[si].Path]++
	}
	if c.Kind == "cluster" {
		best, bestN := "", -1
		for d, n := range dirCount {
			if n > bestN || (n == bestN && d < best) {
				best, bestN = d, n
			}
		}
		c.Directory = best
	}
	// central: the member most connected inside the community, then overall, then source order
	order := append([]int(nil), c.members...)
	sort.SliceStable(order, func(a, b int) bool {
		x, y := order[a], order[b]
		if c.Kind == "cluster" {
			if internal[x] != internal[y] {
				return internal[x] > internal[y]
			}
			if in[x]+out[x] != in[y]+out[y] {
				return in[x]+out[x] > in[y]+out[y]
			}
		}
		return x < y
	})
	if c.Kind == "cluster" {
		c.Central = syms[order[0]].Qualified
		c.Label = dirLabel(c.Directory) + " (" + c.Central + ")"
	}
	// top symbols by total degree
	byDeg := append([]int(nil), c.members...)
	sort.SliceStable(byDeg, func(a, b int) bool {
		x, y := byDeg[a], byDeg[b]
		if in[x]+out[x] != in[y]+out[y] {
			return in[x]+out[x] > in[y]+out[y]
		}
		return x < y
	})
	c.Top = []mapSymbolOut{}
	for i, si := range byDeg {
		if i >= mapTopSymbols {
			break
		}
		s := syms[si]
		c.Top = append(c.Top, mapSymbolOut{Qualified: s.Qualified, Kind: s.Kind, Path: s.Path, Line: s.Line, In: in[si], Out: out[si]})
	}
	var files []mapFileOut
	for p, n := range fileCount {
		files = append(files, mapFileOut{p, n})
	}
	sort.Slice(files, func(a, b int) bool {
		if files[a].Symbols != files[b].Symbols {
			return files[a].Symbols > files[b].Symbols
		}
		return files[a].Path < files[b].Path
	})
	c.FileCount = len(files)
	if len(files) > mapTopFiles {
		files = files[:mapTopFiles]
	}
	c.Files = files
	c.Links = []mapLinkOut{}
}

func (c mapCommunity) filesLine() string {
	var parts []string
	for _, f := range c.Files {
		parts = append(parts, fmt.Sprintf("%s (%d)", f.Path, f.Symbols))
	}
	s := strings.Join(parts, ", ")
	if c.FileCount > len(c.Files) {
		s += fmt.Sprintf(", +%d more", c.FileCount-len(c.Files))
	}
	return s
}

func (s mapSymbolOut) degreeText() string { return fmt.Sprintf("in %d, out %d", s.In, s.Out) }

func (l mapLinkOut) text() string {
	return fmt.Sprintf("%s %s (%d out, %d in)", l.To, l.Label, l.Calls, l.CalledBy)
}
