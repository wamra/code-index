package main

import (
	"context"
	"database/sql"
	"path"
	"sort"
	"strings"
)

// impact follows call edges by default. --kinds adds the type relations (a change to an
// interface method reaches its implementations) and the imports (a change to a file or
// package reaches the files that import it, and theirs in turn).

var impactKindOrder = []string{"calls", "implements", "extends", "imports"}

// parseImpactKinds reads a --kinds value; the empty string is calls only, exactly as impact
// always answered.
func parseImpactKinds(s string) ([]string, bool) {
	if strings.TrimSpace(s) == "" {
		return []string{"calls"}, true
	}
	seen := map[string]bool{}
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		known := false
		for _, k := range impactKindOrder {
			known = known || k == p
		}
		if !known || seen[p] {
			return nil, false
		}
		seen[p] = true
	}
	var out []string
	for _, k := range impactKindOrder {
		if seen[k] {
			out = append(out, k)
		}
	}
	return out, true
}

// callsOnly says kinds is the default: nothing is added to the answer of callerEdges.
func callsOnly(kinds []string) bool { return len(kinds) == 1 && kinds[0] == "calls" }

// jsonKinds is what the JSON answer says about --kinds: nothing for the default.
func jsonKinds(kinds []string) []string {
	if callsOnly(kinds) {
		return nil
	}
	return kinds
}

// callerEdgesKinds is callerEdges over more kinds. symPath is the file of the symbol, where
// the imports are followed from. With the default kinds it is callerEdges.
func callerEdgesKinds(ctx context.Context, db *sql.DB, id int64, symPath string, depth int, exact bool, kinds []string) ([]edgeOut, error) {
	if callsOnly(kinds) {
		return callerEdges(ctx, db, id, depth, exact)
	}
	var symKinds []string
	for _, k := range kinds {
		if k != "imports" {
			symKinds = append(symKinds, k)
		}
	}
	var edges []edgeOut
	if len(symKinds) > 0 {
		visited := map[int64]bool{id: true}
		frontier := []int64{id}
		for level := 1; level <= depth && len(frontier) > 0; level++ {
			var next []int64
			for _, id := range frontier {
				es, err := queryEdges(ctx, db, `WHERE e.kind IN (`+kindList(symKinds)+`) AND e.dst_symbol_id=?`+exactOnly(exact), id)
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
	}
	if containsKind(kinds, "imports") {
		imp, err := importerEdges(ctx, db, symPath, depth, exact)
		if err != nil {
			return nil, err
		}
		edges = append(edges, imp...)
	}
	sort.SliceStable(edges, func(i, j int) bool { return edges[i].Depth < edges[j].Depth })
	return edges, nil
}

// importerEdges are the imports of the file at p and of its directory (a Go package is imported
// as a directory), then of each importing file and its directory, up to depth levels. A file
// is expanded once, so cycles end. Imports of modules outside the workspace are not followed.
func importerEdges(ctx context.Context, db *sql.DB, p string, depth int, exact bool) ([]edgeOut, error) {
	if p == "" {
		return nil, nil
	}
	files := map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT path FROM files`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f string
		if rows.Scan(&f) == nil {
			files[f] = true
		}
	}
	rows.Close()
	seenUnit := map[string]bool{}
	units := func(file string) []string {
		var out []string
		for _, u := range []string{file, path.Dir(file)} {
			if !seenUnit[u] {
				seenUnit[u] = true
				out = append(out, u)
			}
		}
		return out
	}
	visited := map[string]bool{p: true}
	frontier := units(p)
	var edges []edgeOut
	for level := 1; level <= depth && len(frontier) > 0; level++ {
		var nextFiles []string
		for _, u := range frontier {
			rows, err := db.QueryContext(ctx, `SELECT f.path, e.line+1, e.col+1, e.source, e.confidence, COALESCE(e.reason,''), e.provenance
				FROM edges e JOIN files f ON f.id = e.file_id
				WHERE e.kind='imports' AND e.dst_name=? AND NOT (e.source='tool' AND COALESCE(e.reason,'')='external')`+exactOnly(exact)+`
				ORDER BY f.path, e.line, e.col, e.id`, u)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				e := edgeOut{Kind: "imports", From: "", FromKind: "importer", To: u, ToKind: "package", Depth: level}
				if files[u] {
					e.ToKind = "file"
				}
				if err := rows.Scan(&e.Path, &e.Line, &e.Col, &e.Source, &e.Confidence, &e.Reason, &e.Provenance); err != nil {
					rows.Close()
					return nil, err
				}
				e.From = e.Path
				edges = append(edges, e)
				if !visited[e.Path] {
					visited[e.Path] = true
					nextFiles = append(nextFiles, e.Path)
				}
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return nil, err
			}
		}
		frontier = nil
		for _, f := range nextFiles {
			frontier = append(frontier, units(f)...)
		}
	}
	return edges, nil
}
