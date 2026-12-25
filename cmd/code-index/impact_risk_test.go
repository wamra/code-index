package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

type impactJSON struct {
	Edges []struct {
		From, To   string
		Path       string
		Line       int
		Provenance string
		Risk       *struct {
			Exact  bool `json:"exact"`
			FanIn  int  `json:"fan_in"`
			Tested bool `json:"tested"`
		} `json:"risk"`
	} `json:"edges"`
}

// riskTree: Target is called by Hub (called by A, B and C), Leaf (called by nobody),
// TestedCaller (called from a test file) and Guess (an inferred edge, very popular).
func riskTree(t *testing.T, e env) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(e.root, "*"))
	for _, f := range files {
		os.RemoveAll(f)
	}
	for p, body := range map[string]string{
		"core.ps1":         "function Target {\n}\nfunction Hub {\n  Target\n}\nfunction Leaf {\n  Target\n}\nfunction TestedCaller {\n  Target\n}\nfunction Guess {\n  Target\n}\n",
		"users.ps1":        "function A {\n  Hub\n  Guess\n}\nfunction B {\n  Hub\n  Guess\n}\nfunction C {\n  Hub\n  Guess\n}\nfunction D {\n  Guess\n}\nfunction Lcaller {\n  Leaf\n}\n",
		"core_test.py":     "",
		"verify.Tests.ps1": "function TestOne {\n  TestedCaller\n}\n",
	} {
		os.WriteFile(filepath.Join(e.root, p), []byte(body), 0o644)
	}
	os.Remove(filepath.Join(e.root, "core_test.py"))
}

func TestImpactRiskOrderKeepsTheSameSet(t *testing.T) {
	e := setupOpts(t, "", "refs")
	riskTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	// the extractor marks every edge exact: make Guess's edge into Target an inferred one
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE edges SET provenance = 'inferred' WHERE dst_symbol_id = (SELECT id FROM symbols WHERE name='Target') AND src_symbol_id = (SELECT id FROM symbols WHERE name='Guess')`); err != nil {
		t.Fatal(err)
	}
	st.Close()

	var j impactJSON
	if err := json.Unmarshal([]byte(mustOK(t, "impact", "Target", "--depth", "1", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, ed := range j.Edges {
		order = append(order, ed.From)
		if ed.Risk == nil {
			t.Fatalf("no risk on %+v", ed)
		}
	}
	// exact edges first (Hub has 3 callers, the others none: ties keep the old order, untested before tested), the inferred one last
	if got := strings.Join(order, " "); got != "Hub Leaf TestedCaller Guess" {
		t.Errorf("order = %s", got)
	}
	last := j.Edges[3]
	if last.Risk.Exact || last.Risk.FanIn != 4 {
		t.Errorf("Guess risk = %+v", last.Risk)
	}
	if j.Edges[1].Risk.Tested || !j.Edges[2].Risk.Tested {
		t.Errorf("tested flags: Leaf %+v TestedCaller %+v", j.Edges[1].Risk, j.Edges[2].Risk)
	}
	// the same set as the plain walk: compare with callers (depth 1 is exactly the callers)
	var cj impactJSON
	if err := json.Unmarshal([]byte(mustOK(t, "callers", "Target", "--json")), &cj); err != nil {
		t.Fatal(err)
	}
	key := func(j impactJSON) []string {
		var k []string
		for _, ed := range j.Edges {
			k = append(k, ed.From+"@"+ed.Path+":"+string(rune('0'+ed.Line)))
		}
		sort.Strings(k)
		return k
	}
	if strings.Join(key(j), ",") != strings.Join(key(cj), ",") {
		t.Errorf("set changed:\n%v\n%v", key(j), key(cj))
	}
	// deeper: the count is what it was and the text carries the tag
	var deep impactJSON
	if err := json.Unmarshal([]byte(mustOK(t, "impact", "Target", "--json")), &deep); err != nil {
		t.Fatal(err)
	}
	// Target <- Hub, Leaf, TestedCaller, Guess (d1); Hub <- A B C; Guess <- A B C D; TestedCaller <- TestOne; Leaf <- Lcaller
	if len(deep.Edges) != 4+3+4+1+1 {
		t.Errorf("deep set size = %d", len(deep.Edges))
	}
	if out := mustOK(t, "impact", "Target"); !strings.Contains(out, "[risk: exact, fan-in 3, untested]") || !strings.Contains(out, "[risk: not exact, fan-in 4, untested]") {
		t.Errorf("text tags:\n%s", out)
	}
	// callers and callees stay as they were: no risk key
	if strings.Contains(mustOK(t, "callers", "Target", "--json"), `"risk"`) {
		t.Errorf("callers json grew a risk key")
	}
}

// noRisk drops the risk tag impact appends to each line, so a test of the edge text itself reads as before.
func noRisk(s string) string { return riskTagRe.ReplaceAllString(s, "") }

var riskTagRe = regexp.MustCompile(`  \[risk: [^\]]*\]`)
