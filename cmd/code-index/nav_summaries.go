package main

import (
	"context"
	"database/sql"
	"strconv"
	"strings"

	"github.com/wamra/code-index/internal/store"
)

// summaryWidth is how many characters of a summary the text answers show.
const summaryWidth = 120

// summaryLine is the indented line a text answer shows under a symbol.
func summaryLine(s string) string { return "  " + oneLine(s, summaryWidth) }

// symbolSummaries maps the id of each given symbol to its stored summary;
// symbols without one are left out.
func symbolSummaries(ctx context.Context, db *sql.DB, ids []int64) map[int64]string {
	got := map[int64]string{}
	for _, id := range ids {
		if _, seen := got[id]; seen || id == 0 {
			continue
		}
		got[id] = strings.Join(strings.Fields(store.SymbolSummary(ctx, db, id)), " ")
		if got[id] == "" {
			delete(got, id)
		}
	}
	return got
}

// addEdgeSummaries sets Summary on each edge to the summary of the symbol its
// text line names: the source (the calling side) when src is set, else the
// destination.
func addEdgeSummaries(ctx context.Context, db *sql.DB, edges []edgeOut, src bool) {
	id := func(e edgeOut) int64 {
		if src {
			return e.srcID
		}
		return e.dstID
	}
	ids := make([]int64, 0, len(edges))
	for _, e := range edges {
		ids = append(ids, id(e))
	}
	sum := symbolSummaries(ctx, db, ids)
	for i := range edges {
		edges[i].Summary = sum[id(edges[i])]
	}
}

// symbolKeyID is the symbol id behind a graph node key ("s12"), or 0.
func symbolKeyID(key string) int64 {
	if !strings.HasPrefix(key, "s") {
		return 0
	}
	id, err := strconv.ParseInt(key[1:], 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// nodeSummaries maps node key to summary for the symbol nodes of a walk.
func nodeSummaries(ctx context.Context, db *sql.DB, nodes []*walkNode) map[string]string {
	ids := make([]int64, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, symbolKeyID(n.Key))
	}
	byID := symbolSummaries(ctx, db, ids)
	got := map[string]string{}
	for _, n := range nodes {
		if s, ok := byID[symbolKeyID(n.Key)]; ok {
			got[n.Key] = s
		}
	}
	return got
}

// jsonNode is the JSON form of a walked node, without a summary.
func jsonNode(n *walkNode) graphJSONNode {
	return graphJSONNode{ID: n.ID, Kind: n.Kind, Name: n.Name, Path: n.Path, Line: n.Line, Depth: n.Depth, MoreIn: n.MoreIn, MoreOut: n.MoreOut,
		MoreInTests: n.MoreInTests, MoreOutTests: n.MoreOutTests, Unresolved: n.Unresolved}
}
