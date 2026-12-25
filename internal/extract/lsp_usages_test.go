package extract

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// usageSrc: Alpha is called once (line 8), assigned from at line 9 (a read of Alpha
// that is not a call) and assigned to at line 10 (a write); Box is used as a type.
const usageSrc = `function Alpha {
}
class Box {
  function Open {
  }
}
function Beta {
  Alpha
  Gamma = Alpha
  Alpha = 2
  Box
}
`

// runUsages starts the fake with opts, runs Symbols and Edges over the files and returns
// the use records as "file:line:col usage target" lines, sorted, the session and all records.
func runUsages(t *testing.T, opts string, env Env, files map[string]string, ctx context.Context, edgeFiles ...string) (lines []string, s Session, recs map[string][]Record, reqs []string, err error) {
	t.Helper()
	root, p := writeTree(t, files)
	log := filepath.Join(t.TempDir(), "req.log")
	ex, e := New("fake", "fake", fakeEntry(opts+",reqlog="+log))
	if e != nil {
		t.Fatal(e)
	}
	env.Root = root
	s, e = ex.Start(context.Background(), env)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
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
	asked := paths
	if len(edgeFiles) > 0 {
		asked = nil
		for _, n := range edgeFiles {
			asked = append(asked, p[n])
		}
	}
	c := newCollector(t)
	err = s.Edges(ctx, asked, known, c.emit)
	for _, f := range asked {
		for _, r := range c.recs[f] {
			if r.T == TypeUse {
				lines = append(lines, fmt.Sprintf("%s:%d:%d %s %s", strings.TrimPrefix(r.File, root+string(filepath.Separator)), r.Line, r.Col, r.Usage, r.Name))
			}
		}
	}
	sort.Strings(lines)
	if b, e := os.ReadFile(log); e == nil {
		reqs = strings.Fields(string(b))
	}
	return lines, s, c.recs, reqs, err
}

func count(l []string, s string) int {
	n := 0
	for _, x := range l {
		if x == s {
			n++
		}
	}
	return n
}

func TestUsagesReferencesWithHighlightKinds(t *testing.T) {
	got, s, _, reqs, err := runUsages(t, "refs,callhier,callstrict,highlight", Env{Usages: true}, map[string]string{"a.ps1": usageSrc}, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"a.ps1:11:3 type Box",   // a class: type, no highlight asked
		"a.ps1:9:11 read Alpha", // not a call, highlight says read
		"a.ps1:10:3 write Alpha",
	}
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("uses\n got %q\nwant %q", got, want)
	}
	// the call at line 8 is a call record, never a use
	for _, l := range got {
		if strings.HasPrefix(l, "a.ps1:8:") {
			t.Errorf("call site stored as a use: %s", l)
		}
	}
	// documentHighlight: once per (symbol, file), none for the class
	if n := count(reqs, "textDocument/documentHighlight"); n != 1 {
		t.Errorf("highlight requests = %d, want 1 (Alpha in a.ps1): %v", n, reqs)
	}
	info := s.(UsageReporter).UsageResult()
	if info.State != UsageDone || info.Failed != 0 || info.Sites != 3 {
		t.Errorf("info %+v", info)
	}
}

func TestUsagesWithoutHighlightAreOther(t *testing.T) {
	got, s, _, reqs, err := runUsages(t, "refs,callhier,callstrict", Env{Usages: true}, map[string]string{"a.ps1": usageSrc}, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := "a.ps1:10:3 other Alpha\na.ps1:11:3 type Box\na.ps1:9:11 other Alpha"
	if strings.Join(got, "\n") != want {
		t.Errorf("uses\n got %q\nwant %q", got, want)
	}
	if count(reqs, "textDocument/documentHighlight") != 0 {
		t.Errorf("highlight asked of a server that does not advertise it: %v", reqs)
	}
	if st := s.(UsageReporter).UsageResult().State; st != UsageDone {
		t.Errorf("state %q", st)
	}
}

func TestUsagesHighlightFailureKeepsTheSitesAsOther(t *testing.T) {
	got, s, recs, _, err := runUsages(t, "refs,callhier,callstrict,highlightfail", Env{Usages: true}, map[string]string{"a.ps1": usageSrc}, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !strings.Contains(strings.Join(got, " "), "other Alpha") {
		t.Errorf("uses %q", got)
	}
	info := s.(UsageReporter).UsageResult()
	if info.Failed != 1 || info.State != UsageDone {
		t.Errorf("info %+v", info)
	}
	var errRec bool
	for _, rs := range recs {
		for _, r := range rs {
			errRec = errRec || (r.T == TypeError && strings.Contains(r.Message, "usage request(s) failed"))
		}
	}
	if !errRec {
		t.Error("no error record for the failed usage request")
	}
}

// With references only, every reference of a function is also a call candidate: the
// call records say it all and no use is written for them.
func TestUsagesSkipSitesThatAreCallRecords(t *testing.T) {
	got, _, recs, _, err := runUsages(t, "refs", Env{Usages: true}, map[string]string{"a.ps1": usageSrc}, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "\n") != "a.ps1:11:3 type Box" { // Box is a class: not a call target, so its reference stays a use
		t.Errorf("uses %q", got)
	}
	calls := 0
	for _, rs := range recs {
		for _, r := range rs {
			if r.T == TypeCall && r.Name == "Alpha" {
				calls++
			}
		}
	}
	if calls != 3 {
		t.Errorf("call records for Alpha = %d, want 3", calls)
	}
}

func TestUsagesOffAndNoReferencesCapability(t *testing.T) {
	got, s, _, reqs, err := runUsages(t, "refs,callhier,highlight", Env{}, map[string]string{"a.ps1": usageSrc}, context.Background())
	if err != nil || len(got) != 0 || s.(UsageReporter).UsageResult().State != "" {
		t.Errorf("stage ran although not asked for: %q %+v %v", got, s.(UsageReporter).UsageResult(), err)
	}
	if count(reqs, "textDocument/references") != 0 {
		t.Errorf("references asked: %v", reqs)
	}
	got, s, _, reqs, err = runUsages(t, "callhier,highlight", Env{Usages: true}, map[string]string{"a.ps1": usageSrc}, context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("%q %v", got, err)
	}
	if st := s.(UsageReporter).UsageResult().State; st != UsageNone {
		t.Errorf("state %q, want none", st)
	}
	if count(reqs, "textDocument/references") != 0 {
		t.Errorf("references asked of a server that does not advertise them: %v", reqs)
	}
}

func TestUsagesDropSitesOutsideRequestedFiles(t *testing.T) {
	files := map[string]string{"a.ps1": usageSrc, "b.ps1": "function Other {\n  Gamma = Alpha\n}\n"}
	got, _, _, _, err := runUsages(t, "refs,callhier,callstrict,highlight", Env{Usages: true}, files, context.Background(), "a.ps1")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range got {
		if strings.HasPrefix(l, "b.ps1") {
			t.Errorf("site in a file that was not requested: %s", l)
		}
	}
	got, _, _, _, err = runUsages(t, "refs,callhier,callstrict,highlight", Env{Usages: true}, files, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(got, "\n"), "b.ps1:2:11 read Alpha") {
		t.Errorf("cross-file use missing: %q", got)
	}
}

// A reference that sits on the name of an indexed symbol is a declaration (an
// implementation of an interface method, a redeclaration): never a use.
func TestUsagesSkipDeclarationsOfOtherSymbols(t *testing.T) {
	files := map[string]string{"a.ps1": "function Alpha {\n}\nclass Box {\n  function Alpha {\n  }\n}\n"}
	got, _, _, _, err := runUsages(t, "refs,highlight", Env{Usages: true}, files, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("declaration reported as use: %q", got)
	}
}

func TestUsagesStageCutByItsBudgetKeepsTheRest(t *testing.T) {
	src := "function A {\n}\nfunction B {\n}\nfunction C {\n}\nfunction D {\n}\nfunction E {\n}\nfunction Z {\n  Gamma = A\n  Gamma = B\n  Gamma = C\n  Gamma = D\n  Gamma = E\n}\n"
	start := time.Now()
	got, s, _, _, err := runUsages(t, "refs,callhier,callstrict,highlight,refdelay=120", Env{Usages: true, UsageBudget: 300 * time.Millisecond}, map[string]string{"a.ps1": src}, context.Background())
	if err != nil {
		t.Fatalf("a cut stage is not an error: %v", err)
	}
	info := s.(UsageReporter).UsageResult()
	if info.State != UsageCut || info.Reached >= info.Targets || info.Reached == 0 {
		t.Errorf("info %+v, want a cut stage that reached some symbols", info)
	}
	if len(got) == 0 || len(got) >= 5 {
		t.Errorf("uses %q: want the ones of the symbols reached", got)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
}

func TestUsagesStageIsBoundedByHalfTheContextDeadline(t *testing.T) {
	src := "function A {\n}\nfunction B {\n}\nfunction C {\n}\nfunction D {\n}\nfunction Z {\n  Gamma = A\n}\n"
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// the references of the call phase use refs too: keep the delay out of it with callhier
	_, s, _, _, err := runUsages(t, "refs,callhier,highlight,refdelay=400", Env{Usages: true}, map[string]string{"a.ps1": src}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st := s.(UsageReporter).UsageResult().State; st != UsageCut {
		t.Errorf("state %q, want cut (5 symbols x 400 ms > half of 2 s)", st)
	}
	if ctx.Err() != nil {
		t.Error("the run's own context was used up")
	}
}

func TestUsagesCancelledContextIsReturned(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, _, _, err := runUsages(t, "refs,callhier,highlight", Env{Usages: true}, map[string]string{"a.ps1": usageSrc}, ctx)
	if err == nil {
		t.Error("a cancelled context must end Edges with an error")
	}
}

// A reference on the name of an indexed symbol with the target's name and kind is the
// declaration of an implementation (a server lists those among the references of an
// interface method); with another kind it is a use (an embedded field Base refers to
// the type Base).
func TestUsagesDeclarationFilterIsByNameAndKind(t *testing.T) {
	known := []Record{
		{T: TypeSymbol, File: "/w/a.go", Name: "Base", Kind: "struct", Line: 1, Col: 6, SelLine: 1, SelCol: 6},
		{T: TypeSymbol, File: "/w/a.go", Name: "Area", Kind: "method", Line: 2, Col: 2, SelLine: 2, SelCol: 2},
		{T: TypeSymbol, File: "/w/a.go", Name: "Rect", Kind: "struct", Line: 5, Col: 6, SelLine: 5, SelCol: 6},
		{T: TypeSymbol, File: "/w/a.go", Name: "Base", Kind: "field", Line: 6, Col: 2, SelLine: 6, SelCol: 2},
		{T: TypeSymbol, File: "/w/a.go", Name: "Area", Kind: "method", Line: 8, Col: 14, SelLine: 8, SelCol: 14},
	}
	_, byFile, decl := usageTargets(known)
	ur := &usageRun{decl: decl}
	by := map[string]*usageTarget{}
	for _, t := range byFile["/w/a.go"] {
		by[t.name+"/"+t.kind] = t
	}
	embedded := siteKey{"/w/a.go", 5, 1} // the field Base of Rect: zero-based position of the name
	if ur.isDeclarationOf(embedded, by["Base/struct"]) {
		t.Error("the embedded field Base was dropped as a declaration of the struct Base")
	}
	impl := siteKey{"/w/a.go", 7, 13} // another method Area
	if !ur.isDeclarationOf(impl, by["Area/method"]) {
		t.Error("an implementing method Area was kept as a use of the interface method")
	}
}
