package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

func TestSearchWithinScopesHitsToTheNeighbourhood(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")

	for _, mode := range []string{"auto", "fts", "hybrid"} {
		free := mustOK(t, "search", "Lone", "--mode", mode)
		if !strings.Contains(free, "Lone") {
			t.Fatalf("%s: unscoped search lacks Lone:\n%s", mode, free)
		}
		out := mustOK(t, "search", "Lone", "--mode", mode, "--within", "Gamma")
		if strings.Contains(out, "] function Lone") {
			t.Errorf("%s: Lone is outside the neighbourhood of Gamma but came back:\n%s", mode, out)
		}
		if !strings.Contains(out, "scope: 4 symbols within depth 3 (both) of Gamma; the walk was whole") {
			t.Errorf("%s: scope line missing:\n%s", mode, out)
		}
	}
	// an inside symbol is found, and the direction narrows the scope
	if out := mustOK(t, "search", "Delta", "--within", "Gamma", "--within-dir", "in", "--within-depth", "1"); !strings.Contains(out, "function Delta") || !strings.Contains(out, "scope: 3 symbols within depth 1 (in) of Gamma") {
		t.Errorf("Delta in the callers of Gamma:\n%s", out)
	}
	if out := mustOK(t, "search", "Delta", "--within", "Gamma", "--within-dir", "out", "--within-depth", "1"); strings.Contains(out, "function Delta") {
		t.Errorf("Delta is not called by Gamma:\n%s", out)
	}
	// JSON carries the same facts
	var doc struct {
		Hits []struct {
			Qualified string `json:"qualified_name"`
		} `json:"hits"`
		Scope struct {
			Symbol  string `json:"symbol"`
			Dir     string `json:"dir"`
			Depth   int    `json:"depth"`
			Symbols int    `json:"symbols"`
			Cut     int    `json:"cut"`
		} `json:"scope"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "search", "Alpha", "--within", "Gamma", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Scope.Symbol != "Gamma" || doc.Scope.Dir != "both" || doc.Scope.Depth != 3 || doc.Scope.Symbols != 4 || doc.Scope.Cut != 0 || len(doc.Hits) == 0 {
		t.Errorf("json scope: %+v hits %v", doc.Scope, doc.Hits)
	}
	// a search without --within has no scope key
	if strings.Contains(mustOK(t, "search", "Alpha", "--json"), `"scope"`) {
		t.Errorf("unscoped json has a scope")
	}
	// the walk's cut is said
	old := scopeNodeCap
	scopeNodeCap = 1
	defer func() { scopeNodeCap = old }()
	if out := mustOK(t, "search", "Alpha", "--within", "Gamma", "--within-dir", "in"); !strings.Contains(out, "the walk was cut: ") {
		t.Errorf("cut not reported:\n%s", out)
	}
}

func TestSearchWithinErrors(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	code, _, errw := cli(t, "search", "x", "--within", "Dup")
	if code != 1 || !strings.Contains(errw, `"Dup" is ambiguous (2 candidates)`) || !strings.Contains(errw, "d1.ps1:1") {
		t.Errorf("ambiguous: %d %q", code, errw)
	}
	code, _, errw = cli(t, "search", "x", "--within", "Nope")
	if code != 1 || !strings.Contains(errw, `no symbol matches "Nope"`) {
		t.Errorf("unknown: %d %q", code, errw)
	}
	for _, args := range [][]string{
		{"search", "x", "--within-dir", "in"},
		{"search", "x", "--within-depth", "2"},
		{"search", "x", "--within", "Gamma", "--within-dir", "sideways"},
		{"search", "x", "--within", "Gamma", "--within-depth", "0"},
		{"search", "x", "--within", "Gamma", "--peers"},
	} {
		if code, _, errw := cli(t, args...); code != 2 || !strings.Contains(errw, "--within") {
			t.Errorf("%v: %d %q", args, code, errw)
		}
	}
	if code, _, errw := cli(t, "search", "Alpha", "--within", "Gamma", "--within-depth", "99"); code != 0 || !strings.Contains(errw, "limited to 10") {
		t.Errorf("depth clamp: %d %q", code, errw)
	}
}

func TestSearchRankCentralityFlagAndConfig(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	off := mustOK(t, "search", "function", "--mode", "fts", "--k", "20")
	if strings.Contains(off, "centrality") {
		t.Errorf("default ranking mentions centrality:\n%s", off)
	}
	on := mustOK(t, "search", "function", "--mode", "fts", "--k", "20", "--rank-centrality")
	if !strings.Contains(on, "+centrality") {
		t.Errorf("--rank-centrality route:\n%s", on)
	}
	var doc struct {
		Explain struct {
			Legs []struct{ ID string } `json:"legs"`
		} `json:"explain"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "search", "function", "--mode", "fts", "--k", "20", "--rank-centrality", "--json", "--explain")), &doc); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range doc.Explain.Legs {
		ids = append(ids, l.ID)
	}
	if !strings.Contains(strings.Join(ids, ","), "centrality") {
		t.Errorf("explain legs: %v", ids)
	}
	mustOK(t, "config", "set", "search.rank_centrality=true")
	if out := mustOK(t, "search", "function", "--mode", "fts", "--k", "20"); !strings.Contains(out, "+centrality") {
		t.Errorf("config key not honoured:\n%s", out)
	}
	if out := mustOK(t, "search", "function", "--mode", "fts", "--k", "20", "--rank-centrality=false"); strings.Contains(out, "centrality") {
		t.Errorf("--rank-centrality=false not honoured:\n%s", out)
	}
}

// search.include_peers does not carry a scope over to other repos: the peers' ids differ.
func TestSearchWithinIgnoresIncludePeers(t *testing.T) {
	e := newPeerEnv(t)
	cur, peer := e.repo(t, "cur"), e.repo(t, "peer")
	seed(t, cur, "", widgets("A", 2), "")
	seed(t, peer, "", widgets("B", 2), "")
	e.central["paths"] = map[string]any{"peers": []string{peer}}
	e.central["search"] = map[string]any{"include_peers": true}
	e.write(t)
	if r, _, _ := searchAt(t, cur); len(r.Hits) != 4 {
		t.Fatalf("include_peers must search the peers: %v", quals(r.Hits))
	}
	// the seeded symbols have no line columns, which `show`-style lookups read
	st, err := store.Open(filepath.Join(cur, ".index", "code.db"))
	if err != nil {
		t.Fatal(err)
	}
	st.DB().Exec(`UPDATE symbols SET start_line = 0, start_col = 0, end_line = 0, end_col = 0`)
	st.Close()
	t.Chdir(cur)
	code, out, errw := cli(t, "search", "widget", "--mode", "fts", "--within", "AWidget1")
	if code != 0 || strings.Contains(out, "(repo:") || !strings.Contains(out, "scope: 1 symbols within depth 3 (both) of AWidget1") || !strings.Contains(errw, "search.include_peers is ignored") {
		t.Errorf("within with include_peers: %d\n%s\n%s", code, out, errw)
	}
	if strings.Contains(out, "BWidget") {
		t.Errorf("a peer's hit under a scope:\n%s", out)
	}
}
