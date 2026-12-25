package extract

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const relSrc = `interface Shape {
  function Area {
  }
  function Name {
  }
}
class Rect implements Shape {
  function Area {
  }
  function Name {
  }
}
class Circle implements Shape {
  function Area {
  }
}
class Square extends Rect {
}
`

// relRecords runs Symbols then Edges on the fixture and returns the type
// relation records as "type src -> dst reason" lines, sorted.
func relRecords(t *testing.T, opts string, files map[string]string) (lines []string, all map[string][]Record, reqs []string) {
	t.Helper()
	root, p := writeTree(t, files)
	log := filepath.Join(t.TempDir(), "req.log")
	s := startFake(t, opts+",reqlog="+log, root, nil)
	var names []string
	for n := range p {
		names = append(names, n)
	}
	sort.Strings(names)
	var paths []string
	for _, n := range names {
		paths = append(paths, p[n])
	}
	sc := symbolsOf(t, s, paths...)
	var known []Record
	for _, f := range paths {
		known = append(known, sc.recs[f]...)
	}
	c := newCollector(t)
	if err := s.Edges(context.Background(), paths, known, c.emit); err != nil {
		t.Fatal(err)
	}
	at := func(file string, line, col int) string {
		for _, r := range sc.recs[file] {
			if r.SelLine == line && r.SelCol == col {
				return r.Name
			}
		}
		return "?"
	}
	for _, f := range paths {
		for _, r := range c.recs[f] {
			if r.T == TypeImplements || r.T == TypeExtends {
				qual := func(file string, line, col int) string {
					for _, s := range sc.recs[file] {
						if s.SelLine == line && s.SelCol == col {
							if s.Parent != nil {
								return sc.recs[file][*s.Parent].Name + "." + s.Name
							}
							return s.Name
						}
					}
					return "?"
				}
				_ = at
				lines = append(lines, r.T+" "+qual(r.File, r.Line, r.Col)+" -> "+qual(r.To, r.ToLine, r.ToCol)+" "+r.Reason+" "+r.Resolution)
			}
		}
	}
	sort.Strings(lines)
	if b, err := os.ReadFile(log); err == nil {
		reqs = strings.Fields(string(b))
	}
	return lines, c.recs, reqs
}

func TestLSPTypeRelationsImplementationMethodAndType(t *testing.T) {
	got, _, _ := relRecords(t, "refs,impl,typehier", map[string]string{"a.ps1": relSrc})
	var impl []string
	for _, l := range got {
		if strings.HasPrefix(l, "implements") {
			impl = append(impl, l)
		}
	}
	got = impl
	want := []string{
		"implements Circle -> Shape implementation exact",
		"implements Circle.Area -> Shape.Area implementation exact",
		"implements Rect -> Shape implementation exact",
		"implements Rect.Area -> Shape.Area implementation exact",
		"implements Rect.Name -> Shape.Name implementation exact",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("records\n got %q\nwant %q", got, want)
	}
}

func TestLSPTypeRelationsTypeHierarchyAddsExtendsAndSkipsImplementedPairs(t *testing.T) {
	got, _, _ := relRecords(t, "refs,impl,typehier", map[string]string{"a.ps1": relSrc})
	want := []string{
		"extends Square -> Rect type-hierarchy exact",
		"implements Circle -> Shape implementation exact",
		"implements Circle.Area -> Shape.Area implementation exact",
		"implements Rect -> Shape implementation exact",
		"implements Rect.Area -> Shape.Area implementation exact",
		"implements Rect.Name -> Shape.Name implementation exact",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("records\n got %q\nwant %q", got, want)
	}
}

func TestLSPTypeRelationsTypeHierarchyAloneGivesExtendsForEverySupertype(t *testing.T) {
	got, _, reqs := relRecords(t, "refs,typehier", map[string]string{"a.ps1": relSrc})
	want := []string{
		"extends Circle -> Shape type-hierarchy exact",
		"extends Rect -> Shape type-hierarchy exact",
		"extends Square -> Rect type-hierarchy exact",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("records\n got %q\nwant %q", got, want)
	}
	for _, r := range reqs {
		if r == "textDocument/implementation" {
			t.Errorf("implementation asked of a server that did not advertise it: %v", reqs)
		}
	}
}

func TestLSPTypeRelationsImplementationOnlyReadsClassesAsSubclasses(t *testing.T) {
	// no typeHierarchyProvider: the implementations of a class are its subclasses
	got, _, _ := relRecords(t, "refs,impl", map[string]string{"a.ps1": relSrc})
	want := []string{
		"extends Square -> Rect implementation exact",
		"implements Circle -> Shape implementation exact",
		"implements Circle.Area -> Shape.Area implementation exact",
		"implements Rect -> Shape implementation exact",
		"implements Rect.Area -> Shape.Area implementation exact",
		"implements Rect.Name -> Shape.Name implementation exact",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("records\n got %q\nwant %q", got, want)
	}
}

func TestLSPTypeRelationsServerWithoutProvidersIsNeverAsked(t *testing.T) {
	got, recs, reqs := relRecords(t, "refs", map[string]string{"a.ps1": relSrc})
	if len(got) != 0 {
		t.Errorf("records without a provider: %q", got)
	}
	for _, r := range reqs {
		if strings.Contains(r, "mplementation") || strings.Contains(r, "ypeHierarchy") {
			t.Errorf("request %s sent to a server that advertises neither provider (all: %v)", r, reqs)
		}
	}
	for f, rs := range recs {
		for _, r := range rs {
			if r.T == TypeError {
				t.Errorf("error record in %s: %+v", f, r)
			}
		}
	}
}

func TestLSPTypeRelationsDropFilesThatWereNotRequested(t *testing.T) {
	root, p := writeTree(t, map[string]string{"a.ps1": relSrc[:strings.Index(relSrc, "class Rect")], "b.ps1": relSrc[strings.Index(relSrc, "class Rect"):]})
	s := startFake(t, "refs,impl", root, nil)
	sc := symbolsOf(t, s, p["a.ps1"], p["b.ps1"])
	known := append(append([]Record{}, sc.recs[p["a.ps1"]]...), sc.recs[p["b.ps1"]]...)
	c := newCollector(t)
	// only the interface's file is requested: the implementations live in b.ps1
	if err := s.Edges(context.Background(), []string{p["a.ps1"]}, known, c.emit); err != nil {
		t.Fatal(err)
	}
	for _, r := range c.recs[p["a.ps1"]] {
		if r.T == TypeImplements || r.T == TypeExtends {
			t.Errorf("record for a file that was not requested: %+v", r)
		}
	}
	if _, ok := c.recs[p["b.ps1"]]; ok {
		t.Errorf("b.ps1 was emitted")
	}
}

func TestLSPTypeRelationsFailingRequestsAreCountedAndReported(t *testing.T) {
	var logged []string
	root, p := writeTree(t, map[string]string{"a.ps1": relSrc})
	s := startFake(t, "refs,implfail", root, func(f string, a ...any) { logged = append(logged, f) })
	sc := symbolsOf(t, s, p["a.ps1"])
	c := newCollector(t)
	if err := s.Edges(context.Background(), []string{p["a.ps1"]}, sc.recs[p["a.ps1"]], c.emit); err != nil {
		t.Fatalf("a failing request must not fail the phase: %v", err)
	}
	var msg string
	for _, r := range c.recs[p["a.ps1"]] {
		if r.T == TypeError && strings.Contains(r.Message, "type-relation") {
			msg = r.Message
		}
	}
	if msg == "" {
		t.Errorf("no error record for the failed requests: %+v", c.recs[p["a.ps1"]])
	}
}
