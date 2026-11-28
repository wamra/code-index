// Package community finds groups of densely connected nodes in an undirected
// weighted graph with the Louvain method (greedy modularity optimisation,
// Blondel et al. 2008). The result is a pure function of the input: nodes are
// visited in index order, neighbours in ascending index order, and every tie is
// broken toward the lowest community number, so the order of the edge list and
// the number of runs do not matter.
package community

import "sort"

// Edge joins nodes A and B (0-based) with weight W. The graph is undirected:
// A-B and B-A are the same edge, repeated edges add up, and A == B is a self
// loop. Edges with W <= 0 or an index outside [0, n) are ignored.
type Edge struct {
	A, B int
	W    float64
}

type nbr struct {
	to int
	w  float64
}

// graph is the working graph of one Louvain level. A self loop of weight w adds
// 2w to the node's degree, which keeps the modularity gain formula the same for
// original nodes and for aggregated communities.
type graph struct {
	adj  [][]nbr   // sorted by neighbour, no self entries, one entry per neighbour
	self []float64 // self loop weight per node
	deg  []float64
	m2   float64 // sum of all degrees = 2m
}

func build(n int, edges []Edge) *graph {
	g := &graph{adj: make([][]nbr, n), self: make([]float64, n), deg: make([]float64, n)}
	raw := make([][]nbr, n)
	for _, e := range edges {
		if e.W <= 0 || e.A < 0 || e.B < 0 || e.A >= n || e.B >= n {
			continue
		}
		if e.A == e.B {
			g.self[e.A] += e.W
			continue
		}
		raw[e.A] = append(raw[e.A], nbr{e.B, e.W})
		raw[e.B] = append(raw[e.B], nbr{e.A, e.W})
	}
	for i, r := range raw {
		sort.Slice(r, func(a, b int) bool { return r[a].to < r[b].to })
		for _, x := range r {
			if k := len(g.adj[i]); k > 0 && g.adj[i][k-1].to == x.to {
				g.adj[i][k-1].w += x.w
			} else {
				g.adj[i] = append(g.adj[i], x)
			}
		}
	}
	g.finish()
	return g
}

func (g *graph) finish() {
	g.m2 = 0
	for i := range g.adj {
		d := 2 * g.self[i]
		for _, x := range g.adj[i] {
			d += x.w
		}
		g.deg[i] = d
		g.m2 += d
	}
}

const eps = 1e-12

// moveNodes is the local-moving phase: every node in index order goes to the
// neighbouring community with the best modularity gain (staying put wins ties
// against nothing, and between equal moves the lower community number wins),
// until a whole pass moves no node. It returns the community of each node and
// whether any node moved.
func (g *graph) moveNodes(gamma float64) ([]int, bool) {
	n := len(g.adj)
	comm := make([]int, n)
	tot := make([]float64, n)
	for i := range comm {
		comm[i] = i
		tot[i] = g.deg[i]
	}
	links := make([]float64, n) // weight from the current node to each community
	var touched []int
	any := false
	for pass := 0; pass < 1000; pass++ {
		moved := false
		for i := 0; i < n; i++ {
			old := comm[i]
			touched = touched[:0]
			for _, x := range g.adj[i] {
				c := comm[x.to]
				if links[c] == 0 {
					touched = append(touched, c)
				}
				links[c] += x.w
			}
			tot[old] -= g.deg[i]
			gain := func(c int) float64 { return links[c] - gamma*tot[c]*g.deg[i]/g.m2 }
			best, bestGain := old, gain(old)
			for _, c := range touched {
				gc := gain(c)
				if gc > bestGain+eps || (gc > bestGain-eps && c < best) {
					best, bestGain = c, gc
				}
			}
			tot[best] += g.deg[i]
			for _, c := range touched {
				links[c] = 0
			}
			if best != old {
				comm[i] = best
				moved, any = true, true
			}
		}
		if !moved {
			break
		}
	}
	return comm, any
}

// aggregate collapses each community into one node. comm must be numbered
// 0..k-1; it returns the graph of k nodes.
func (g *graph) aggregate(comm []int, k int) *graph {
	ng := &graph{adj: make([][]nbr, k), self: make([]float64, k), deg: make([]float64, k)}
	acc := make([]map[int]float64, k)
	for i := range g.adj {
		ci := comm[i]
		ng.self[ci] += g.self[i]
		for _, x := range g.adj[i] {
			cj := comm[x.to]
			if ci == cj {
				if i < x.to {
					ng.self[ci] += x.w
				}
				continue
			}
			if acc[ci] == nil {
				acc[ci] = map[int]float64{}
			}
			acc[ci][cj] += x.w
		}
	}
	for c, m := range acc {
		for to, w := range m {
			ng.adj[c] = append(ng.adj[c], nbr{to, w})
		}
		sort.Slice(ng.adj[c], func(a, b int) bool { return ng.adj[c][a].to < ng.adj[c][b].to })
	}
	ng.finish()
	return ng
}

// renumber maps community labels to 0..k-1 in order of first appearance and
// returns k.
func renumber(comm []int) int {
	next := map[int]int{}
	for i, c := range comm {
		id, ok := next[c]
		if !ok {
			id = len(next)
			next[c] = id
		}
		comm[i] = id
	}
	return len(next)
}

// Detect partitions the n nodes into communities and returns the community
// number of each node, 0..k-1, numbered by the lowest node index each contains.
// resolution is the modularity resolution gamma (1 is standard; larger gives
// more and smaller communities, smaller gives fewer and larger ones); a value
// <= 0 is read as 1. A node without edges is alone in its community.
func Detect(n int, edges []Edge, resolution float64) []int {
	if n <= 0 {
		return []int{}
	}
	if resolution <= 0 {
		resolution = 1
	}
	assign := make([]int, n)
	for i := range assign {
		assign[i] = i
	}
	g := build(n, edges)
	if g.m2 == 0 {
		return assign
	}
	for level := 0; level < 100; level++ {
		comm, moved := g.moveNodes(resolution)
		if !moved {
			break
		}
		k := renumber(comm)
		for i, c := range assign {
			assign[i] = comm[c]
		}
		if k == len(g.adj) {
			break
		}
		g = g.aggregate(comm, k)
	}
	renumber(assign)
	return assign
}

// Modularity is the generalised modularity of a partition: the sum over
// communities of (internal weight / total weight) - resolution * (community
// degree / 2m)^2. It is 0 for a graph without edges.
func Modularity(n int, edges []Edge, assign []int, resolution float64) float64 {
	if resolution <= 0 {
		resolution = 1
	}
	g := build(n, edges)
	if g.m2 == 0 {
		return 0
	}
	in := map[int]float64{}
	tot := map[int]float64{}
	for i := range g.adj {
		c := assign[i]
		tot[c] += g.deg[i]
		in[c] += 2 * g.self[i]
		for _, x := range g.adj[i] {
			if assign[x.to] == c {
				in[c] += x.w // each internal edge is seen from both ends: 2w in total
			}
		}
	}
	q := 0.0
	for c, t := range tot {
		q += in[c]/g.m2 - resolution*(t/g.m2)*(t/g.m2)
	}
	return q
}
