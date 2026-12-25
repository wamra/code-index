package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

// usageTree replaces the fixture with: Alpha called at line 8, read at 9 and written
// at 10 by Beta, Box used as a type at 11, and a second file that reads Alpha.
const usageTreeA = "function Alpha {\n}\nclass Box {\n  function Open {\n  }\n}\nfunction Beta {\n  Alpha\n  Gamma = Alpha\n  Alpha = 2\n  Box\n}\n"
const usageTreeB = "function Other {\n  Gamma = Alpha\n}\n"

const usageFakeOpts = "refs,callhier,callstrict,highlight,impl,typehier"

func usageTree(t *testing.T, e env, files map[string]string) {
	t.Helper()
	old, _ := filepath.Glob(filepath.Join(e.root, "*"))
	for _, f := range old {
		os.RemoveAll(f)
	}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(e.root, n), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// setUsagesConfig sets index.usages in the test's config file.
func setUsagesConfig(t *testing.T, e env, on bool) {
	t.Helper()
	b, _ := os.ReadFile(e.cfgPath)
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["index"] = map[string]any{"usages": on}
	b, _ = json.Marshal(cfg)
	if err := os.WriteFile(e.cfgPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func indexedUsageTree(t *testing.T) env {
	t.Helper()
	e := setupOpts(t, "", usageFakeOpts)
	usageTree(t, e, map[string]string{"a.ps1": usageTreeA, "b.ps1": usageTreeB})
	mustOK(t, "index", e.root, "--quiet")
	return e
}

func TestUsagesGroupsByKindThenFile(t *testing.T) {
	indexedUsageTree(t)
	got := mustOK(t, "usages", "Alpha")
	for _, want := range []string{
		"usages Alpha (function a.ps1:1) | 4 sites: call 1, read 2, write 1, type 0, other 0 | changed since index: 0 files\n",
		"complete: yes",
		"call (1)\n  a.ps1 (1)\n    a.ps1:8  in Beta\n",
		"read (2)\n  a.ps1 (1)\n    a.ps1:9  in Beta\n  b.ps1 (1)\n    b.ps1:2  in Other\n",
		"write (1)\n  a.ps1 (1)\n    a.ps1:10  in Beta\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("usages Alpha:\n%s\nmissing %q", got, want)
		}
	}
	if strings.Contains(got, "type (") || strings.Contains(got, "other (") {
		t.Errorf("an empty group is printed:\n%s", got)
	}
	if box := mustOK(t, "usages", "Box"); !strings.Contains(box, "type 1") || !strings.Contains(box, "type (1)\n  a.ps1 (1)\n    a.ps1:11  in Beta") {
		t.Errorf("usages Box:\n%s", box)
	}
}

func TestUsagesKindAndPathFilters(t *testing.T) {
	indexedUsageTree(t)
	got := mustOK(t, "usages", "Alpha", "--kind", "write,read")
	if !strings.Contains(got, "| kinds=read,write") || strings.Contains(got, "call (") || !strings.Contains(got, "read (2)") || !strings.Contains(got, "write (1)") {
		t.Errorf("--kind read,write:\n%s", got)
	}
	got = mustOK(t, "usages", "Alpha", "--path", "b.ps1")
	if !strings.Contains(got, "1 sites: call 0, read 1") || strings.Contains(got, "    a.ps1:") || !strings.Contains(got, "| path=b.ps1") {
		t.Errorf("--path b.ps1:\n%s", got)
	}
	if got = mustOK(t, "usages", "Alpha", "--path", "*.ps1"); !strings.Contains(got, "4 sites") {
		t.Errorf("--path glob:\n%s", got)
	}
	if got = mustOK(t, "usages", "Alpha", "--path", "re:^zzz"); !strings.Contains(got, "0 sites") {
		t.Errorf("--path regex:\n%s", got)
	}
	for _, args := range [][]string{{"usages", "Alpha", "--kind", "nope"}, {"usages", "Alpha", "--kind", "read,read"}, {"usages"}, {"usages", "Alpha", "--cap", "0"}, {"usages", "Alpha", "--budget", "10"}} {
		if code, _, errw := cli(t, args...); code != 2 || !strings.Contains(errw, "usage") {
			t.Errorf("%v: %d %q", args, code, errw)
		}
	}
}

func TestUsagesUnknownAndAmbiguousSymbolsBehaveLikeGraph(t *testing.T) {
	e := setupOpts(t, "", usageFakeOpts)
	usageTree(t, e, map[string]string{"a.ps1": "function Twin {\n}\n", "b.ps1": "function Twin {\n}\n"})
	mustOK(t, "index", e.root, "--quiet")
	code, _, errw := cli(t, "usages", "Nope")
	_, _, gerr := cli(t, "graph", "Nope")
	if code != 1 || !strings.Contains(errw, `no symbol matches "Nope"`) || strings.ReplaceAll(errw, "usages:", "graph:") != gerr {
		t.Errorf("unknown: %d %q vs graph %q", code, errw, gerr)
	}
	code, _, errw = cli(t, "usages", "Twin")
	_, _, gerr = cli(t, "graph", "Twin")
	if code != 1 || !strings.Contains(errw, `"Twin" is ambiguous (2 candidates)`) || strings.ReplaceAll(errw, "usages:", "graph:") != gerr {
		t.Errorf("ambiguous: %d %q vs graph %q", code, errw, gerr)
	}
	if got := mustOK(t, "usages", "a.ps1:1"); !strings.Contains(got, "usages Twin") {
		t.Errorf("path:line:\n%s", got)
	}
}

func TestUsagesJSON(t *testing.T) {
	indexedUsageTree(t)
	var j struct {
		Schema string `json:"schema"`
		Symbol struct {
			Qualified string `json:"qualified_name"`
		} `json:"symbol"`
		Kinds  []string       `json:"kinds"`
		Counts map[string]int `json:"counts"`
		Total  int            `json:"total"`
		Sites  []struct {
			Kind   string `json:"kind"`
			Path   string `json:"path"`
			In     string `json:"in"`
			InKind string `json:"in_kind"`
			Line   int    `json:"line"`
			Col    int    `json:"col"`
		} `json:"sites"`
		Via struct {
			Asked           bool `json:"asked"`
			Implementations int  `json:"implementations"`
		} `json:"via_implementations"`
		Completeness struct {
			Complete   bool     `json:"complete"`
			Reasons    []string `json:"reasons"`
			UsageStage string   `json:"usage_stage"`
		} `json:"completeness"`
		Notes []string `json:"notes"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "usages", "Alpha", "--json", "--cap", "1")), &j); err != nil {
		t.Fatal(err)
	}
	if j.Schema != "code-usages/1" || j.Symbol.Qualified != "Alpha" || j.Total != 4 || len(j.Sites) != 4 || j.Counts["read"] != 2 || j.Counts["call"] != 1 || j.Counts["write"] != 1 {
		t.Errorf("json %+v", j)
	}
	if !j.Completeness.Complete || j.Completeness.UsageStage != "complete" || len(j.Completeness.Reasons) != 0 || j.Notes == nil || j.Via.Asked {
		t.Errorf("completeness %+v notes %v via %+v", j.Completeness, j.Notes, j.Via)
	}
	if s := j.Sites[0]; s.Kind != "call" || s.Path != "a.ps1" || s.Line != 8 || s.In != "Beta" || s.InKind != "function" {
		t.Errorf("first site %+v", s)
	}
}

func TestUsagesCompletenessLineVariants(t *testing.T) {
	line := func(t *testing.T, args ...string) string {
		t.Helper()
		out := mustOK(t, append([]string{"usages", "Alpha"}, args...)...)
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "complete:") {
				return l
			}
		}
		t.Fatalf("no completeness line:\n%s", out)
		return ""
	}
	t.Run("changed since indexing", func(t *testing.T) {
		e := indexedUsageTree(t)
		os.WriteFile(filepath.Join(e.root, "b.ps1"), []byte(usageTreeB+"# edit\n"), 0o644)
		if l := line(t); !strings.HasPrefix(l, "complete: NO - ") || !strings.Contains(l, "1 file(s) changed since indexing") {
			t.Error(l)
		}
		if out := mustOK(t, "usages", "Alpha"); !strings.Contains(out, "changed since index: 1 files") {
			t.Error(out)
		}
	})
	t.Run("failed file", func(t *testing.T) {
		e := setupOpts(t, "", usageFakeOpts+",failpath=broken")
		usageTree(t, e, map[string]string{"a.ps1": usageTreeA, "broken.ps1": "function Broken {\n}\n"})
		cli(t, "index", e.root, "--quiet") // exits 1: one file failed
		if l := line(t); !strings.Contains(l, "1 file(s) failed to index") {
			t.Error(l)
		}
	})
	t.Run("text only", func(t *testing.T) {
		e := setupOpts(t, "", usageFakeOpts)
		usageTree(t, e, map[string]string{"a.ps1": usageTreeA, "helper.rb": "def a\n  Alpha\nend\n"})
		mustOK(t, "index", e.root, "--quiet")
		if l := line(t); !strings.Contains(l, "1 file(s) are indexed as plain text only") {
			t.Error(l)
		}
	})
	t.Run("switched off", func(t *testing.T) {
		e := indexedUsageTree(t)
		setUsagesConfig(t, e, false)
		if l := line(t); !strings.Contains(l, "index.usages is false") {
			t.Error(l)
		}
		// the rows stay: only the calls and the old uses are listed, nothing was removed
		if out := mustOK(t, "usages", "Alpha"); !strings.Contains(out, "read (2)") {
			t.Errorf("rows removed by switching off:\n%s", out)
		}
	})
	t.Run("cut stage", func(t *testing.T) {
		e := indexedUsageTree(t)
		setMeta(t, e, "usages_lang:powershell", "1:cut 3/10")
		if l := line(t); !strings.Contains(l, "cut by its time limit after 3 of 10 symbols") {
			t.Error(l)
		}
	})
	t.Run("server without references", func(t *testing.T) {
		e := setupOpts(t, "", "callhier")
		usageTree(t, e, map[string]string{"a.ps1": usageTreeA})
		mustOK(t, "index", e.root, "--quiet")
		if l := line(t); !strings.Contains(l, "does not list references") {
			t.Error(l)
		}
	})
	t.Run("never computed", func(t *testing.T) {
		e := indexedUsageTree(t)
		setMeta(t, e, "usages_lang:powershell", "")
		if l := line(t); !strings.Contains(l, "never computed") {
			t.Error(l)
		}
	})
	t.Run("dynamic calls", func(t *testing.T) {
		e := indexedUsageTree(t)
		st, err := store.Open(e.dbPath)
		if err != nil {
			t.Fatal(err)
		}
		_, err = st.DB().Exec(`INSERT INTO edges(kind, dst_name, file_id, line, col, source, confidence) SELECT 'calls', '& $x.Alpha()', id, 1, 1, 'ast', 'dynamic' FROM files LIMIT 1`)
		st.Close()
		if err != nil {
			t.Fatal(err)
		}
		if l := line(t); !strings.Contains(l, "1 dynamic call(s) mention the name") {
			t.Error(l)
		}
	})
	t.Run("candidate calls", func(t *testing.T) {
		e := setupOpts(t, "", "refs,highlight")
		usageTree(t, e, map[string]string{"a.ps1": usageTreeA})
		mustOK(t, "index", e.root, "--quiet")
		if l := line(t); !strings.Contains(l, "call site(s) are candidates") {
			t.Error(l)
		}
	})
}

func setMeta(t *testing.T, e env, key, value string) {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetMeta(t.Context(), key, value); err != nil {
		t.Fatal(err)
	}
}

func TestUsagesCapAndBudgetCountWhatTheyLeaveOut(t *testing.T) {
	e := setupOpts(t, "", usageFakeOpts)
	var b strings.Builder
	b.WriteString("function Alpha {\n}\nfunction Beta {\n")
	for i := 0; i < 60; i++ {
		b.WriteString("  Gamma = Alpha\n")
	}
	b.WriteString("}\n")
	usageTree(t, e, map[string]string{"a.ps1": b.String()})
	mustOK(t, "index", e.root, "--quiet")
	got := mustOK(t, "usages", "Alpha", "--cap", "5")
	if !strings.Contains(got, "read (60)") || !strings.Contains(got, "+55 more read site(s)") || strings.Count(got, "    a.ps1:") != 5 {
		t.Errorf("--cap 5:\n%s", got)
	}
	got = mustOK(t, "usages", "Alpha", "--cap", "100", "--budget", "700")
	left := regexp.MustCompile(`\+(\d+) more read site\(s\)`).FindStringSubmatch(got)
	if left == nil || len(got) > 700+200 {
		t.Errorf("--budget 700 (%d chars):\n%s", len(got), got)
	}
	var shown int
	fmt.Sscanf(left[1], "%d", &shown)
	if want := 60 - strings.Count(got, "    a.ps1:"); shown != want {
		t.Errorf("+%d more, but %d of 60 are shown", shown, 60-want)
	}
	if !strings.Contains(got, "complete:") || !strings.Contains(got, "usages Alpha") {
		t.Errorf("the header and the completeness line must survive the budget:\n%s", got)
	}
	// JSON is never cut
	var j struct{ Total int }
	json.Unmarshal([]byte(mustOK(t, "usages", "Alpha", "--json")), &j)
	if j.Total != 60 {
		t.Errorf("json total %d", j.Total)
	}
}

func TestUsagesViaImplementationsOnlyWhenAsked(t *testing.T) {
	e := setupOpts(t, "", "refs,callhier,impl,typehier,highlight")
	relTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	// a call of Rect.Area at a site of its own, as a server answers a call through the interface
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB().Exec(`INSERT INTO edges(src_symbol_id, dst_symbol_id, kind, file_id, line, col, source, confidence, provenance)
		SELECT (SELECT id FROM symbols WHERE qualified_name='Total'), (SELECT id FROM symbols WHERE qualified_name='Rect.Area'), 'calls', (SELECT id FROM files LIMIT 1), 40, 3, 'lsp', 'exact', 'exact'`)
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	plain := mustOK(t, "usages", "Shape.Area")
	if !strings.Contains(plain, "note: 1 more site(s) use its 2 implementation(s); add --via-implementations to list them") || strings.Contains(plain, "via Rect.Area") {
		t.Errorf("without the flag:\n%s", plain)
	}
	with := mustOK(t, "usages", "Shape.Area", "--via-implementations")
	if !strings.Contains(with, "shape.ps1:41  in Total via Rect.Area") || !strings.Contains(with, "note: 1 site(s) come from its 2 implementation(s)") {
		t.Errorf("with the flag:\n%s", with)
	}
	var j struct {
		Via struct {
			Asked           bool `json:"asked"`
			Implementations int  `json:"implementations"`
			Sites           int  `json:"sites"`
		} `json:"via_implementations"`
	}
	json.Unmarshal([]byte(mustOK(t, "usages", "Shape.Area", "--json")), &j)
	if j.Via.Asked || j.Via.Implementations != 2 || j.Via.Sites != 1 {
		t.Errorf("json via %+v", j.Via)
	}
}

// What callers, callees, impact, path, map, graph (default kinds), stats and the
// call counts of status say is the same, byte for byte, with and without usages.
func TestUsagesDoNotChangeExistingAnswers(t *testing.T) {
	var before map[string]string
	var statsBefore string
	strip := func(s string) string {
		var keep []string
		for _, l := range strings.Split(s, "\n") {
			if !strings.HasPrefix(l, "usages:") && !strings.HasPrefix(l, "workspace:") && !strings.HasPrefix(l, "database:") && !strings.HasPrefix(l, "last index:") {
				keep = append(keep, l)
			}
		}
		return strings.Join(keep, "\n")
	}
	t.Run("without usages", func(t *testing.T) {
		e := setupOpts(t, "", "refs,callhier,impl,typehier,highlight")
		setUsagesConfig(t, e, false)
		relTree(t, e)
		mustOK(t, "index", e.root, "--quiet")
		before = callAnswers(t)
		statsBefore = mustOK(t, "stats")
		if strings.Contains(statsBefore, "usages:") {
			t.Fatalf("usages counted although off:\n%s", statsBefore)
		}
	})
	t.Run("with usages", func(t *testing.T) {
		e := setupOpts(t, "", "refs,callhier,impl,typehier,highlight")
		relTree(t, e)
		mustOK(t, "index", e.root, "--quiet")
		if out := mustOK(t, "stats"); !strings.Contains(out, "usages:") {
			t.Fatalf("no usages in the second index:\n%s", out)
		}
		after := callAnswers(t)
		for k, v := range before {
			if after[k] != v {
				t.Errorf("%s changed:\nbefore: %q\nafter:  %q", k, v, after[k])
			}
		}
		if got := strip(mustOK(t, "stats")); got != strip(statsBefore) {
			t.Errorf("stats changed beyond the usages line:\n%s\nwas\n%s", got, statsBefore)
		}
		var doc struct {
			Indexes []struct {
				Counts map[string]int64 `json:"counts"`
			} `json:"indexes"`
		}
		json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc)
		if len(doc.Indexes) != 1 || doc.Indexes[0].Counts["usages"] == 0 {
			t.Errorf("status counts %+v", doc.Indexes)
		}
	})
}

func TestGraphKindsAcceptUsesAndTheDefaultLeavesThemOut(t *testing.T) {
	indexedUsageTree(t)
	def := mustOK(t, "graph", "Alpha", "--dir", "in", "--depth", "1")
	if strings.Contains(def, "uses") || strings.Contains(def, "Other") {
		t.Errorf("default graph shows uses:\n%s", def)
	}
	got := mustOK(t, "graph", "Alpha", "--kinds", "uses", "--dir", "in", "--depth", "1")
	for _, want := range []string{"kinds=uses", "function Beta", "function Other", "uses x2 a.ps1:9", "uses x1 b.ps1:2"} {
		if !strings.Contains(got, want) {
			t.Errorf("graph --kinds uses:\n%s\nmissing %q", got, want)
		}
	}
	both := mustOK(t, "graph", "Alpha", "--kinds", "calls,uses", "--dir", "in", "--depth", "1")
	if !strings.Contains(both, "uses+calls") && !strings.Contains(both, "calls+uses") {
		t.Errorf("calls,uses:\n%s", both)
	}
	if code, _, errw := cli(t, "graph", "Alpha", "--kinds", "uses,uses"); code != 2 || !strings.Contains(errw, "usage") {
		t.Errorf("duplicate kind: %d %q", code, errw)
	}
}

func TestStatsCountUsagesApartAndConfigSetAcceptsTheSwitch(t *testing.T) {
	e := indexedUsageTree(t)
	stats := mustOK(t, "stats")
	if !strings.Contains(stats, "usages:      4 (") || !strings.Contains(stats, "read 2") || !strings.Contains(stats, "write 1") || !strings.Contains(stats, "type 1") {
		t.Errorf("stats:\n%s", stats)
	}
	if brief := mustOK(t, "stats", "--brief"); !strings.Contains(brief, "usages:     4 (") {
		t.Errorf("stats --brief:\n%s", brief)
	}
	mustOK(t, "config", "set", "index.usages=false")
	b, _ := os.ReadFile(e.cfgPath)
	if !strings.Contains(string(b), `"usages": false`) {
		t.Errorf("config file:\n%s", b)
	}
	if out := mustOK(t, "config", "--json"); !strings.Contains(out, `"index.usages"`) {
		t.Errorf("config --json lacks index.usages")
	}
}
