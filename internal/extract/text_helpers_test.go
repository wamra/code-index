package extract

import (
	"context"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/lsp"
)

func rng(l1, c1, l2, c2 int) lsp.Range {
	return lsp.Range{Start: lsp.Position{Line: l1, Character: c1}, End: lsp.Position{Line: l2, Character: c2}}
}

func TestByteIndexOfUTF16(t *testing.T) {
	// "é" is 2 bytes and 1 UTF-16 unit; "😀" is 4 bytes and 2 UTF-16 units.
	for _, tc := range []struct {
		line string
		col  int
		want int
	}{
		{"abc", 0, 0},
		{"abc", 2, 2},
		{"abc", 3, 3},
		{"abc", 9, 3}, // past the end: the length
		{"éa", 1, 2},
		{"😀a", 2, 4},
		{"😀a", 3, 5},
		{"", 0, 0},
	} {
		if got := byteIndexOfUTF16(tc.line, tc.col); got != tc.want {
			t.Errorf("byteIndexOfUTF16(%q, %d) = %d, want %d", tc.line, tc.col, got, tc.want)
		}
	}
}

func TestRangeText(t *testing.T) {
	lines := []string{"function Get-Widget ()", "  😀 name"}
	for _, tc := range []struct {
		name   string
		r      lsp.Range
		want   string
		wantOK bool
	}{
		{"a word", rng(0, 9, 0, 19), "Get-Widget", true},
		{"trimmed", rng(0, 8, 0, 20), "Get-Widget", true},
		{"after a surrogate pair", rng(1, 5, 1, 9), "name", true},
		{"two lines", rng(0, 0, 1, 2), "", false},
		{"line past the end", rng(2, 0, 2, 1), "", false},
		{"negative line", rng(-1, 0, -1, 1), "", false},
		{"end before start", rng(0, 5, 0, 2), "", false},
		{"empty", rng(0, 3, 0, 3), "", true},
	} {
		got, ok := rangeText(lines, tc.r)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("%s: rangeText = %q, %v; want %q, %v", tc.name, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestNormalizeNamesReplacesDisplayLabels(t *testing.T) {
	lines := []string{"function Get-Widget ()", "function Set Widget", "class Box {", "  function Open Box ()"}
	syms := []lsp.Symbol{
		// a display label whose selection is the identifier: replaced, label kept as detail
		{Name: "function Get-Widget ()", Range: rng(0, 0, 0, 22), SelectionRange: rng(0, 9, 0, 19)},
		// a label whose selection also holds a space: left alone
		{Name: "function Set Widget", Range: rng(1, 0, 1, 19), SelectionRange: rng(1, 9, 1, 19)},
		// a plain name: left alone; its child is normalized, and an existing detail is kept
		{Name: "Box", Range: rng(2, 0, 3, 22), SelectionRange: rng(2, 6, 2, 9), Children: []lsp.Symbol{
			{Name: "function Open Box ()", Detail: "kept", Range: rng(3, 2, 3, 22), SelectionRange: rng(3, 11, 3, 15)},
		}},
		// a label without a selection of its own: left alone
		{Name: "function Lone ()", Range: rng(0, 0, 0, 22), SelectionRange: rng(0, 0, 0, 22)},
		// a selection that is not on one line: left alone
		{Name: "function Wide ()", Range: rng(0, 0, 1, 5), SelectionRange: rng(0, 9, 1, 2)},
	}
	normalizeNames(syms, lines)
	type nd struct{ name, detail string }
	got := []nd{{syms[0].Name, syms[0].Detail}, {syms[1].Name, syms[1].Detail}, {syms[2].Name, syms[2].Detail},
		{syms[2].Children[0].Name, syms[2].Children[0].Detail}, {syms[3].Name, syms[3].Detail}, {syms[4].Name, syms[4].Detail}}
	want := []nd{{"Get-Widget", "function Get-Widget ()"}, {"function Set Widget", ""}, {"Box", ""},
		{"Open", "kept"}, {"function Lone ()", ""}, {"function Wide ()", ""}}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("symbol %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestIndexWord(t *testing.T) {
	for _, tc := range []struct {
		line, name string
		want       int
	}{
		{"function Get-Widget {", "Get-Widget", 9},
		{"Get-WidgetList; Get-Widget", "Get-Widget", 16}, // the whole word wins over the prefix of a longer one
		{"Get-WidgetList", "Get-Widget", 0},              // no whole word: the first occurrence
		{"my_name name", "name", 8},
		{"nothing here", "absent", -1},
		{"anything", "", 0},
		{"ab", "abc", -1},
	} {
		if got := indexWord(tc.line, tc.name); got != tc.want {
			t.Errorf("indexWord(%q, %q) = %d, want %d", tc.line, tc.name, got, tc.want)
		}
	}
}

func TestLocateNameFindsTheNameInTheFirstLine(t *testing.T) {
	lines := []string{"é function Get-Widget {", "}"}
	full := rng(0, 2, 1, 1)
	s := lspSym{Symbol: lsp.Symbol{Name: "Get-Widget", Range: full, SelectionRange: full}}
	locateName(&s, lines)
	if want := rng(0, 11, 0, 21); s.SelectionRange != want {
		t.Errorf("selection = %+v, want %+v (UTF-16 columns)", s.SelectionRange, want)
	}

	// a name that is not in the line, a selection the server gave, and a range past the text: unchanged
	absent := lspSym{Symbol: lsp.Symbol{Name: "Other", Range: full, SelectionRange: full}}
	locateName(&absent, lines)
	given := lspSym{Symbol: lsp.Symbol{Name: "Get-Widget", Range: full, SelectionRange: rng(0, 3, 0, 4)}}
	locateName(&given, lines)
	past := rng(5, 0, 6, 0)
	beyond := lspSym{Symbol: lsp.Symbol{Name: "Get-Widget", Range: past, SelectionRange: past}}
	locateName(&beyond, lines)
	if absent.SelectionRange != full || given.SelectionRange != rng(0, 3, 0, 4) || beyond.SelectionRange != past {
		t.Errorf("selections changed: %+v %+v %+v", absent.SelectionRange, given.SelectionRange, beyond.SelectionRange)
	}
}

func TestSortRecordsOrdersByPositionThenTarget(t *testing.T) {
	recs := []Record{
		{Line: 2, Col: 1, To: "b.ps1", Name: "B"},
		{Line: 1, Col: 9, To: "a.ps1", Name: "A"},
		{Line: 1, Col: 3, To: "z.ps1", Name: "Z"},
		{Line: 1, Col: 3, To: "a.ps1", Name: "B"},
		{Line: 1, Col: 3, To: "a.ps1", Name: "A"},
	}
	sortRecords(recs)
	var got []string
	for _, r := range recs {
		got = append(got, strings.Join([]string{string(rune('0' + r.Line)), string(rune('0' + r.Col)), r.To, r.Name}, " "))
	}
	want := []string{"1 3 a.ps1 A", "1 3 a.ps1 B", "1 3 z.ps1 Z", "1 9 a.ps1 A", "2 1 b.ps1 B"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestLangPartsAndFingerprint(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	good := config.NamedExtractor{Name: "tool", Extractor: config.Extractor{
		Type: config.ExtractorExec, Argv: []string{"tool", "--root", "{root}", "--files", "{listFile}"}, Version: "1.2.3",
	}}
	parts := LangParts(ctx, "fake", root, []config.NamedExtractor{good})
	if len(parts) != 1 {
		t.Fatalf("parts = %+v", parts)
	}
	p := parts[0]
	if p.Name != "tool" || p.Type != config.ExtractorExec || p.Version != "1.2.3" ||
		strings.Join(p.Argv, " ") != "tool --root "+root+" --files "+PlaceholderListFile {
		t.Errorf("part = %+v", p)
	}

	// an extractor that cannot be built, and one whose identity cannot be computed,
	// carry the error as their version, so the fingerprint matches no good one
	unbuildable := config.NamedExtractor{Name: "empty", Extractor: config.Extractor{Type: config.ExtractorExec}}
	noIdentity := config.NamedExtractor{Name: "lost", Extractor: config.Extractor{
		Type: config.ExtractorExec, Argv: []string{"tool", "{embedded:no-such-script}"},
	}}
	bad := LangParts(ctx, "fake", root, []config.NamedExtractor{unbuildable, noIdentity})
	if len(bad) != 2 {
		t.Fatalf("parts = %+v", bad)
	}
	for i, name := range []string{"empty", "lost"} {
		if bad[i].Name != name || bad[i].Type != config.ExtractorExec || !strings.HasPrefix(bad[i].Version, "fingerprint unavailable: ") || bad[i].Argv != nil {
			t.Errorf("part %d = %+v", i, bad[i])
		}
	}
	if bad[0].Version == bad[1].Version {
		t.Error("two different errors must give two different versions")
	}
	fps := map[string]bool{Fingerprint(parts): true, Fingerprint(bad[:1]): true, Fingerprint(bad[1:]): true, Fingerprint(nil): true}
	if len(fps) != 4 {
		t.Errorf("fingerprints collide: %v", fps)
	}
	if Fingerprint(parts) != Fingerprint(LangParts(ctx, "fake", root, []config.NamedExtractor{good})) {
		t.Error("the same configuration must give the same fingerprint")
	}
}
