package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
)

// Risk order of an impact answer. The set of edges is the one callerEdges finds;
// only their order changes, and each edge gets a short risk tag:
//
//  1. edges whose provenance is exact come first (the destination was resolved,
//     not guessed),
//  2. then callers with more callers of their own (fan-in: breaking them breaks
//     more),
//  3. then callers no test reaches (untested before tested),
//  4. then the old order: depth, path, line.
//
// A caller counts as tested when it sits in a test file or when a test symbol
// calls it within testReachDepth hops.

const testReachDepth = 3

// edgeRisk is what the risk tag says about one edge.
type edgeRisk struct {
	Exact bool `json:"exact"`
	// FanIn is how many distinct callers call the edge's caller (calls edges only).
	FanIn  int  `json:"fan_in"`
	Tested bool `json:"tested"`
}

// riskTag is the short tag printed after an impact line.
func (e edgeOut) riskTag() string {
	if e.Risk == nil {
		return ""
	}
	prov, tests := "not exact", "untested"
	if e.Risk.Exact {
		prov = "exact"
	}
	if e.Risk.Tested {
		tests = "tested"
	}
	return fmt.Sprintf("  [risk: %s, fan-in %d, %s]", prov, e.Risk.FanIn, tests)
}

// impactEdges is callerEdges with the risk order and tags applied.
func impactEdges(ctx context.Context, db *sql.DB, id int64, depth int, exact bool) ([]edgeOut, error) {
	edges, err := callerEdges(ctx, db, id, depth, exact)
	if err != nil {
		return nil, err
	}
	return riskOrder(ctx, db, edges)
}

// impactEdgesKinds is callerEdgesKinds with the risk order and tags applied; import edges carry no
// source symbol and keep their place.
func impactEdgesKinds(ctx context.Context, db *sql.DB, id int64, symPath string, depth int, exact bool, kinds []string) ([]edgeOut, error) {
	edges, err := callerEdgesKinds(ctx, db, id, symPath, depth, exact, kinds)
	if err != nil {
		return nil, err
	}
	return riskOrder(ctx, db, edges)
}

func riskOrder(ctx context.Context, db *sql.DB, edges []edgeOut) ([]edgeOut, error) {
	if len(edges) == 0 {
		return edges, nil
	}
	seen := map[int64]bool{}
	var srcs []int64
	for _, e := range edges {
		if e.srcID != 0 && !seen[e.srcID] {
			seen[e.srcID] = true
			srcs = append(srcs, e.srcID)
		}
	}
	fan := map[int64]int{}
	if len(srcs) > 0 {
		js, _ := json.Marshal(srcs)
		rows, err := db.QueryContext(ctx, `SELECT dst_symbol_id, COUNT(DISTINCT COALESCE(src_symbol_id, -file_id)) FROM edges
WHERE kind = 'calls' AND dst_symbol_id IN (SELECT value FROM json_each(?)) GROUP BY dst_symbol_id`, string(js))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var n int
			if rows.Scan(&id, &n) == nil {
				fan[id] = n
			}
		}
		rows.Close()
	}
	tr := &testReach{ctx: ctx, db: db, memo: map[int64][]callerRef{}}
	tested := map[int64]bool{}
	for _, id := range srcs {
		tested[id] = tr.reached(id)
	}
	out := append([]edgeOut(nil), edges...)
	for i := range out {
		e := &out[i]
		r := &edgeRisk{Exact: e.Provenance == "exact"}
		if e.srcID != 0 {
			r.FanIn, r.Tested = fan[e.srcID], tested[e.srcID] || isTestPath(e.Path)
		} else {
			r.Tested = isTestPath(e.Path)
		}
		e.Risk = r
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Risk, out[j].Risk
		switch {
		case a.Exact != b.Exact:
			return a.Exact
		case a.FanIn != b.FanIn:
			return a.FanIn > b.FanIn
		case a.Tested != b.Tested:
			return !a.Tested
		}
		return false // the rest keeps callerEdges' order: depth, path, line
	})
	return out, nil
}

type callerRef struct {
	id   int64 // 0 for top-level code
	path string
}

// testReach answers "does a test call this symbol within testReachDepth hops".
type testReach struct {
	ctx  context.Context
	db   *sql.DB
	memo map[int64][]callerRef
}

func (t *testReach) callers(id int64) []callerRef {
	if c, ok := t.memo[id]; ok {
		return c
	}
	var out []callerRef
	rows, err := t.db.QueryContext(t.ctx, `SELECT DISTINCT COALESCE(e.src_symbol_id, 0), f.path FROM edges e JOIN files f ON f.id = e.file_id
WHERE e.kind = 'calls' AND e.dst_symbol_id = ?`, id)
	if err == nil {
		for rows.Next() {
			var c callerRef
			if rows.Scan(&c.id, &c.path) == nil {
				out = append(out, c)
			}
		}
		rows.Close()
	}
	t.memo[id] = out
	return out
}

func (t *testReach) reached(id int64) bool {
	visited := map[int64]bool{id: true}
	frontier := []int64{id}
	for level := 0; level < testReachDepth && len(frontier) > 0; level++ {
		var next []int64
		for _, n := range frontier {
			for _, c := range t.callers(n) {
				if isTestPath(c.path) {
					return true
				}
				if c.id != 0 && !visited[c.id] {
					visited[c.id] = true
					next = append(next, c.id)
				}
			}
		}
		frontier = next
	}
	return false
}
