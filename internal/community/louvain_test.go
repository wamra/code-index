package community

import (
	"math/rand"
	"reflect"
	"testing"
	"time"
)

// clique adds a complete graph over the nodes lo..hi-1.
func clique(es []Edge, lo, hi int) []Edge {
	for a := lo; a < hi; a++ {
		for b := a + 1; b < hi; b++ {
			es = append(es, Edge{a, b, 1})
		}
	}
	return es
}

func groups(assign []int) map[int][]int {
	g := map[int][]int{}
	for i, c := range assign {
		g[c] = append(g[c], i)
	}
	return g
}

func TestEmptyAndSingle(t *testing.T) {
	if got := Detect(0, nil, 1); len(got) != 0 {
		t.Errorf("empty graph: %v", got)
	}
	if got := Detect(1, nil, 1); !reflect.DeepEqual(got, []int{0}) {
		t.Errorf("single node: %v", got)
	}
	if got := Detect(1, []Edge{{0, 0, 3}}, 1); !reflect.DeepEqual(got, []int{0}) {
		t.Errorf("single node with a self loop: %v", got)
	}
	if got := Detect(4, nil, 1); !reflect.DeepEqual(got, []int{0, 1, 2, 3}) {
		t.Errorf("nodes without edges stay alone: %v", got)
	}
	// ignored edges
	if got := Detect(2, []Edge{{0, 5, 1}, {-1, 1, 1}, {0, 1, 0}, {0, 1, -2}}, 1); !reflect.DeepEqual(got, []int{0, 1}) {
		t.Errorf("invalid edges must be ignored: %v", got)
	}
}

func TestTwoCliquesAndABridge(t *testing.T) {
	es := clique(nil, 0, 5)
	es = clique(es, 5, 10)
	es = append(es, Edge{4, 5, 1})
	got := Detect(10, es, 1)
	want := []int{0, 0, 0, 0, 0, 1, 1, 1, 1, 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if q := Modularity(10, es, got, 1); q < 0.4 {
		t.Errorf("modularity %.3f of the known split is too low", q)
	}
	one := make([]int, 10)
	if Modularity(10, es, one, 1) >= Modularity(10, es, got, 1) {
		t.Error("the split must beat one big community")
	}
}

func TestDisconnectedParts(t *testing.T) {
	// a triangle, a path of two, a lone node, and a clique of four
	es := []Edge{{0, 1, 1}, {1, 2, 1}, {0, 2, 1}, {3, 4, 1}}
	es = clique(es, 6, 10)
	got := Detect(10, es, 1)
	g := groups(got)
	if got[0] != got[1] || got[1] != got[2] || got[3] != got[4] || got[6] != got[9] || got[6] != got[7] || got[6] != got[8] {
		t.Errorf("parts are split: %v", got)
	}
	if got[0] == got[3] || got[0] == got[6] || got[3] == got[6] || got[5] == got[0] || got[5] == got[3] || got[5] == got[6] {
		t.Errorf("disconnected parts share a community: %v", got)
	}
	if len(g) != 4 {
		t.Errorf("want 4 communities, got %d: %v", len(g), got)
	}
	// numbered by the lowest member
	if got[0] != 0 || got[3] != 1 || got[5] != 2 || got[6] != 3 {
		t.Errorf("numbering: %v", got)
	}
}

// ringOfCliques is the classic resolution-limit example: k cliques of size s in a ring.
func ringOfCliques(k, s int) (int, []Edge) {
	var es []Edge
	for c := 0; c < k; c++ {
		es = clique(es, c*s, (c+1)*s)
		es = append(es, Edge{c*s + s - 1, ((c + 1) % k) * s, 1})
	}
	return k * s, es
}

func TestRingOfCliques(t *testing.T) {
	n, es := ringOfCliques(8, 5)
	got := Detect(n, es, 1)
	for c := 0; c < 8; c++ {
		for i := 1; i < 5; i++ {
			if got[c*5+i] != got[c*5] {
				t.Fatalf("clique %d is split: %v", c, got)
			}
		}
	}
}

func TestResolution(t *testing.T) {
	n, es := ringOfCliques(8, 5)
	count := func(a []int) int { return len(groups(a)) }
	low := count(Detect(n, es, 0.05))
	mid := count(Detect(n, es, 1))
	high := count(Detect(n, es, 12))
	if !(low < mid && mid <= high) || high <= mid {
		t.Errorf("communities by resolution: 0.05 -> %d, 1 -> %d, 12 -> %d (want increasing)", low, mid, high)
	}
	if got := count(Detect(n, es, 0)); got != mid {
		t.Errorf("resolution 0 reads as 1: %d vs %d", got, mid)
	}
}

func TestWeightsDecide(t *testing.T) {
	// 0-1 and 2-3 are heavy, 1-2 is light: two pairs
	got := Detect(4, []Edge{{0, 1, 10}, {2, 3, 10}, {1, 2, 1}}, 1)
	if !reflect.DeepEqual(got, []int{0, 0, 1, 1}) {
		t.Errorf("got %v", got)
	}
	// repeated edges add up, in either direction
	got = Detect(4, []Edge{{0, 1, 5}, {1, 0, 5}, {2, 3, 5}, {3, 2, 5}, {1, 2, 1}}, 1)
	if !reflect.DeepEqual(got, []int{0, 0, 1, 1}) {
		t.Errorf("duplicates: %v", got)
	}
}

func randomGraph(seed int64, n, groupsN int, pin, pout float64) []Edge {
	r := rand.New(rand.NewSource(seed))
	var es []Edge
	for a := 0; a < n; a++ {
		for b := a + 1; b < n; b++ {
			p := pout
			if a%groupsN == b%groupsN {
				p = pin
			}
			if r.Float64() < p {
				es = append(es, Edge{a, b, 1})
			}
		}
	}
	return es
}

func TestDeterministic(t *testing.T) {
	es := randomGraph(1, 120, 6, 0.35, 0.02)
	first := Detect(120, es, 1)
	for i := 0; i < 20; i++ {
		if got := Detect(120, es, 1); !reflect.DeepEqual(got, first) {
			t.Fatalf("run %d differs", i)
		}
	}
	// the order of the edge list and the direction of each edge do not matter
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 10; i++ {
		sh := append([]Edge(nil), es...)
		r.Shuffle(len(sh), func(a, b int) { sh[a], sh[b] = sh[b], sh[a] })
		for j := range sh {
			if r.Intn(2) == 0 {
				sh[j].A, sh[j].B = sh[j].B, sh[j].A
			}
		}
		if got := Detect(120, sh, 1); !reflect.DeepEqual(got, first) {
			t.Fatalf("shuffled input %d gives another result", i)
		}
	}
	// it found the planted structure well enough: modularity far above one community
	if q := Modularity(120, es, first, 1); q < 0.3 {
		t.Errorf("modularity %.3f on a planted partition", q)
	}
}

func TestAssignmentIsAPartition(t *testing.T) {
	es := randomGraph(3, 80, 4, 0.4, 0.03)
	got := Detect(80, es, 1)
	if len(got) != 80 {
		t.Fatalf("len %d", len(got))
	}
	seen := map[int]bool{}
	max := -1
	for _, c := range got {
		seen[c] = true
		if c > max {
			max = c
		}
	}
	if max != len(seen)-1 {
		t.Errorf("numbers are not 0..k-1: %v", got)
	}
}

// plantedLarge is a graph of n nodes in blocks of 100 with about 8 neighbours each.
func plantedLarge(n int) []Edge {
	r := rand.New(rand.NewSource(11))
	var es []Edge
	for a := 0; a < n; a++ {
		block := a / 100 * 100
		for j := 0; j < 6; j++ {
			b := block + r.Intn(100)
			if b < n && b != a {
				es = append(es, Edge{a, b, 1})
			}
		}
		for j := 0; j < 2; j++ {
			es = append(es, Edge{a, r.Intn(n), 1})
		}
	}
	return es
}

// TestLargeGraphIsFast guards against a quadratic slip: 30000 nodes and about
// 240000 edges finish in well under the generous limit (a few hundred ms normally).
func TestLargeGraphIsFast(t *testing.T) {
	if testing.Short() {
		t.Skip("timing test")
	}
	const n = 30000
	es := plantedLarge(n)
	start := time.Now()
	got := Detect(n, es, 1)
	d := time.Since(start)
	if d > 30*time.Second {
		t.Errorf("Detect on %d nodes / %d edges took %v", n, len(es), d)
	}
	if k := len(groups(got)); k < 50 || k > n/10 {
		t.Errorf("implausible number of communities: %d", k)
	}
	t.Logf("%d nodes, %d edges: %d communities in %v", n, len(es), len(groups(got)), d)
}

func BenchmarkDetect(b *testing.B) {
	es := plantedLarge(30000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Detect(30000, es, 1)
	}
}
