package main

import (
	"math"
	"testing"
)

func TestParseItem(t *testing.T) {
	cases := []struct {
		in   string
		want Item
		bad  bool
	}{
		{in: "a/b.go", want: Item{File: "a/b.go"}},
		{in: "a/b.go:10", want: Item{File: "a/b.go", Start: 10, End: 10}},
		{in: "a/b.go:10-20", want: Item{File: "a/b.go", Start: 10, End: 20}},
		{in: " a/b.go:3-3 ", want: Item{File: "a/b.go", Start: 3, End: 3}},
		{in: "a/b:c.go", want: Item{File: "a/b:c.go"}},
		{in: "a/b.go:20-10", bad: true},
		{in: "a/b.go:0-4", bad: true},
		{in: "", bad: true},
	}
	for _, c := range cases {
		got, err := ParseItem(c.in)
		if c.bad {
			if err == nil {
				t.Errorf("ParseItem(%q) = %v, want an error", c.in, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("ParseItem(%q) = %v, %v; want %v", c.in, got, err, c.want)
		}
	}
}

func TestItemString(t *testing.T) {
	for in, want := range map[string]string{"a.go": "a.go", "a.go:5": "a.go:5", "a.go:5-9": "a.go:5-9"} {
		it, _ := ParseItem(in)
		if it.String() != want {
			t.Errorf("%q round trip = %q", in, it.String())
		}
	}
}

func TestMatchesLineRanges(t *testing.T) {
	it := Item{File: "f.go", Start: 10, End: 20}
	cases := []struct {
		iv   Interval
		want bool
	}{
		{Interval{"f.go", 10, 10}, true},  // first line
		{Interval{"f.go", 20, 20}, true},  // last line
		{Interval{"f.go", 15, 15}, true},  // inside
		{Interval{"f.go", 9, 9}, false},   // just before
		{Interval{"f.go", 21, 21}, false}, // just after
		{Interval{"f.go", 1, 10}, true},   // window ending on the first line
		{Interval{"f.go", 20, 70}, true},  // window starting on the last line
		{Interval{"f.go", 1, 100}, true},  // window containing the range
		{Interval{"f.go", 1, 9}, false},   // window ending before it
		{Interval{"g.go", 15, 15}, false}, // other file
		{Interval{"f.go.bak", 15, 15}, false},
	}
	for _, c := range cases {
		if got := it.Matches(c.iv); got != c.want {
			t.Errorf("%v matches %v = %v, want %v", it, c.iv, got, c.want)
		}
	}
	whole := Item{File: "f.go"}
	if !whole.Matches(Interval{"f.go", 999, 999}) || whole.Matches(Interval{"g.go", 1, 1}) {
		t.Error("a whole-file item matches any interval of its file and no other")
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestScoreAnswer(t *testing.T) {
	exp := []Item{{File: "a.go", Start: 1, End: 10}, {File: "b.go", Start: 5, End: 8}, {File: "c.go"}}
	cited := []Interval{
		{"a.go", 3, 3},   // relevant, finds item 1
		{"a.go", 3, 3},   // duplicate, counted once
		{"a.go", 50, 50}, // irrelevant
		{"d.go", 1, 1},   // irrelevant
	}
	s := ScoreAnswer(exp, cited, nil)
	if s.Expected != 3 || s.Found != 1 || s.Cited != 3 || s.Relevant != 1 {
		t.Fatalf("score = %+v", s)
	}
	if !near(s.Recall, 1.0/3) || !near(s.Precision, 1.0/3) {
		t.Errorf("recall %v precision %v, want one third each", s.Recall, s.Precision)
	}
	// a read window finds items (recall) but is not a cited location (precision)
	s = ScoreAnswer(exp, cited, []Interval{{"b.go", 1, 50}, {"c.go", 1, 5}})
	if s.Found != 3 || !near(s.Recall, 1) || s.Cited != 3 || s.Relevant != 1 {
		t.Errorf("with reads: %+v", s)
	}
	// nothing cited: precision is zero and Cited tells the report to print n/a
	s = ScoreAnswer(exp, nil, nil)
	if s.Cited != 0 || s.Found != 0 || s.Precision != 0 || s.Recall != 0 {
		t.Errorf("empty answer: %+v", s)
	}
	// an empty truth never divides by zero
	s = ScoreAnswer(nil, cited, nil)
	if s.Recall != 0 || s.Expected != 0 {
		t.Errorf("empty truth: %+v", s)
	}
}

func TestParseGrep(t *testing.T) {
	out := "./internal/x/y.go:12:func Foo() {\ncmd/z.go:7:  // see a.go:99: here\nplain text\nC:\\skip\n"
	hits := ParseGrep(out)
	if len(hits) != 2 {
		t.Fatalf("hits = %v", hits)
	}
	if hits[0] != (GrepHit{"internal/x/y.go", 12, "func Foo() {"}) {
		t.Errorf("hit 0 = %+v", hits[0])
	}
	if hits[1].File != "cmd/z.go" || hits[1].Line != 7 {
		t.Errorf("hit 1 = %+v (a path:line inside the text must not be taken)", hits[1])
	}
}

func TestExtractLocations(t *testing.T) {
	files := map[string]bool{"internal/a.go": true, "cmd/b.go": true}
	exists := func(p string) bool { return files[p] }
	out := "function X  internal/a.go:12\n  file:      internal/a.go:12-40 (go)\nd1  cmd/b.go:7  caller -> X  [lsp exact]\nmissing/c.go:3  nope\nv1.2.3 not a path:4\nbackslash cmd\\b.go:9\n"
	got := ExtractLocations(out, exists)
	want := []Interval{{"internal/a.go", 12, 12}, {"internal/a.go", 12, 40}, {"cmd/b.go", 7, 7}, {"cmd/b.go", 9, 9}}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("location %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestEstTokensAndMedian(t *testing.T) {
	for in, want := range map[int]int{0: 0, 1: 1, 4: 1, 5: 2, 400: 100, 401: 101} {
		if got := EstTokens(in); got != want {
			t.Errorf("EstTokens(%d) = %d, want %d", in, got, want)
		}
	}
	if medianInt([]int{5, 1, 9}) != 5 || medianInt([]int{4, 1, 2, 3}) != 2 || medianInt(nil) != 0 {
		t.Error("medianInt: odd count takes the middle, even count the lower middle")
	}
	if medianFloat([]float64{3, 1, 2}) != 2 {
		t.Error("medianFloat")
	}
}
