package main

import (
	"reflect"
	"strings"
	"testing"
)

func outcome(bytes, calls int, millis float64, sc Score) *Outcome {
	return &Outcome{Bytes: bytes, EstTok: EstTokens(bytes), Calls: calls, Millis: millis, Score: sc}
}

// givenResults is a small run with known numbers: two definition questions,
// one callers question and one concept question.
func givenResults() []Result {
	found := Score{Expected: 1, Found: 1, Recall: 1, Cited: 1, Relevant: 1, Precision: 1}

	d1 := Result{Question: Question{ID: "d1", Kind: "definition", Symbol: "Alpha"}, Expected: []Item{{File: "a.go"}}}
	d1.Grep = outcome(400, 4, 8, Score{Expected: 1, Found: 1, Recall: 1, Cited: 4, Relevant: 1, Precision: 0.25})
	d1.Grep.GrepOnly = outcome(100, 1, 6, d1.Grep.Score)
	d1.Index = outcome(30, 1, 20, found)
	d1.Index.WithReads = outcome(130, 2, 21, found)

	d2 := Result{Question: Question{ID: "d2", Kind: "definition", Symbol: "Beta"}, Expected: []Item{{File: "a.go"}, {File: "b.go"}}}
	d2.Grep = outcome(200, 2, 4, Score{Expected: 2, Found: 1, Recall: 0.5, Cited: 2, Relevant: 1, Precision: 0.5})
	d2.Grep.GrepOnly = outcome(60, 1, 3, Score{Expected: 2, Cited: 2})
	d2.Index = outcome(500, 1, 30, Score{Expected: 2}) // found nothing, cited nothing

	c1 := Result{Question: Question{ID: "c1", Kind: "callers", Symbol: "Gamma"}, Expected: []Item{{File: "m.go", Start: 4, End: 4}}}
	c1.Grep = outcome(300, 3, 5, Score{Expected: 1, Found: 1, Recall: 1, Cited: 3, Relevant: 1, Precision: 1.0 / 3})
	c1.Grep.GrepOnly = outcome(90, 1, 2, c1.Grep.Score)
	c1.Index = outcome(40, 2, 40, Score{Expected: 1, Found: 1, Recall: 1, Cited: 2, Relevant: 1, Precision: 0.5})

	k1 := Result{Question: Question{ID: "k1", Kind: "concept", Query: "how does a|b decide which of the two candidates wins the tie"}, Expected: []Item{{File: "a.go"}}}
	k1.Grep = outcome(80, 2, 1, found)
	k1.Grep.GrepOnly = outcome(20, 1, 1, found)
	k1.Index = outcome(80, 1, 9, found)
	k1.Index.WithReads = outcome(120, 2, 9, found)
	return []Result{d1, d2, c1, k1}
}

func TestAggregate(t *testing.T) {
	kinds := Aggregate(givenResults())
	var got []string
	for _, k := range kindOrder {
		if kinds[k] != nil {
			got = append(got, k)
		}
	}
	// no impact question was asked: the kind has no row
	if want := []string{"definition", "callers", "concept", "all"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}
	def := kinds["definition"]
	// medians of two are the lower value; precision averages only the questions that cited something
	if want := (KindAgg{Questions: 2, MedianBytes: 200, TotalBytes: 600, MedianTokens: 50, TotalTokens: 150, MedianCalls: 2, TotalCalls: 6,
		MedianMillis: 4, MeanRecall: 0.75, MeanPrec: 0.375, PrecN: 2, Found: 2, Expected: 3}); def.Grep != want {
		t.Errorf("definition grep\n got %+v\nwant %+v", def.Grep, want)
	}
	if want := (KindAgg{Questions: 2, MedianBytes: 60, TotalBytes: 160, MedianTokens: 15, TotalTokens: 40, MedianCalls: 1, TotalCalls: 2,
		MedianMillis: 3, MeanRecall: 0.5, MeanPrec: 0.125, PrecN: 2, Found: 1, Expected: 3, Empty: 1}); def.GrepOnly != want {
		t.Errorf("definition grep-only\n got %+v\nwant %+v", def.GrepOnly, want)
	}
	if want := (KindAgg{Questions: 2, MedianBytes: 30, TotalBytes: 530, MedianTokens: 8, TotalTokens: 133, MedianCalls: 1, TotalCalls: 2,
		MedianMillis: 20, MeanRecall: 0.5, MeanPrec: 1, PrecN: 1, Found: 1, Expected: 3, Empty: 1}); def.Index != want {
		t.Errorf("definition index\n got %+v\nwant %+v", def.Index, want)
	}
	// the run with reads where there is one, the plain index run where there is none
	if def.IndexReads.TotalBytes != 630 || def.IndexReads.MedianBytes != 130 || def.IndexReads.TotalCalls != 3 {
		t.Errorf("definition index+reads = %+v", def.IndexReads)
	}
	if def.IndexSmaller != 1 || def.IndexSmallerGO != 1 || def.IndexRecallGE != 1 || def.GrepRecallGT != 1 {
		t.Errorf("definition head to head = %d %d %d %d, want 1 1 1 1", def.IndexSmaller, def.IndexSmallerGO, def.IndexRecallGE, def.GrepRecallGT)
	}
	// equal bytes are not "smaller"
	if c := kinds["concept"]; c.IndexSmaller != 0 || c.IndexSmallerGO != 0 || c.IndexRecallGE != 1 || c.GrepRecallGT != 0 {
		t.Errorf("concept head to head = %+v", c)
	}
	all := kinds["all"]
	if all.Grep.Questions != 4 || all.Grep.TotalBytes != 980 || all.Grep.MedianBytes != 200 || all.Index.TotalBytes != 650 ||
		all.IndexSmaller != 2 || all.IndexSmallerGO != 2 || all.IndexRecallGE != 3 || all.GrepRecallGT != 1 {
		t.Errorf("all = %+v", all)
	}
	if len(Aggregate(nil)) != 0 {
		t.Error("no results must give no kinds")
	}
}

func givenReport() *Report {
	rs := givenResults()
	return &Report{
		Date: "2026-01-02", Repo: "/r", Binary: "/bin/ci", Version: "v1", GrepTool: "grep", GrepVer: "grep 3.1",
		GOOS: "linux", GOARCH: "amd64", NumCPU: 8, ReadMode: "window", TopK: 3, Before: 10, After: 39, Repeat: 3,
		IndexLine: "indexed 3 files", IndexSecs: 1.52, Doctor: []string{"ok language go"},
		Results: rs, Kinds: Aggregate(rs),
	}
}

func thenHasLines(t *testing.T, out string, lines ...string) {
	t.Helper()
	have := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		have[l] = true
	}
	for _, l := range lines {
		if !have[l] {
			t.Errorf("missing line %q in\n%s", l, out)
		}
	}
}

func TestWriteText(t *testing.T) {
	var b strings.Builder
	WriteText(&b, givenReport())
	out := b.String()
	thenHasLines(t, out,
		"date 2026-01-02, linux/amd64, 8 CPUs",
		"binary /bin/ci (v1)",
		"grep tool grep (grep 3.1); read mode window, top-K 3, window 10 above, the anchor line, 39 below",
		"repo /r",
		"index: indexed 3 files [1.5s]",
		"doctor: ok language go",
		"tokens are estimated as bytes/4 (rounded up); times are the median of 3 runs",
		"definition n=2",
		"  grep       bytes    200 (total     600)  tokens    50 (total    150)  calls 2 (total   6)  ms     4.0  recall  75%  precision 38% (2/2)",
		"  index      bytes     30 (total     530)  tokens     8 (total    133)  calls 1 (total   2)  ms    20.0  recall  50%  precision 100% (1/2)",
		"d2   definition Beta                           |     2     200    50%   50% |      60     0% |     1     500     0%   n/a |     500     0%",
		"k1   concept    how does a|b decide which of … |     2      80   100%  100% |      20   100% |     1      80   100%  100% |     120   100%",
	)
	if strings.Contains(out, "impact") {
		t.Errorf("a kind without questions has a row:\n%s", out)
	}
	// the kinds come in their fixed order
	if d, c, a := strings.Index(out, "definition n=2"), strings.Index(out, "callers    n=1"), strings.Index(out, "all        n=4"); !(d >= 0 && d < c && c < a) {
		t.Errorf("kind order: definition at %d, callers at %d, all at %d", d, c, a)
	}

	// a run on an existing index has no index line
	r := givenReport()
	r.IndexLine = ""
	b.Reset()
	WriteText(&b, r)
	if strings.Contains(b.String(), "index: ") {
		t.Error("an index line was printed for a run that built no index")
	}
}

func TestWriteMarkdown(t *testing.T) {
	var b strings.Builder
	WriteMarkdown(&b, givenReport())
	out := b.String()
	if !strings.HasPrefix(out, "```text\ndate 2026-01-02, linux/amd64, 8 CPUs\n") {
		t.Errorf("the header is not a text block:\n%s", out[:80])
	}
	thenHasLines(t, out,
		"### Results per kind", "### Head to head, per kind", "### Results per question",
		"| definition | 2 | grep + reads | 200 | 600 | 50 | 150 | 2 | 6 | 4 | 75% | 38% (2/2) |",
		"| definition | 2 | grep output only | 60 | 160 | 15 | 40 | 1 | 2 | 3 | 50% | 12% (2/2) |",
		"| definition | 2 | index | 30 | 530 | 8 | 133 | 1 | 2 | 20 | 50% | 100% (1/2) |",
		"| definition | 2 | index + reads | 130 | 630 | 33 | 158 | 1 | 3 | 21 | 50% | 100% (1/2) |",
		"| definition | 2 | 1 | 1 | 1 | 1 | 2 / 1 / 3 | 0 / 1 |",
		"| all | 4 | 2 | 2 | 3 | 1 | 4 / 3 / 5 | 0 / 1 |",
		"| d2 | definition | Beta | 2 | 2 | 200 | 50% | 50% | 60 | 0% | 1 | 500 | 0% | n/a | 500 | 0% |",
		`| k1 | concept | how does a\|b decide which of the two candidates… | 1 | 2 | 80 | 100% | 100% | 20 | 100% | 1 | 80 | 100% | 100% | 120 | 100% |`,
	)
}

func TestReportLabels(t *testing.T) {
	if got := short("abcdef", 6); got != "abcdef" {
		t.Errorf("short at the limit = %q", got)
	}
	if got := short("abcdefg", 6); got != "abcde…" {
		t.Errorf("short past the limit = %q", got)
	}
	if kindPrec(KindAgg{Questions: 3}) != "n/a" || precStr(&Outcome{}) != "n/a" {
		t.Error("precision without any cited location must be n/a")
	}
	if mean(nil) != 0 || mean([]float64{1, 2, 6}) != 3 {
		t.Error("mean")
	}
}
