package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
)

// Scoped search and the call-graph fan-in leg.
//
// Opts.Scope is a set of symbol ids (the call-graph neighbourhood of one
// symbol, worked out by the caller). Every leg keeps only what belongs to a
// scope symbol: names and chunks whose target is one, body windows that overlap
// the lines of one, and vectors of its chunks (the exact scan compares only
// those rows, so a small scope loses no recall). A file-level chunk belongs to
// no symbol and is left out.

// scopeState is what Run works out once from Opts.Scope.
type scopeState struct {
	json string
	set  map[int64]bool
	// chunkIDs and summaryIDs are the vector rows of the scope, read on first use.
	chunkIDs, summaryIDs map[int64]struct{}
}

func newScope(ids []int64) *scopeState {
	s := &scopeState{set: make(map[int64]bool, len(ids))}
	for _, id := range ids {
		s.set[id] = true
	}
	b, _ := json.Marshal(ids)
	s.json = string(b)
	return s
}

// scopeAnd renders the scope condition on the symbol id expression symExpr and
// adds its argument; "" without a scope.
func (o Opts) scopeAnd(symExpr string, args *[]any) string {
	if o.scope == nil {
		return ""
	}
	*args = append(*args, o.scope.json)
	return ` AND ` + symExpr + ` IN (SELECT value FROM json_each(?))`
}

// chunkSym is the symbol id a chunk row c stands for (NULL for a file chunk).
const chunkSym = `(CASE WHEN c.target_kind = 'symbol' THEN c.target_id END)`

// scopeBody renders the scope condition of a body window b: it overlaps the lines
// of a scope symbol of its file (symbol lines are 0-based, windows 1-based).
func (o Opts) scopeBody(args *[]any) string {
	if o.scope == nil {
		return ""
	}
	*args = append(*args, o.scope.json)
	return ` AND EXISTS (SELECT 1 FROM symbols ss WHERE ss.file_id = b.file_id AND ss.id IN (SELECT value FROM json_each(?)) AND ss.start_line + 1 <= b.end_line AND ss.end_line + 1 >= b.start_line)`
}

func idSet(ctx context.Context, db *sql.DB, query, scopeJSON string) (map[int64]struct{}, error) {
	rows, err := db.QueryContext(ctx, query, scopeJSON)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]struct{}{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = struct{}{}
	}
	return out, rows.Err()
}

// scopeChunks are the ids of the chunks of the scope symbols.
func (o Opts) scopeChunks(ctx context.Context, db *sql.DB) (map[int64]struct{}, error) {
	if o.scope.chunkIDs == nil {
		ids, err := idSet(ctx, db, `SELECT id FROM chunks WHERE target_kind = 'symbol' AND target_id IN (SELECT value FROM json_each(?))`, o.scope.json)
		if err != nil {
			return nil, err
		}
		o.scope.chunkIDs = ids
	}
	return o.scope.chunkIDs, nil
}

// scopeSummaries are the ids of the summaries that describe a chunk of the scope.
func (o Opts) scopeSummaries(ctx context.Context, db *sql.DB) (map[int64]struct{}, error) {
	if o.scope.summaryIDs == nil {
		ids, err := idSet(ctx, db, `SELECT DISTINCT m.id FROM summaries m JOIN chunks c ON c.summary_key = m.content_key
WHERE c.target_kind = 'symbol' AND c.target_id IN (SELECT value FROM json_each(?))`, o.scope.json)
		if err != nil {
			return nil, err
		}
		o.scope.summaryIDs = ids
	}
	return o.scope.summaryIDs, nil
}

// inScope reports whether a ranked candidate may be listed under the scope.
func (o Opts) inScope(c cand) bool {
	if o.scope == nil {
		return true
	}
	switch c.kind {
	case "symbol":
		return o.scope.set[c.id]
	case "text":
		return true // the body leg already kept the windows of the scope
	}
	return false
}

// RankCentrality is what the call-graph fan-in leg is named in routes and in
// the explain object.
const legCentralityID = "centrality"

// centralityCap is how many ranked symbols the fan-in leg looks at.
const centralityCap = 500

// withCentrality fuses ranked with a leg that orders its symbols by fan-in: the
// callers that call the symbol, each counted once, an exact edge as 1 and any
// other as 0.5 (calls edges only). A symbol nobody calls is not in the leg. The
// leg is returned too (nil when there was nothing to add).
func withCentrality(ctx context.Context, db *sql.DB, ranked []cand, o Opts) ([]cand, []cand, error) {
	var ids []int64
	for _, c := range ranked {
		if c.kind == "symbol" {
			ids = append(ids, c.id)
			if len(ids) == centralityCap {
				break
			}
		}
	}
	if len(ids) == 0 {
		return ranked, nil, nil
	}
	js, _ := json.Marshal(ids)
	rows, err := db.QueryContext(ctx, `SELECT dst, SUM(w) FROM (
SELECT e.dst_symbol_id AS dst, COALESCE(e.src_symbol_id, -e.file_id) AS caller,
       MAX(CASE e.provenance WHEN 'exact' THEN 1.0 ELSE 0.5 END) AS w
FROM edges e WHERE e.kind = 'calls' AND e.dst_symbol_id IN (SELECT value FROM json_each(?))
GROUP BY e.dst_symbol_id, caller) GROUP BY dst`, string(js))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	w := map[int64]float64{}
	for rows.Next() {
		var id int64
		var s float64
		if err := rows.Scan(&id, &s); err != nil {
			return nil, nil, err
		}
		w[id] = s
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var leg []cand
	for _, c := range ranked {
		if c.kind == "symbol" && w[c.id] > 0 {
			leg = append(leg, cand{kind: "symbol", id: c.id, score: w[c.id], legs: legCentrality})
		}
	}
	if len(leg) == 0 {
		return ranked, nil, nil
	}
	sort.SliceStable(leg, func(i, j int) bool { return leg[i].score > leg[j].score })
	return rrf(o.Tuning.RRFK, ranked, leg), leg, nil
}

// matchInScope reports whether line (1-based) of file lies inside a scope symbol.
func (o Opts) matchInScope(ctx context.Context, db *sql.DB, fileID int64, line int) bool {
	var one int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM symbols ss WHERE ss.file_id = ? AND ss.id IN (SELECT value FROM json_each(?))
AND ss.start_line + 1 <= ? AND ss.end_line + 1 >= ? LIMIT 1`, fileID, o.scope.json, line, line).Scan(&one)
	return err == nil
}
