package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/matrixtest"
)

// modelEdge is one call edge of graphTree's cycle.ps1 as the tests know it:
// the 1-based line of the call, the calling function ("" for top-level code)
// and the called function.
type modelEdge struct {
	line     int
	from, to string
}

// graphModel is the call graph of graphTree, written down from its source text.
var graphModel = []modelEdge{
	{2, "Alpha", "Beta"},
	{5, "Beta", "Gamma"},
	{8, "Gamma", "Alpha"},
	{11, "Delta", "Gamma"},
	{15, "", "Alpha"},
}

// variedLine is the edge whose provenance the matrix changes (Beta -> Gamma).
const variedLine = 5

// givenGraphIndex indexes graphTree once; every edge starts as exact.
func givenGraphIndex(t *testing.T) env {
	t.Helper()
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	setProvenance(t, e, 0, "exact")
	return e
}

// whenGraphJSON runs a graph command with --json and returns its edges as
// "d<depth> <line> <provenance>" keys, sorted (depth 0 for callers and callees,
// the level for impact, the hop number for path).
func whenGraphJSON(t *testing.T, args ...string) []string {
	t.Helper()
	var got struct {
		Edges []struct {
			Line       int    `json:"line"`
			Provenance string `json:"provenance"`
			Depth      int    `json:"depth"`
		} `json:"edges"`
	}
	out := mustOK(t, append(args, "--json")...)
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	keys := []string{}
	for _, e := range got.Edges {
		keys = append(keys, edgeKey(e.Depth, e.Line, e.Provenance))
	}
	sort.Strings(keys)
	return keys
}

func edgeKey(depth, line int, prov string) string {
	return fmt.Sprintf("d%d %d %s", depth, line, prov)
}

// graphWant is what a graph command must answer.
type graphWant struct {
	edges   []string // edge keys, sorted
	noPath  bool     // path: exit 1, no call path
	weakest int      // path: the 1-based weakest hop
}

// expectedGraph is the oracle of the matrix. It follows the documented rules
// over graphModel: callers and callees list the edges into and out of the
// symbol; impact walks callers breadth-first up to --depth levels (default 3),
// expands a symbol once and gives top-level code no callers; path is the
// shortest chain and names its weakest hop, the first one on a tie, with
// unknown below inferred below exact; --exact leaves out every edge whose
// provenance is not exact.
func expectedGraph(query, provenance string, exact bool, depth int) graphWant {
	prov := func(e modelEdge) string {
		if e.line == variedLine {
			return provenance
		}
		return "exact"
	}
	var usable []modelEdge
	for _, e := range graphModel {
		if !exact || prov(e) == "exact" {
			usable = append(usable, e)
		}
	}
	var w graphWant
	switch query {
	case "callers": // of Gamma
		for _, e := range usable {
			if e.to == "Gamma" {
				w.edges = append(w.edges, edgeKey(0, e.line, prov(e)))
			}
		}
	case "callees": // of Beta
		for _, e := range usable {
			if e.from == "Beta" {
				w.edges = append(w.edges, edgeKey(0, e.line, prov(e)))
			}
		}
	case "impact": // of Gamma
		visited := map[string]bool{"Gamma": true}
		frontier := []string{"Gamma"}
		for level := 1; level <= depth && len(frontier) > 0; level++ {
			var next []string
			for _, sym := range frontier {
				for _, e := range usable {
					if e.to != sym {
						continue
					}
					w.edges = append(w.edges, edgeKey(level, e.line, prov(e)))
					if e.from != "" && !visited[e.from] {
						visited[e.from] = true
						next = append(next, e.from)
					}
				}
			}
			frontier = next
		}
	case "path": // Alpha to Gamma: the only chain is Alpha -> Beta -> Gamma
		if exact && provenance != "exact" {
			w.noPath = true
			break
		}
		w.edges = []string{edgeKey(1, 2, "exact"), edgeKey(2, variedLine, provenance)} // depth is the hop number
		w.weakest = 1
		if provenance != "exact" {
			w.weakest = 2
		}
	}
	sort.Strings(w.edges)
	if w.edges == nil {
		w.edges = []string{}
	}
	return w
}

func TestGraphQueryMatrix(t *testing.T) {
	// Full: 36 combinations after the exclusions, and the conditions interact
	// (--exact matters only for an edge that is not exact, and how far it cuts
	// the answer depends on the query and the depth).
	m := matrixtest.Matrix{
		Name: "graph query by edge provenance",
		Dims: []matrixtest.Dim{
			{Name: "query", Levels: []string{"callers", "callees", "impact", "path"}},
			{Name: "provenance", Levels: []string{"exact", "inferred", "unknown"}},
			{Name: "exact-flag", Levels: []string{"off", "on"}},
			{Name: "depth", Levels: []string{"default", "1", "2"}},
		},
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{
			{Reason: "--depth is a flag of impact only", Match: func(c matrixtest.Combo) bool {
				return !c.Is("query", "impact") && !c.Is("depth", "default")
			}},
		},
	}
	e := givenGraphIndex(t)
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		setProvenance(t, e, variedLine, c.Get("provenance"))
		exact := c.Is("exact-flag", "on")
		depth := 3
		var args []string
		switch c.Get("query") {
		case "callers":
			args = []string{"callers", "Gamma"}
		case "callees":
			args = []string{"callees", "Beta"}
		case "impact":
			args = []string{"impact", "Gamma"}
			if !c.Is("depth", "default") {
				args = append(args, "--depth", c.Get("depth"))
				fmt.Sscan(c.Get("depth"), &depth)
			}
		case "path":
			args = []string{"path", "Alpha", "Gamma"}
		}
		if exact {
			args = append(args, "--exact")
		}
		want := expectedGraph(c.Get("query"), c.Get("provenance"), exact, depth)

		if want.noPath {
			code, out, errw := cli(t, args...)
			if code != 1 || out != "" || !strings.Contains(errw, "no call path from Alpha to Gamma") || !strings.Contains(errw, "--exact") {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 and no call path with --exact", code, out, errw)
			}
			return
		}
		if got := whenGraphJSON(t, args...); strings.Join(got, "\n") != strings.Join(want.edges, "\n") {
			t.Errorf("edges = %v, want %v", got, want.edges)
		}
		// the text form lists the same number of edges, each tagged with its provenance
		text := noRisk(mustOK(t, args...))
		tagged := strings.Count(text, " [exact]\n") + strings.Count(text, " [inferred]\n") + strings.Count(text, " [unknown]\n")
		if tagged != len(want.edges) {
			t.Errorf("text lists %d tagged edge(s), want %d:\n%s", tagged, len(want.edges), text)
		}
		if c.Is("query", "path") {
			wantLine := fmt.Sprintf("weakest hop: [%s] hop %d of 2,", map[bool]string{true: "exact", false: c.Get("provenance")}[want.weakest == 1], want.weakest)
			if !strings.Contains(text, wantLine) {
				t.Errorf("path lacks %q:\n%s", wantLine, text)
			}
		}
	})
}
