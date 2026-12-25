package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

// setProvenance rewrites the provenance of the calls edge made at 1-based line of
// cycle.ps1 (every edge when line is 0).
func setProvenance(t *testing.T, e env, line int, prov string) {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	q, args := `UPDATE edges SET provenance=?`, []any{prov}
	if line > 0 {
		q += ` WHERE line=?`
		args = append(args, line-1)
	}
	if _, err := st.DB().Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// provTree is graphTree indexed with edges Alpha->Beta (cycle.ps1:2), Beta->Gamma
// (:5), Gamma->Alpha (:8), Delta->Gamma (:11) and the top level -> Alpha (:15),
// given the provenance exact, inferred, unknown, exact, exact.
func provTree(t *testing.T) env {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	setProvenance(t, e, 5, "inferred")
	setProvenance(t, e, 8, "unknown")
	return e
}

func TestGraphCommandsTagAndFilterByProvenance(t *testing.T) {
	provTree(t)

	// every edge says how it was found; a server's edges are exact whatever their confidence
	if got := mustOK(t, "callers", "Gamma"); got != "cycle.ps1:5  Beta  [lsp candidate references] [inferred]\ncycle.ps1:11  Delta  [lsp candidate references] [exact]\n" {
		t.Errorf("callers Gamma:\n%s", got)
	}
	if got := mustOK(t, "callers", "Alpha"); got != "cycle.ps1:8  Gamma  [lsp candidate references] [unknown]\ncycle.ps1:15  cycle.ps1 (top level)  [lsp candidate references] [exact]\n" {
		t.Errorf("callers Alpha:\n%s", got)
	}
	// --exact follows exact edges only
	if got := mustOK(t, "callers", "Gamma", "--exact"); got != "cycle.ps1:11  Delta  [lsp candidate references] [exact]\n" {
		t.Errorf("callers --exact:\n%s", got)
	}
	if got := mustOK(t, "callees", "cycle.ps1", "--exact"); got != "cycle.ps1:15  Alpha  [lsp candidate references] [exact]\n" {
		t.Errorf("callees file --exact:\n%s", got)
	}
	code, out, errw := cli(t, "callees", "Beta", "--exact")
	if code != 0 || out != "" || !strings.Contains(errw, "no callees of Beta found with --exact") || !strings.Contains(errw, "5 call edge(s): 3 exact, 1 unknown") ||
		!strings.Contains(errw, "unknown edges were written before provenance existed") {
		t.Errorf("callees Beta --exact: %d %q %q", code, out, errw)
	}

	// impact: the exact filter stops the walk at the first non-exact edge
	got := noRisk(mustOK(t, "impact", "Gamma"))
	for _, w := range []string{"d1  cycle.ps1:5  Beta -> Gamma  [lsp candidate references] [inferred]\n", "d3  cycle.ps1:8  Gamma -> Alpha  [lsp candidate references] [unknown]\n"} {
		if !strings.Contains(got, w) {
			t.Errorf("impact lacks %q:\n%s", w, got)
		}
	}
	if got := noRisk(mustOK(t, "impact", "Gamma", "--exact")); got != "d1  cycle.ps1:11  Delta -> Gamma  [lsp candidate references] [exact]\n" {
		t.Errorf("impact --exact:\n%s", got)
	}

	// path: every hop tagged, the weakest named; --exact refuses a path with a weaker hop
	if got := mustOK(t, "path", "Alpha", "Gamma"); got != "cycle.ps1:2  Alpha -> Beta  [lsp candidate references] [exact]\ncycle.ps1:5  Beta -> Gamma  [lsp candidate references] [inferred]\n"+
		"weakest hop: [inferred] hop 2 of 2, Beta -> Gamma (cycle.ps1:5)\n" {
		t.Errorf("path Alpha Gamma:\n%s", got)
	}
	// unknown ranks below inferred
	if got := mustOK(t, "path", "Gamma", "Beta"); !strings.HasSuffix(got, "weakest hop: [unknown] hop 1 of 2, Gamma -> Alpha (cycle.ps1:8)\n") {
		t.Errorf("path Gamma Beta:\n%s", got)
	}
	code, out, errw = cli(t, "path", "Alpha", "Gamma", "--exact")
	if code != 1 || out != "" || !strings.Contains(errw, "no call path from Alpha to Gamma") || !strings.Contains(errw, "with --exact") {
		t.Errorf("path --exact: %d %q %q", code, out, errw)
	}
	if got := mustOK(t, "path", "Alpha", "Beta", "--exact"); got != "cycle.ps1:2  Alpha -> Beta  [lsp candidate references] [exact]\nweakest hop: [exact] hop 1 of 1, Alpha -> Beta (cycle.ps1:2)\n" {
		t.Errorf("path --exact over an exact hop:\n%s", got)
	}

	// JSON carries the provenance of every edge, path the weakest hop
	var cj struct {
		Edges []struct {
			From       string
			Provenance string `json:"provenance"`
		} `json:"edges"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "callers", "Gamma", "--json")), &cj); err != nil || len(cj.Edges) != 2 || cj.Edges[0].Provenance != "inferred" || cj.Edges[1].Provenance != "exact" {
		t.Errorf("callers json: %v %+v", err, cj)
	}
	if err := json.Unmarshal([]byte(mustOK(t, "callers", "Gamma", "--exact", "--json")), &cj); err != nil || len(cj.Edges) != 1 || cj.Edges[0].From != "Delta" {
		t.Errorf("callers --exact json: %v %+v", err, cj)
	}
	var pj struct {
		Edges []struct {
			Provenance string `json:"provenance"`
		} `json:"edges"`
		Weakest    string `json:"weakest_provenance"`
		WeakestHop int    `json:"weakest_hop"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "path", "Alpha", "Gamma", "--json")), &pj); err != nil || len(pj.Edges) != 2 || pj.Edges[0].Provenance != "exact" || pj.Weakest != "inferred" || pj.WeakestHop != 2 {
		t.Errorf("path json: %v %+v", err, pj)
	}
	var ij struct {
		Edges []struct {
			Provenance string `json:"provenance"`
		} `json:"edges"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "impact", "Gamma", "--json", "--depth", "1")), &ij); err != nil || len(ij.Edges) != 2 || ij.Edges[0].Provenance != "exact" || ij.Edges[1].Provenance != "inferred" {
		t.Errorf("impact json: %v %+v", err, ij)
	}

	// stats counts the edges by provenance
	if out := mustOK(t, "stats"); !strings.Contains(out, "by prov:   exact 3, inferred 1, unknown 1") {
		t.Errorf("stats:\n%s", out)
	}
}

// An index made before provenance has every edge unknown: it prints plainly,
// --exact finds nothing and says why, and edges are rewritten (with a real
// provenance) when a file of their language is indexed again.
func TestUnknownProvenanceOfOldEdgesIsRewrittenOnReindex(t *testing.T) {
	e := provTree(t)
	setProvenance(t, e, 0, "unknown")
	if got := mustOK(t, "callers", "Gamma"); got != "cycle.ps1:5  Beta  [lsp candidate references] [unknown]\ncycle.ps1:11  Delta  [lsp candidate references] [unknown]\n" {
		t.Errorf("callers on old edges:\n%s", got)
	}
	code, out, errw := cli(t, "callers", "Gamma", "--exact")
	if code != 0 || out != "" || !strings.Contains(errw, "5 call edge(s): 0 exact, 5 unknown") || !strings.Contains(errw, "indexed again") {
		t.Errorf("callers --exact on old edges: %d %q %q", code, out, errw)
	}
	if out := mustOK(t, "stats"); !strings.Contains(out, "by prov:   unknown 5") {
		t.Errorf("stats:\n%s", out)
	}
	// nothing else changed: no re-index is asked for
	if out := mustOK(t, "index", e.root, "--quiet"); !strings.Contains(out, "indexed 0") {
		t.Errorf("an unchanged index re-indexed: %s", out)
	}
	// a changed file rewrites its language's edges
	p := filepath.Join(e.root, "cycle.ps1")
	b, _ := os.ReadFile(p)
	os.WriteFile(p, append(b, []byte("# changed\n")...), 0o644)
	mustOK(t, "index", e.root, "--quiet")
	if out := mustOK(t, "stats"); !strings.Contains(out, "by prov:   exact 5") {
		t.Errorf("stats after the re-index:\n%s", out)
	}
	if got := mustOK(t, "callers", "Gamma", "--exact"); !strings.Contains(got, "Beta") || !strings.Contains(got, "Delta") {
		t.Errorf("callers --exact after the re-index:\n%s", got)
	}
}
