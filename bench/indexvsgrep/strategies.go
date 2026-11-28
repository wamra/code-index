package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Parameters of the grep strategy. They model an assistant that greps, looks
// at the output, and reads a screenful of the most promising files.
const (
	// readTopK is how many files the definition and concept strategies read.
	// An assistant rarely opens more than a handful of files per question;
	// three keeps the cost visible without letting reads dominate.
	readTopK = 3
	// readBefore and readAfter frame a read window around an anchor hit: 10
	// lines above and 39 below, 50 lines in all. In the code-index sources a
	// function has a median of 11 lines, a 75th percentile of 22 and a 90th
	// percentile of 42 (measured on the non-test Go files of the commit
	// benchmarked), so 50 lines holds the declaration and body of 9 functions
	// in 10 plus a little context.
	readBefore = 10
	readAfter  = 39
	// maxGrepLines caps what one grep command shows. A round number: tools that
	// run grep for an assistant truncate long output, and an unbounded dump of a
	// common name would not be a fair model. Truncated output is what is
	// counted.
	maxGrepLines = 200
	// maxConfirm is how many hits per command the assistant confirms by reading
	// (callers and impact).
	maxConfirm = 8
	// maxHopNames is how many enclosing function names one hop of the impact
	// strategy carries into the next grep.
	maxHopNames = 8
)

// Step is one command ("tool call") of a strategy.
type Step struct {
	Tool   string  `json:"tool"` // rg, grep, read, code-index
	Cmd    string  `json:"cmd"`
	Bytes  int     `json:"bytes"`
	Millis float64 `json:"millis"`
	Note   string  `json:"note,omitempty"`
}

// Outcome is a strategy's run on one question.
type Outcome struct {
	Steps  []Step     `json:"steps"`
	Calls  int        `json:"calls"`
	Bytes  int        `json:"bytes"`
	EstTok int        `json:"est_tokens"`
	Millis float64    `json:"millis"`
	Score  Score      `json:"score"`
	Cited  []Interval `json:"cited,omitempty"`
	Read   []Interval `json:"read,omitempty"`
	// GrepOnly is the same run without the read steps: the cost and recall of
	// the grep output alone. Set for the grep strategy only.
	GrepOnly *Outcome `json:"grep_only,omitempty"`
	// WithReads is the index strategy followed by the same confirming reads
	// the grep strategy gets (definition and concept questions only): a window
	// around the first location of each of the first K files the index named.
	WithReads *Outcome `json:"with_reads,omitempty"`
	Note      string   `json:"note,omitempty"`
}

// Env carries everything a strategy needs.
type Env struct {
	Repo     string
	Binary   string
	Environ  []string // environment of the code-index processes
	UseRG    bool
	Repeat   int
	ReadMode string // window or file
	TopK     int
	Before   int
	After    int
	files    map[string][]string
}

func (e *Env) exists(rel string) bool {
	st, err := os.Stat(filepath.Join(e.Repo, filepath.FromSlash(rel)))
	return err == nil && !st.IsDir()
}

func (e *Env) lines(rel string) []string {
	if e.files == nil {
		e.files = map[string][]string{}
	}
	if l, ok := e.files[rel]; ok {
		return l
	}
	data, err := os.ReadFile(filepath.Join(e.Repo, filepath.FromSlash(rel)))
	var l []string
	if err == nil {
		s := strings.TrimSuffix(string(data), "\n")
		l = strings.Split(s, "\n")
	}
	e.files[rel] = l
	return l
}

// exec runs a command Repeat times and returns the output of the first run
// (stdout then stderr, as an assistant sees them), the median wall time in
// milliseconds and the exit code.
func (e *Env) exec(env []string, name string, args ...string) (string, float64, int) {
	var first string
	var times []float64
	code := 0
	n := e.Repeat
	if n < 1 {
		n = 1
	}
	for i := 0; i < n; i++ {
		cmd := exec.Command(name, args...)
		cmd.Dir = e.Repo
		if env != nil {
			cmd.Env = env
		}
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		start := time.Now()
		err := cmd.Run()
		times = append(times, float64(time.Since(start).Microseconds())/1000)
		if i == 0 {
			first = out.String()
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else if err != nil {
				code = -1
				first += err.Error() + "\n"
			}
		}
	}
	return first, medianFloat(times), code
}

var (
	declRe    = regexp.MustCompile(`^\s*(func|function|def|sub|class|type|interface|struct)\b`)
	commentRe = regexp.MustCompile(`^\s*(//|#|\*|/\*|<#)`)
	goFuncRe  = regexp.MustCompile(`^func\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)`)
	psFuncRe  = regexp.MustCompile(`(?i)^\s*(?:function|def|sub)\s+([A-Za-z_][\w-]*)`)
)

// grepCmd runs one search over the repository. mode is "word" (fixed string
// as a whole word) or "regex" (case-insensitive regular expression). Hits are
// sorted by path and line so that the cap is deterministic. It returns the
// text the assistant would see (capped) and the parsed hits.
func (e *Env) grepCmd(pattern, mode string) (Step, []GrepHit) {
	var tool string
	var args []string
	if e.UseRG {
		tool = "rg"
		args = []string{"--no-heading", "--color", "never", "-n", "--sort", "path"}
	} else {
		tool = "grep"
		args = []string{"-rnI", "--exclude-dir=.git"}
	}
	switch mode {
	case "word":
		args = append(args, "-F", "-w")
	case "word-regex":
		args = append(args, "-w")
		if !e.UseRG {
			args = append(args, "-E")
		}
	default: // regex, case-insensitive
		args = append(args, "-i")
		if !e.UseRG {
			args = append(args, "-E")
		}
	}
	args = append(args, "-e", pattern, ".")
	out, ms, code := e.exec(nil, tool, args...)
	note := ""
	if code > 1 {
		note = fmt.Sprintf("exit %d", code)
	}
	ls := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if out == "" {
		ls = nil
	}
	sort.SliceStable(ls, func(i, j int) bool {
		hi, hj := ParseGrep(ls[i]), ParseGrep(ls[j])
		if len(hi) == 0 || len(hj) == 0 {
			return false
		}
		if hi[0].File != hj[0].File {
			return hi[0].File < hj[0].File
		}
		return hi[0].Line < hj[0].Line
	})
	if len(ls) > maxGrepLines {
		ls = ls[:maxGrepLines]
		note = strings.TrimSpace(note + fmt.Sprintf(" truncated to %d lines", maxGrepLines))
	}
	shown := ""
	if len(ls) > 0 {
		shown = strings.Join(ls, "\n") + "\n"
	}
	cmdline := tool + " " + strings.Join(quoteArgs(args), " ")
	return Step{Tool: tool, Cmd: cmdline, Bytes: len(shown), Millis: ms, Note: note}, ParseGrep(shown)
}

func quoteArgs(a []string) []string {
	out := make([]string, len(a))
	for i, s := range a {
		if strings.ContainsAny(s, " |()*?\\") {
			s = "'" + s + "'"
		}
		out[i] = s
	}
	return out
}

// read simulates reading windows of files: for every anchor the lines from
// Before above to After below (clamped to the file), merged per file. Every
// merged window is one tool call; its cost is the bytes of the lines it holds.
// In "file" mode the whole file is read once instead.
func (e *Env) read(anchors []GrepHit) ([]Step, []Interval) {
	byFile := map[string][]int{}
	var order []string
	for _, a := range anchors {
		if _, ok := byFile[a.File]; !ok {
			order = append(order, a.File)
		}
		byFile[a.File] = append(byFile[a.File], a.Line)
	}
	var steps []Step
	var ivs []Interval
	for _, f := range order {
		ls := e.lines(f)
		if len(ls) == 0 {
			continue
		}
		var wins [][2]int
		if e.ReadMode == "file" {
			wins = [][2]int{{1, len(ls)}}
		} else {
			lines := byFile[f]
			sort.Ints(lines)
			for _, l := range lines {
				lo, hi := l-e.Before, l+e.After
				if lo < 1 {
					lo = 1
				}
				if hi > len(ls) {
					hi = len(ls)
				}
				if n := len(wins); n > 0 && lo <= wins[n-1][1]+1 {
					if hi > wins[n-1][1] {
						wins[n-1][1] = hi
					}
					continue
				}
				wins = append(wins, [2]int{lo, hi})
			}
		}
		for _, w := range wins {
			b := 0
			for _, l := range ls[w[0]-1 : w[1]] {
				b += len(l) + 1
			}
			start := time.Now()
			_ = ls
			steps = append(steps, Step{Tool: "read", Cmd: fmt.Sprintf("read %s lines %d-%d", f, w[0], w[1]), Bytes: b, Millis: float64(time.Since(start).Microseconds()) / 1000})
			ivs = append(ivs, Interval{f, w[0], w[1]})
		}
	}
	return steps, ivs
}

func isCode(h GrepHit) bool { return !commentRe.MatchString(h.Text) && !declRe.MatchString(h.Text) }

func firstN(h []GrepHit, n int, keep func(GrepHit) bool) []GrepHit {
	var out []GrepHit
	for _, x := range h {
		if keep(x) {
			out = append(out, x)
			if len(out) == n {
				break
			}
		}
	}
	return out
}

// topFiles ranks the files of the hits by number of hits (descending), ties by
// path, and returns the first k with their anchor: the first declaration-like
// hit that holds the symbol when pickDecl is set and one exists, else the
// first hit of the file.
func topFiles(hits []GrepHit, k int, symbol string, pickDecl bool) []GrepHit {
	count := map[string]int{}
	first := map[string]GrepHit{}
	decl := map[string]GrepHit{}
	for _, h := range hits {
		count[h.File]++
		if _, ok := first[h.File]; !ok {
			first[h.File] = h
		}
		if _, ok := decl[h.File]; !ok && pickDecl && declRe.MatchString(h.Text) && strings.Contains(h.Text, symbol) {
			decl[h.File] = h
		}
	}
	files := make([]string, 0, len(count))
	for f := range count {
		files = append(files, f)
	}
	sort.Slice(files, func(i, j int) bool {
		if count[files[i]] != count[files[j]] {
			return count[files[i]] > count[files[j]]
		}
		return files[i] < files[j]
	})
	if len(files) > k {
		files = files[:k]
	}
	var out []GrepHit
	for _, f := range files {
		if d, ok := decl[f]; ok {
			out = append(out, d)
		} else {
			out = append(out, first[f])
		}
	}
	return out
}

// enclosing names the function that holds a hit: the nearest declaration
// above it (Go `func`, PowerShell/shell `function`). The names of Go entry
// points and tests are skipped because nothing calls them by name.
func (e *Env) enclosing(h GrepHit) string {
	ls := e.lines(h.File)
	for i := h.Line - 1; i >= 0 && i < len(ls) && i >= h.Line-1000; i-- {
		if m := goFuncRe.FindStringSubmatch(ls[i]); m != nil {
			return m[1]
		}
		if m := psFuncRe.FindStringSubmatch(ls[i]); m != nil {
			return m[1]
		}
	}
	return ""
}

func skipName(n string) bool {
	return n == "" || n == "init" || n == "main" || len(n) < 3 ||
		strings.HasPrefix(n, "Test") || strings.HasPrefix(n, "Benchmark")
}

// finish totals a strategy's steps and scores it.
func finish(steps []Step, cited, read []Interval, expected []Item) *Outcome {
	o := &Outcome{Steps: steps, Cited: dedupe(cited), Read: read}
	o.Calls = len(steps)
	for _, s := range steps {
		o.Bytes += s.Bytes
		o.Millis += s.Millis
	}
	o.EstTok = EstTokens(o.Bytes)
	o.Score = ScoreAnswer(expected, cited, read)
	return o
}

// RunGrep is the grep strategy.
//
//	definition  grep the symbol as a whole word; read a window around the
//	            declaration-like hit of each of the top-K files.
//	concept     grep the question's regular expression (case-insensitive);
//	            read a window around the first hit of each of the top-K files.
//	callers     grep the symbol as a whole word; read a window around each of
//	            up to maxConfirm hits that are neither comments nor declarations.
//	impact      callers, repeated for three hops: hop 1 greps the symbol, hops 2
//	            and 3 grep the enclosing function names found at the previous
//	            hop (at most maxHopNames); the hits of hops 1 and 2 are read.
func (e *Env) RunGrep(q Question, expected []Item) *Outcome {
	var steps []Step
	var cited, read []Interval
	var grepSteps []Step
	add := func(st Step, hits []GrepHit) {
		steps = append(steps, st)
		grepSteps = append(grepSteps, st)
		cited = append(cited, GrepIntervals(hits)...)
	}
	readAnchors := func(anchors []GrepHit) {
		rs, ivs := e.read(anchors)
		steps = append(steps, rs...)
		read = append(read, ivs...)
	}
	var grepCited []Interval
	switch q.Kind {
	case "definition":
		st, hits := e.grepCmd(q.Symbol, "word")
		add(st, hits)
		readAnchors(topFiles(hits, e.TopK, q.Symbol, true))
	case "concept":
		st, hits := e.grepCmd(q.Grep, "regex")
		add(st, hits)
		readAnchors(topFiles(hits, e.TopK, "", false))
	case "callers":
		st, hits := e.grepCmd(q.Symbol, "word")
		add(st, hits)
		readAnchors(firstN(hits, maxConfirm, isCode))
	case "impact":
		pattern, mode := q.Symbol, "word"
		seen := map[string]bool{q.Symbol: true}
		for hop := 1; hop <= 3; hop++ {
			st, hits := e.grepCmd(pattern, mode)
			st.Note = strings.TrimSpace(fmt.Sprintf("hop %d %s", hop, st.Note))
			add(st, hits)
			if hop == 3 {
				break
			}
			anchors := firstN(hits, maxConfirm, isCode)
			readAnchors(anchors)
			var names []string
			for _, a := range anchors {
				n := e.enclosing(a)
				if skipName(n) || seen[n] {
					continue
				}
				seen[n] = true
				names = append(names, n)
			}
			if len(names) > maxHopNames {
				names = names[:maxHopNames]
			}
			if len(names) == 0 {
				break
			}
			pattern, mode = strings.Join(names, "|"), "word-regex"
		}
	}
	o := finish(steps, cited, read, expected)
	grepCited = o.Cited
	g := finish(grepSteps, grepCited, nil, expected)
	o.GrepOnly = g
	return o
}

// RunIndex is the index strategy.
//
//	definition  search SYMBOL
//	concept     search "QUERY"
//	callers     callers SYMBOL; when the name is ambiguous, callers PATH:LINE
//	            for the candidate that sits in the question's defined_in file
//	impact      the same with impact SYMBOL (default depth)
//
// The output of every command, stdout and stderr, is what is counted.
func (e *Env) RunIndex(q Question, expected []Item) *Outcome {
	var steps []Step
	var cited []Interval
	note := ""
	run := func(args ...string) string {
		out, ms, code := e.exec(e.Environ, e.Binary, args...)
		st := Step{Tool: "code-index", Cmd: "code-index " + strings.Join(quoteArgs(args), " "), Bytes: len(out), Millis: ms}
		if code != 0 {
			st.Note = fmt.Sprintf("exit %d", code)
		}
		steps = append(steps, st)
		cited = append(cited, ExtractLocations(out, e.exists)...)
		return out
	}
	switch q.Kind {
	case "definition":
		run("search", q.Symbol)
	case "concept":
		run("search", q.Query)
	case "callers", "impact":
		cmd := q.Kind
		out := run(cmd, q.Symbol)
		if strings.Contains(out, "is ambiguous (") {
			target := ""
			for _, l := range strings.Split(out, "\n") {
				if !strings.HasPrefix(l, "  ") {
					continue
				}
				for _, iv := range ExtractLocations(l, e.exists) {
					if iv.File == q.DefinedIn && target == "" {
						target = fmt.Sprintf("%s:%d", iv.File, iv.Start)
					}
				}
			}
			if target == "" {
				note = "ambiguous name, no candidate in defined_in"
			} else {
				run(cmd, target)
			}
		}
	}
	o := finish(steps, cited, nil, expected)
	o.Note = note
	if q.Kind == "definition" || q.Kind == "concept" {
		var anchors []GrepHit
		seen := map[string]bool{}
		for _, iv := range o.Cited {
			if seen[iv.File] || len(anchors) == e.TopK {
				continue
			}
			seen[iv.File] = true
			anchors = append(anchors, GrepHit{File: iv.File, Line: iv.Start})
		}
		rs, ivs := e.read(anchors)
		o.WithReads = finish(append(append([]Step(nil), steps...), rs...), cited, ivs, expected)
	}
	return o
}
