package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// relTree replaces the fixture with an interface, two implementations, a subclass
// and a call through the interface:
//
//	Shape { Area, Name }   Rect implements Shape   Circle implements Shape   Square extends Rect
//	Total calls Area
const relTreeSrc = "interface Shape {\n  function Area {\n  }\n  function Name {\n  }\n}\nclass Rect implements Shape {\n  function Area {\n  }\n  function Name {\n  }\n}\nclass Circle implements Shape {\n  function Area {\n  }\n}\nclass Square extends Rect {\n}\nfunction Total {\n  Area\n}\n"

func relTree(t *testing.T, e env) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(e.root, "*"))
	for _, f := range files {
		os.RemoveAll(f)
	}
	if err := os.WriteFile(filepath.Join(e.root, "shape.ps1"), []byte(relTreeSrc), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The existing answers of callers, callees, impact and path, byte for byte, before and
// after the index holds type relations.
func callAnswers(t *testing.T) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, args := range [][]string{
		{"callers", "Shape.Area"}, {"callers", "Rect.Area"}, {"callees", "Total"}, {"impact", "Shape.Area"},
		{"impact", "Rect.Area", "--json"}, {"path", "Total", "Rect.Area"}, {"callers", "Shape.Name", "--json"},
		{"graph", "Total", "--kinds", "calls"}, {"graph", "Shape.Area", "--kinds", "calls", "--json"}, {"graph", "shape.ps1", "--level", "file"},
		{"map"},
	} {
		code, out, errw := cli(t, args...)
		got[strings.Join(args, " ")] = strings.Join([]string{string(rune('0' + code)), out, errw}, "|")
	}
	return got
}

func TestTypeRelationsDoNotChangeCallAnswers(t *testing.T) {
	var before map[string]string
	t.Run("without type relations", func(t *testing.T) {
		e := setupOpts(t, "", "refs,callhier")
		relTree(t, e)
		mustOK(t, "index", e.root, "--quiet")
		before = callAnswers(t)
		if !strings.Contains(before["callers Shape.Area"], "Total") {
			t.Fatalf("fixture has no call through the interface: %q", before["callers Shape.Area"])
		}
	})
	t.Run("with type relations", func(t *testing.T) {
		e := setupOpts(t, "", "refs,callhier,impl,typehier")
		relTree(t, e)
		mustOK(t, "index", e.root, "--quiet")
		if out := mustOK(t, "graph", "Shape", "--kinds", "implements"); !strings.Contains(out, "implements") {
			t.Fatalf("the second index has no type relations:\n%s", out)
		}
		after := callAnswers(t)
		for k, v := range before {
			if after[k] != v {
				t.Errorf("%s changed:\nbefore: %q\nafter:  %q", k, v, after[k])
			}
		}
	})
}

func TestGraphKindsFollowTypeRelations(t *testing.T) {
	e := setupOpts(t, "", "refs,callhier,impl,typehier")
	relTree(t, e)
	mustOK(t, "index", e.root, "--quiet")

	// subtypes of an interface method: the implementations, one hop in
	got := mustOK(t, "graph", "Shape.Area", "--kinds", "implements", "--dir", "in", "--depth", "1")
	for _, want := range []string{"kinds=implements", "function Rect.Area", "function Circle.Area", "implements shape.ps1:8 [exact exact]", "implements shape.ps1:14 [exact exact]"} {
		if !strings.Contains(got, want) {
			t.Errorf("graph --kinds implements:\n%s\nmissing %q", got, want)
		}
	}
	if strings.Contains(got, "Total") || strings.Contains(got, "calls") {
		t.Errorf("a call edge in an implements-only answer:\n%s", got)
	}

	// the type hierarchy: subtypes two hops in (Shape <- Rect <- Square), supertypes out
	got = mustOK(t, "graph", "Shape", "--kinds", "implements,extends", "--dir", "in", "--depth", "2")
	for _, want := range []string{"class Rect", "class Circle", "class Square", "implements shape.ps1:7", "extends shape.ps1:17"} {
		if !strings.Contains(got, want) {
			t.Errorf("subtypes of Shape:\n%s\nmissing %q", got, want)
		}
	}
	got = mustOK(t, "graph", "Square", "--kinds", "implements,extends", "--dir", "out", "--depth", "2")
	if !strings.Contains(got, "class Rect") || !strings.Contains(got, "interface Shape") {
		t.Errorf("supertypes of Square:\n%s", got)
	}

	// the default follows calls and type relations together: Total reaches Shape.Area by a call, and its implementations by implements
	got = mustOK(t, "graph", "Shape.Area", "--dir", "in", "--depth", "1")
	if !strings.Contains(got, "Total") || !strings.Contains(got, "Rect.Area") || !strings.Contains(got, "implements") || !strings.Contains(got, "x1 shape.ps1:20") {
		t.Errorf("default graph:\n%s", got)
	}
	if strings.Contains(got, "kinds=") {
		t.Errorf("the default kinds are not named in the header:\n%s", got)
	}

	// JSON: additive, the edge kinds are real and the schema stays
	var j struct {
		Schema string   `json:"schema"`
		Kinds  []string `json:"kinds"`
		Edges  []struct {
			Kinds []string `json:"kinds"`
			Sites int      `json:"sites"`
		} `json:"edges"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "graph", "Shape.Area", "--kinds", "implements", "--dir", "in", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	if j.Schema != "code-graph/1" || strings.Join(j.Kinds, ",") != "implements" || len(j.Edges) != 2 {
		t.Errorf("json %+v", j)
	}
	for _, ed := range j.Edges {
		if strings.Join(ed.Kinds, ",") != "implements" {
			t.Errorf("edge kinds %v", ed.Kinds)
		}
	}
}

func TestGraphKindsUsageAndEmptyAnswers(t *testing.T) {
	e := setupOpts(t, "", "refs,callhier")
	relTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	for _, args := range [][]string{
		{"graph", "Shape", "--kinds", "nope"},
		{"graph", "Shape", "--kinds", "calls,calls"},
		{"graph", "shape.ps1", "--level", "file", "--kinds", "nope"}, // file and package levels take calls, imports, implements, extends
		{"graph", "Total", "--tests", "--kinds", "calls"},
	} {
		if code, _, errw := cli(t, args...); code != 2 || !strings.Contains(errw, "usage") {
			t.Errorf("%v: %d %q", args, code, errw)
		}
	}
	// a server without the capabilities: the walk is empty and says why
	code, out, errw := cli(t, "graph", "Shape", "--kinds", "implements,extends")
	if code != 0 || out != "" || !strings.Contains(errw, "no type relations around Shape found") || !strings.Contains(errw, "no implements/extends edges") {
		t.Errorf("empty type relations: %d %q %q", code, out, errw)
	}
}

func TestStatsAndStatusCountTypeRelationsApart(t *testing.T) {
	e := setupOpts(t, "", "refs,callhier,impl,typehier")
	relTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	stats := mustOK(t, "stats")
	if !strings.Contains(stats, "type relations: 6") || !strings.Contains(stats, "implements 5") || !strings.Contains(stats, "extends 1") {
		t.Errorf("stats:\n%s", stats)
	}
	if strings.Contains(stats, "by kind:   calls") && strings.Contains(strings.Split(stats, "type relations")[0], "implements") {
		t.Errorf("type relations counted among the call edges:\n%s", stats)
	}
	if brief := mustOK(t, "stats", "--brief"); !strings.Contains(brief, "6 type relation(s)") {
		t.Errorf("stats --brief:\n%s", brief)
	}
	// status: the call-edge stage keeps its number, the relations are a stage of their own
	var doc struct {
		Indexes []struct {
			Counts map[string]int64 `json:"counts"`
			Stages []struct {
				ID    string `json:"id"`
				Total int64  `json:"total"`
			} `json:"stages"`
		} `json:"indexes"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc); err != nil || len(doc.Indexes) != 1 {
		t.Fatalf("status --json: %v %+v", err, doc)
	}
	ix := doc.Indexes[0]
	stage := map[string]int64{}
	for _, s := range ix.Stages {
		stage[s.ID] = s.Total
	}
	if ix.Counts["type_relations"] != 6 || stage["relations"] != 6 || stage["edges"] != ix.Counts["edges"] || ix.Counts["edges"] == 0 {
		t.Errorf("status counts %v stages %v", ix.Counts, stage)
	}
	if txt := mustOK(t, "status"); !strings.Contains(txt, "Type relations  ") && !strings.Contains(txt, "Type relations") {
		t.Errorf("status text:\n%s", txt)
	}
}

// A method that calls the interface method it implements is one pair with two kinds:
// the call sites are counted from the calls only, and the line names both kinds.
func TestGraphMixedPairCountsOnlyCallSites(t *testing.T) {
	e := setupOpts(t, "", "refs,callhier,impl,typehier")
	files, _ := filepath.Glob(filepath.Join(e.root, "*"))
	for _, f := range files {
		os.RemoveAll(f)
	}
	src := "interface Shape {\n  function Area {\n  }\n}\nclass Wrap implements Shape {\n  function Area {\n    Area\n    Area\n  }\n}\n"
	if err := os.WriteFile(filepath.Join(e.root, "wrap.ps1"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	mustOK(t, "index", e.root, "--quiet")
	got := mustOK(t, "graph", "wrap.ps1:6", "--dir", "out", "--depth", "1")
	if !strings.Contains(got, "calls+implements x2 wrap.ps1:7 [") {
		t.Errorf("mixed pair:\n%s", got)
	}
	var j struct {
		Edges []struct {
			Kinds []string `json:"kinds"`
			Sites int      `json:"sites"`
		} `json:"edges"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "graph", "wrap.ps1:6", "--dir", "out", "--depth", "1", "--json")), &j); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ed := range j.Edges {
		if strings.Join(ed.Kinds, "+") == "calls+implements" {
			found = true
			if ed.Sites != 2 {
				t.Errorf("sites = %d, want the 2 call sites", ed.Sites)
			}
		}
	}
	if !found {
		t.Errorf("no calls+implements edge: %+v", j.Edges)
	}
}
