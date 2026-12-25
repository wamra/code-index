package search_test

import (
	"context"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/search"
)

func symIDs(t *testing.T, w *workspace, where string, args ...any) []int64 {
	t.Helper()
	rows, err := w.st.DB().Query(`SELECT s.id FROM symbols s JOIN files f ON f.id = s.file_id WHERE `+where+` ORDER BY s.id`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		out = append(out, id)
	}
	if len(out) == 0 {
		t.Fatalf("no symbols where %s", where)
	}
	return out
}

// A hit outside the scope is never returned, in any mode; the same search without
// a scope does return it.
func TestScopeExcludesOutsideHitsInEveryMode(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	w := setup(t)
	e := embedder(t, srv.URL, "fake")
	if n, err := embed.Drain(context.Background(), w.st, e, embed.Opts{}); err != nil || n == 0 {
		t.Fatalf("drain: n=%d err=%v", n, err)
	}
	inside := symIDs(t, w, `f.path = 'deploy.sh'`)
	const q = "returns a widget by name"
	for _, mode := range []string{"auto", "fts", "vector", "hybrid"} {
		free, _ := run(t, w, q, search.Opts{Mode: mode, Embedder: e, K: 50})
		if !strings.Contains(names(free), "Get-Widget") {
			t.Fatalf("%s: unscoped search does not find Get-Widget: %s", mode, names(free))
		}
		hits, _ := run(t, w, q, search.Opts{Mode: mode, Embedder: e, K: 50, Scope: inside})
		for _, h := range hits {
			if h.Path != "deploy.sh" {
				t.Errorf("%s: hit outside the scope: %+v", mode, h)
			}
		}
		if mode == "vector" && len(hits) == 0 {
			t.Errorf("vector: the scope holds symbols with vectors but no hit came back")
		}
	}
	// the other way round: scoped to Get-Widget's file, nothing from deploy.sh
	widgets := symIDs(t, w, `f.path = 'Widgets/Widgets.psm1'`)
	for _, mode := range []string{"auto", "fts", "vector", "hybrid"} {
		hits, _ := run(t, w, q, search.Opts{Mode: mode, Embedder: e, K: 50, Scope: widgets})
		if len(hits) == 0 || !strings.Contains(names(hits), "Get-Widget") {
			t.Errorf("%s: scope of Widgets.psm1 lost Get-Widget: %s", mode, names(hits))
		}
		for _, h := range hits {
			if h.Path != "Widgets/Widgets.psm1" {
				t.Errorf("%s: hit outside the scope: %+v", mode, h)
			}
		}
	}
	// a name query goes through the name leg
	hits, route := run(t, w, "widget", search.Opts{Scope: inside, K: 50})
	if len(hits) != 0 {
		t.Errorf("name leg (%s) leaked: %s", route, names(hits))
	}
}

// Body text windows count only when they overlap a scope symbol.
func TestScopeBodyTextWindows(t *testing.T) {
	w := setup(t)
	const q = "Creates a new widget with the given name and size"
	free, _ := runBody(t, w, q, search.Opts{Kind: "text"})
	if len(free) == 0 || free[0].Path != "Widgets/Widgets.psm1" {
		t.Fatalf("unscoped body search: %s", names(free))
	}
	other := symIDs(t, w, `f.path = 'deploy.sh'`)
	hits, _ := runBody(t, w, q, search.Opts{Kind: "text", Scope: other})
	if len(hits) != 0 {
		t.Errorf("windows outside the scope: %s", names(hits))
	}
	for _, mode := range []string{"auto", "fts", "hybrid"} {
		hits, _ = runBody(t, w, q, search.Opts{Mode: mode, Scope: other})
		for _, h := range hits {
			if h.Path != "deploy.sh" {
				t.Errorf("%s: hit outside the scope: %+v", mode, h)
			}
		}
	}
	mine := symIDs(t, w, `f.path = 'Widgets/Widgets.psm1'`)
	hits, _ = runBody(t, w, q, search.Opts{Kind: "text", Scope: mine})
	if len(hits) == 0 {
		t.Errorf("no window inside the scope came back")
	}
	for _, h := range hits {
		if h.Path != "Widgets/Widgets.psm1" {
			t.Errorf("window outside Widgets.psm1: %+v", h)
		}
	}
}

// The centrality leg moves a heavily called symbol up and changes nothing when off.
func TestCentralityLegRaisesCalledSymbols(t *testing.T) {
	w := setup(t)
	base, route := run(t, w, "returns a widget by name", search.Opts{Mode: "fts", K: 20})
	if len(base) < 3 || strings.Contains(route, "centrality") {
		t.Fatalf("baseline: route=%s hits=%s", route, names(base))
	}
	var syms []search.Hit
	for _, h := range base {
		if h.TargetKind == "symbol" {
			syms = append(syms, h)
		}
	}
	if len(syms) < 3 {
		t.Fatalf("need symbol hits: %s", names(base))
	}
	last := syms[len(syms)-1]
	var fileID int64
	w.st.DB().QueryRow(`SELECT id FROM files LIMIT 1`).Scan(&fileID)
	for i, h := range syms[:len(syms)-1] {
		if _, err := w.st.DB().Exec(`INSERT INTO edges(src_symbol_id, dst_symbol_id, kind, file_id, line, col, source, confidence, provenance)
VALUES (?, ?, 'calls', ?, ?, 0, 'lsp', 'exact', 'exact')`, h.SymbolID, last.SymbolID, fileID, i); err != nil {
			t.Fatal(err)
		}
	}
	// a non-call edge into the same symbol must not count
	w.st.DB().Exec(`INSERT INTO edges(src_symbol_id, dst_symbol_id, kind, file_id, line, col, source, confidence, provenance)
VALUES (?, ?, 'imports', ?, 99, 0, 'lsp', 'exact', 'exact')`, base[0].SymbolID, base[1].SymbolID, fileID)
	off, route := run(t, w, "returns a widget by name", search.Opts{Mode: "fts", K: 20})
	if names(off) != names(base) || strings.Contains(route, "centrality") {
		t.Errorf("centrality off changed the answer: %s vs %s (%s)", names(off), names(base), route)
	}
	ex := &search.Explain{}
	on, route := run(t, w, "returns a widget by name", search.Opts{Mode: "fts", K: 20, Centrality: true, Explain: ex})
	if !strings.HasSuffix(route, "+centrality") {
		t.Fatalf("route = %s", route)
	}
	pos := func(hits []search.Hit, id int64) int {
		for i, h := range hits {
			if h.SymbolID == id {
				return i
			}
		}
		return -1
	}
	if pb, po := pos(base, last.SymbolID), pos(on, last.SymbolID); po < 0 || po >= pb {
		t.Errorf("heavily called symbol did not move up: %d -> %d (%s)", pb, po, names(on))
	}
	if len(on) != len(base) {
		t.Errorf("centrality changed the result set: %d vs %d", len(on), len(base))
	}
	doc := ex.Build(context.Background(), w.st, "fts", route, on, 0)
	found := false
	for _, l := range doc.Legs {
		found = found || l.ID == "centrality"
	}
	if !found {
		t.Errorf("explain has no centrality leg: %+v", doc.Legs)
	}
}
