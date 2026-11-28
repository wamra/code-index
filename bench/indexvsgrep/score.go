package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Interval is a span of lines in a file. Start and End are 1-based and
// inclusive. A cited location is an interval of one line (a grep hit, the
// call site of a caller) or of several (the range an index hit reports).
type Interval struct {
	File  string `json:"file"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// Item is one element of the ground truth: a file, or a line range in a file.
// End == 0 means "the whole file".
type Item struct {
	File  string `json:"file"`
	Start int    `json:"start,omitempty"`
	End   int    `json:"end,omitempty"`
}

func (it Item) String() string {
	switch {
	case it.End == 0:
		return it.File
	case it.Start == it.End:
		return fmt.Sprintf("%s:%d", it.File, it.Start)
	}
	return fmt.Sprintf("%s:%d-%d", it.File, it.Start, it.End)
}

// ParseItem reads "file", "file:LINE" or "file:START-END". Paths use forward
// slashes. A trailing ":text" that is not a number belongs to the file name.
func ParseItem(s string) (Item, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Item{}, fmt.Errorf("empty item")
	}
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return Item{File: s}, nil
	}
	spec := s[i+1:]
	lo, hi, ok := parseRange(spec)
	if !ok {
		return Item{File: s}, nil
	}
	if lo < 1 || hi < lo {
		return Item{}, fmt.Errorf("bad line range in %q", s)
	}
	return Item{File: s[:i], Start: lo, End: hi}, nil
}

func parseRange(spec string) (lo, hi int, ok bool) {
	a, b, two := strings.Cut(spec, "-")
	lo, err := strconv.Atoi(a)
	if err != nil {
		return 0, 0, false
	}
	if !two {
		return lo, lo, true
	}
	hi, err = strconv.Atoi(b)
	if err != nil {
		return 0, 0, false
	}
	return lo, hi, true
}

// Matches reports whether the interval counts as the item. A whole-file item
// matches any interval in that file. A line-range item matches an interval of
// the same file that shares at least one line with the range: a grep hit on a
// line inside the range, an index hit whose range overlaps it, or a window
// that was read and covers part of it. The rule is deliberately lenient (see
// bench/README.md); it favours the strategy with the wider evidence.
func (it Item) Matches(iv Interval) bool {
	if it.File != iv.File {
		return false
	}
	if it.End == 0 {
		return true
	}
	return iv.Start <= it.End && iv.End >= it.Start
}

// Score is the correctness of one strategy on one question.
type Score struct {
	Expected  int     `json:"expected"`  // items in the ground truth
	Found     int     `json:"found"`     // items matched by cited or read evidence
	Recall    float64 `json:"recall"`    // Found / Expected
	Cited     int     `json:"cited"`     // distinct locations the commands printed
	Relevant  int     `json:"relevant"`  // cited locations that match some item
	Precision float64 `json:"precision"` // Relevant / Cited; meaningful when Cited > 0
}

// ScoreAnswer scores evidence against the ground truth. cited are the
// locations printed by the commands; read are the windows that were read. An
// item is found when any cited or read interval matches it (recall). A cited
// location is relevant when it matches some item (precision). Reads count for
// recall only: they are the result of the file being named by a grep hit, so
// they add no new location to cite.
func ScoreAnswer(expected []Item, cited, read []Interval) Score {
	cited = dedupe(cited)
	s := Score{Expected: len(expected), Cited: len(cited)}
	for _, it := range expected {
		if anyMatch(it, cited) || anyMatch(it, read) {
			s.Found++
		}
	}
	for _, c := range cited {
		for _, it := range expected {
			if it.Matches(c) {
				s.Relevant++
				break
			}
		}
	}
	if s.Expected > 0 {
		s.Recall = float64(s.Found) / float64(s.Expected)
	}
	if s.Cited > 0 {
		s.Precision = float64(s.Relevant) / float64(s.Cited)
	}
	return s
}

func anyMatch(it Item, ivs []Interval) bool {
	for _, iv := range ivs {
		if it.Matches(iv) {
			return true
		}
	}
	return false
}

func dedupe(in []Interval) []Interval {
	seen := map[Interval]bool{}
	var out []Interval
	for _, iv := range in {
		if !seen[iv] {
			seen[iv] = true
			out = append(out, iv)
		}
	}
	return out
}

var rgLine = regexp.MustCompile(`^(.+?):(\d+):`)

// GrepHit is one line of grep or ripgrep output with line numbers.
type GrepHit struct {
	File string
	Line int
	Text string
}

// ParseGrep reads "path:line:text" lines. A leading "./" is dropped and
// backslashes become slashes.
func ParseGrep(out string) []GrepHit {
	var hits []GrepHit
	for _, l := range strings.Split(out, "\n") {
		m := rgLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		f := strings.ReplaceAll(strings.TrimPrefix(m[1], "./"), `\`, "/")
		hits = append(hits, GrepHit{File: f, Line: n, Text: l[len(m[0]):]})
	}
	return hits
}

// GrepIntervals turns hits into one-line cited locations.
func GrepIntervals(hits []GrepHit) []Interval {
	out := make([]Interval, 0, len(hits))
	for _, h := range hits {
		out = append(out, Interval{h.File, h.Line, h.Line})
	}
	return out
}

var locRe = regexp.MustCompile(`([A-Za-z0-9_./\\-]+\.[A-Za-z0-9]+):(\d+)(?:-(\d+))?`)

// ExtractLocations finds every "path:line" and "path:start-end" token in the
// output of a code-index command whose path exists in the repository (the
// exists callback decides; paths are slash-separated and relative). It does not
// parse the output by command: any token that names a real file and a line
// counts as a cited location.
func ExtractLocations(out string, exists func(path string) bool) []Interval {
	var res []Interval
	for _, m := range locRe.FindAllStringSubmatch(out, -1) {
		p := strings.ReplaceAll(m[1], `\`, "/")
		p = strings.TrimPrefix(p, "./")
		if !exists(p) {
			continue
		}
		lo, _ := strconv.Atoi(m[2])
		hi := lo
		if m[3] != "" {
			hi, _ = strconv.Atoi(m[3])
		}
		if hi < lo {
			continue
		}
		res = append(res, Interval{p, lo, hi})
	}
	return dedupe(res)
}

// Median of ints (lower middle for even counts, as reported in the tables).
func medianInt(v []int) int {
	if len(v) == 0 {
		return 0
	}
	c := append([]int(nil), v...)
	for i := 1; i < len(c); i++ {
		for j := i; j > 0 && c[j] < c[j-1]; j-- {
			c[j], c[j-1] = c[j-1], c[j]
		}
	}
	return c[(len(c)-1)/2]
}

func medianFloat(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	c := append([]float64(nil), v...)
	for i := 1; i < len(c); i++ {
		for j := i; j > 0 && c[j] < c[j-1]; j-- {
			c[j], c[j-1] = c[j-1], c[j]
		}
	}
	return c[(len(c)-1)/2]
}

// EstTokens is the token estimate used throughout: bytes divided by four,
// rounded up. It is an estimate, not a tokenizer count.
func EstTokens(bytes int) int { return (bytes + 3) / 4 }
