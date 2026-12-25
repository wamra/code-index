package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

// seedSummary gives the symbol with this qualified name a finished summary.
func seedSummary(t *testing.T, e env, qualified, text string) {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key := "test-key-" + qualified
	if _, err := st.DB().Exec(`UPDATE symbols SET summary_key=? WHERE qualified_name=?`, key, qualified); err != nil {
		t.Fatal(err)
	}
	if err := store.SummaryOK(context.Background(), st.DB(), key, "function", "test", text); err != nil {
		t.Fatal(err)
	}
}

// editFile appends a comment, so the file differs from what was indexed.
func TestSummariesAreOptInAndLeaveTheDefaultOutputAlone(t *testing.T) {
	e := givenGraphIndex(t)
	cmds := [][]string{
		{"graph", "Gamma"}, {"graph", "Gamma", "--json"}, {"graph", "Gamma", "--tests"},
		{"callers", "Gamma"}, {"callers", "Gamma", "--json"},
		{"callees", "Gamma"}, {"callees", "Gamma", "--json"},
		{"impact", "Gamma"}, {"impact", "Gamma", "--json"},
	}
	before := map[string]string{}
	for _, c := range cmds {
		_, out, _ := cli(t, c...)
		before[strings.Join(c, " ")] = out
	}
	seedSummary(t, e, "Beta", "Calls Gamma and nothing else.")
	seedSummary(t, e, "Delta", "Wraps Gamma.")
	seedSummary(t, e, "Gamma", "Calls Alpha.")
	for _, c := range cmds {
		if _, out, _ := cli(t, c...); out != before[strings.Join(c, " ")] {
			t.Errorf("%v changed after summaries were stored:\n%s\nwas:\n%s", c, out, before[strings.Join(c, " ")])
		}
	}
}

func TestGraphSummaries(t *testing.T) {
	e := givenGraphIndex(t)
	seedSummary(t, e, "Beta", "Calls Gamma and nothing else.")
	seedSummary(t, e, "Gamma", strings.Repeat("long ", 80))
	got := mustOK(t, "graph", "Gamma", "--depth", "1", "--summaries")
	lines := strings.Split(got, "\n")
	var gammaAt, betaAt = -1, -1
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "n1 function Gamma"):
			gammaAt = i
		case strings.HasPrefix(l, "n2 function Beta"):
			betaAt = i
		}
	}
	if gammaAt < 0 || betaAt < 0 {
		t.Fatalf("nodes missing:\n%s", got)
	}
	if want := "  Calls Gamma and nothing else."; lines[betaAt+1] != want {
		t.Errorf("summary under Beta = %q, want %q", lines[betaAt+1], want)
	}
	if l := lines[gammaAt+1]; !strings.HasPrefix(l, "  long long") || !strings.HasSuffix(l, "...") || len([]rune(l)) > 2+120+3 {
		t.Errorf("long summary not cut to 120: %q", l)
	}
	if strings.Contains(lines[gammaAt+2], "summary") || !strings.HasPrefix(lines[gammaAt+2], "n2 ") {
		t.Errorf("a node without a summary gets no extra line:\n%s", got)
	}
	var j struct {
		Nodes []map[string]any `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "graph", "Gamma", "--depth", "1", "--summaries", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	with, without := 0, 0
	for _, n := range j.Nodes {
		if s, ok := n["summary"]; ok {
			with++
			if s == "" {
				t.Errorf("empty summary field must be omitted: %v", n)
			}
		} else {
			without++
		}
	}
	if with != 2 || without == 0 {
		t.Errorf("summary field on %d nodes, absent on %d; want 2 with, some without", with, without)
	}
}

func TestEdgeCommandsSummaries(t *testing.T) {
	e := givenGraphIndex(t)
	seedSummary(t, e, "Beta", "Beta summary.")
	seedSummary(t, e, "Gamma", "Gamma summary.")
	seedSummary(t, e, "Alpha", "Alpha summary.")
	// callers show the calling symbol, callees the called one, impact the caller
	if got := mustOK(t, "callers", "Gamma", "--summaries"); !strings.Contains(got, "  Beta  [") || !strings.Contains(got, "\n  Beta summary.\n") || strings.Contains(got, "Gamma summary") {
		t.Errorf("callers --summaries:\n%s", got)
	}
	if got := mustOK(t, "callees", "Beta", "--summaries"); !strings.Contains(got, "\n  Gamma summary.\n") {
		t.Errorf("callees --summaries:\n%s", got)
	}
	got := mustOK(t, "impact", "Gamma", "--summaries")
	if !strings.Contains(got, "\n  Beta summary.\n") || !strings.Contains(got, "\n  Alpha summary.\n") {
		t.Errorf("impact --summaries:\n%s", got)
	}
	for _, c := range []string{"callers", "callees", "impact"} {
		var j struct {
			Edges []map[string]any `json:"edges"`
		}
		if err := json.Unmarshal([]byte(mustOK(t, c, "Gamma", "--summaries", "--json")), &j); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, ed := range j.Edges {
			if s, ok := ed["summary"]; ok {
				n++
				if s == "" {
					t.Errorf("%s: empty summary kept", c)
				}
			}
		}
		if len(j.Edges) == 0 || n == 0 {
			t.Errorf("%s --json --summaries: %d edges, %d with a summary", c, len(j.Edges), n)
		}
	}
	if code, _, errw := cli(t, "impact", "--diff", "--summaries"); code != 2 {
		t.Errorf("impact --diff --summaries: %d %q", code, errw)
	}
}
