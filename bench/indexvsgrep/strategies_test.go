package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/matrixtest"
)

// indexOutcome is what the index strategy must do for one question.
type indexOutcome struct {
	commands  []string // the code-index commands, in order
	found     int      // ground-truth items found (of one)
	cited     int      // distinct locations the commands printed
	relevant  int
	withReads int // calls of the run with confirming reads; 0 when there is none
	note      string
}

// expectedIndex is the oracle of the index-strategy matrix, from the doc
// comment of RunIndex and of Outcome.WithReads: definition and concept
// questions are one search, followed in WithReads by a read of the first
// location of each file the index named; callers and impact are one command,
// repeated as PATH:LINE for the candidate in the question's defined_in file
// when the name is ambiguous; without such a candidate the question is left
// with a note.
//
// The counts are worked out from the lines the stand-in binary prints
// (fakeSearch, fakeCallSites, fakeCandidates) by these rules: a location is
// cited when a command printed it and its file exists in the repository; it
// is relevant, and the answer found, when it is the location the question
// expects; a run with reads makes one more call per distinct file cited. The
// stand-in's lines are test data, so this checks how the strategy reads and
// counts output, not what a real index would answer.
func expectedIndex(kind, name, expected string) indexOutcome {
	var o indexOutcome
	var printed []string
	search := func(query, shown string) {
		o.commands = append(o.commands, "code-index search "+shown)
		printed = append(printed, fakeSearch[query]...)
	}
	graph := func(symbol string) {
		o.commands = append(o.commands, "code-index "+kind+" "+symbol)
		if symbol == ambiguousName {
			printed = append(printed, fakeCandidates...)
			return
		}
		printed = append(printed, fakeCallSites[symbol]...)
	}
	reads := false
	switch {
	case kind == "definition":
		search("Alpha", "Alpha")
		reads = true
	case kind == "concept":
		search("how are widgets built", "'how are widgets built'")
		reads = true
	case name == "unique":
		graph("Alpha")
	case name == "ambiguous-resolved":
		graph(ambiguousName)
		graph("lib/b.go:6") // the candidate in defined_in
	default:
		graph(ambiguousName)
		o.note = "ambiguous name, no candidate in defined_in"
	}
	cited, files := map[string]bool{}, map[string]bool{}
	for _, line := range printed {
		loc := strings.Fields(line)[0]
		file := loc[:strings.Index(loc, ":")]
		if _, exists := repoFiles[file]; !exists {
			continue
		}
		cited[loc], files[file] = true, true
	}
	o.cited = len(cited)
	if cited[expected] {
		o.found, o.relevant = 1, 1
	}
	if reads {
		o.withReads = len(o.commands) + len(files)
	}
	return o
}

func TestIndexStrategyMatrix(t *testing.T) {
	// Full: 8 combinations after the exclusion.
	m := matrixtest.Matrix{
		Name: "index strategy by question kind",
		Dims: []matrixtest.Dim{
			{Name: "kind", Levels: []string{"definition", "concept", "callers", "impact"}},
			{Name: "name", Levels: []string{"unique", "ambiguous-resolved", "ambiguous-unresolved"}},
		},
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{{
			Reason: "only callers and impact take a symbol that can be ambiguous; definition and concept questions are a search, which lists every match",
			Match: func(c matrixtest.Combo) bool {
				return (c.Is("kind", "definition") || c.Is("kind", "concept")) && !c.Is("name", "unique")
			},
		}},
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		kind, name := c.Get("kind"), c.Get("name")
		e := givenEnv(t)
		q := Question{ID: "q", Kind: kind}
		var truth string // the location the question expects
		switch kind {
		case "definition":
			q.Symbol, truth = "Alpha", "lib/a.go:3-5"
		case "concept":
			q.Query, q.Grep, truth = "how are widgets built", "widget", "lib/b.go:1-4"
		default:
			switch name {
			case "unique":
				q.Symbol, truth = "Alpha", "main.go:4"
			case "ambiguous-resolved":
				q.Symbol, q.DefinedIn, truth = ambiguousName, "lib/b.go", "main.go:5"
			default:
				q.Symbol, q.DefinedIn, truth = ambiguousName, "lib/c.go", "main.go:5"
			}
		}
		expected := items(t, truth)
		want := expectedIndex(kind, name, truth)

		o := e.RunIndex(q, expected)
		if got := cmds(o); !reflect.DeepEqual(got, want.commands) {
			t.Errorf("commands = %q, want %q", got, want.commands)
		}
		if o.Calls != len(want.commands) {
			t.Errorf("calls = %d", o.Calls)
		}
		if o.Score.Found != want.found || o.Score.Cited != want.cited || o.Score.Relevant != want.relevant {
			t.Errorf("score = %+v, want found %d, cited %d, relevant %d", o.Score, want.found, want.cited, want.relevant)
		}
		if o.Note != want.note {
			t.Errorf("note = %q, want %q", o.Note, want.note)
		}
		if o.Bytes == 0 || o.EstTok != EstTokens(o.Bytes) {
			t.Errorf("bytes %d, tokens %d", o.Bytes, o.EstTok)
		}
		if strings.HasPrefix(name, "ambiguous") && o.Steps[0].Note != "exit 1" {
			t.Errorf("the refused command is not marked: %+v", o.Steps[0])
		}
		if want.withReads == 0 {
			if o.WithReads != nil {
				t.Errorf("a %s question got confirming reads", kind)
			}
			return
		}
		if o.WithReads == nil || o.WithReads.Calls != want.withReads || o.WithReads.Bytes <= o.Bytes {
			t.Fatalf("with reads = %+v, want %d calls and more bytes than %d", o.WithReads, want.withReads, o.Bytes)
		}
		if o.WithReads.Score.Found != want.found || len(o.WithReads.Read) != want.withReads-1 {
			t.Errorf("with reads: score %+v, %d windows", o.WithReads.Score, len(o.WithReads.Read))
		}
	})
}

func TestGrepStrategy(t *testing.T) {
	needGrep(t)
	cases := []struct {
		name     string
		q        Question
		expected []Item
		tools    string // the tool of every step, in order
		grepHits int    // locations the grep output cites
		found    int
		notes    []string
	}{
		{name: "definition: one grep, a window in each of the top files",
			q: Question{Kind: "definition", Symbol: "Alpha"}, expected: items(t, "lib/a.go:3-5"),
			tools: "grep read read read", grepHits: 4, found: 1},
		{name: "concept: the regular expression, case-insensitive",
			q: Question{Kind: "concept", Query: "how are widgets built", Grep: "buildw.dget"}, expected: items(t, "lib/b.go:1-4"),
			tools: "grep read", grepHits: 1, found: 1},
		{name: "callers: reads only the hits that are neither comments nor declarations",
			q: Question{Kind: "callers", Symbol: "Alpha"}, expected: items(t, "main.go:4", "lib/b.go:3", "lib/a.go:99"),
			tools: "grep read read", grepHits: 4, found: 2},
		{name: "impact: the second hop greps the enclosing function of the first hop's hits",
			q: Question{Kind: "impact", Symbol: "Alpha"}, expected: items(t, "main.go:4"),
			tools: "grep read read grep", grepHits: 5, found: 1, notes: []string{"hop 1", "hop 2"}},
		{name: "a symbol nothing mentions",
			q: Question{Kind: "impact", Symbol: "Nowhere"}, expected: items(t, "main.go:4"),
			tools: "grep", grepHits: 0, found: 0, notes: []string{"hop 1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := givenEnv(t)
			o := e.RunGrep(c.q, c.expected)
			var tools, notes []string
			for _, s := range o.Steps {
				tools = append(tools, s.Tool)
				if s.Tool == "grep" && s.Note != "" {
					notes = append(notes, s.Note)
				}
			}
			if got := strings.Join(tools, " "); got != c.tools {
				t.Errorf("steps = %s, want %s\n%s", got, c.tools, strings.Join(cmds(o), "\n"))
			}
			if o.Score.Cited != c.grepHits || o.Score.Found != c.found || o.Score.Expected != len(c.expected) {
				t.Errorf("score = %+v, want %d cited and %d of %d found", o.Score, c.grepHits, c.found, len(c.expected))
			}
			if !reflect.DeepEqual(notes, c.notes) {
				t.Errorf("grep notes = %q, want %q", notes, c.notes)
			}
			// the same run without its reads: only the grep commands and their bytes
			g := o.GrepOnly
			if g == nil || g.Calls != strings.Count(c.tools, "grep") || len(g.Read) != 0 || g.Score.Cited != c.grepHits {
				t.Fatalf("grep-only = %+v", g)
			}
			readBytes := 0
			for _, s := range o.Steps {
				if s.Tool == "read" {
					readBytes += s.Bytes
				}
			}
			if o.Bytes != g.Bytes+readBytes || o.Calls != len(o.Steps) {
				t.Errorf("bytes %d = grep %d + reads %d? calls %d of %d steps", o.Bytes, g.Bytes, readBytes, o.Calls, len(o.Steps))
			}
		})
	}
}

func TestGrepCommandModes(t *testing.T) {
	needGrep(t)
	e := givenEnv(t)
	st, hits := e.grepCmd("Alpha", "word")
	if st.Tool != "grep" || st.Cmd != "grep -rnI --exclude-dir=.git -F -w -e Alpha ." || st.Note != "" {
		t.Errorf("step = %+v", st)
	}
	var got []string
	for _, h := range hits {
		got = append(got, fmt.Sprintf("%s:%d", h.File, h.Line))
	}
	// sorted by path, then line
	if want := "lib/a.go:3 lib/b.go:2 lib/b.go:3 main.go:4"; strings.Join(got, " ") != want {
		t.Errorf("hits = %v, want %s", got, want)
	}
	if st, hits := e.grepCmd("Alpha|Beta", "word-regex"); len(hits) != 6 || !strings.Contains(st.Cmd, "-w -E -e 'Alpha|Beta'") {
		t.Errorf("word-regex: %d hits, %s", len(hits), st.Cmd)
	}
	if st, hits := e.grepCmd("ALPHA", "regex"); len(hits) != 4 || !strings.Contains(st.Cmd, "-i -E -e ALPHA") {
		t.Errorf("regex: %d hits, %s", len(hits), st.Cmd)
	}
	if st, hits := e.grepCmd("NoSuchThing", "word"); len(hits) != 0 || st.Bytes != 0 || st.Note != "" {
		t.Errorf("no match: %d hits, %+v", len(hits), st)
	}
	// more than the cap: truncated, and only what is shown is counted
	var many strings.Builder
	for i := 0; i < maxGrepLines+25; i++ {
		many.WriteString("Needle\n")
	}
	e2 := givenEnv(t)
	writeFile(t, e2.Repo, "many.txt", many.String())
	st, hits = e2.grepCmd("Needle", "word")
	// lines 1 to 200 are shown, as grep printed them ("./many.txt:N:Needle"):
	// 9 with a one-digit line number, 90 with two digits, 101 with three
	wantBytes := 9*len("./many.txt:1:Needle\n") + 90*len("./many.txt:10:Needle\n") + 101*len("./many.txt:100:Needle\n")
	if len(hits) != maxGrepLines || hits[maxGrepLines-1].Line != maxGrepLines || st.Note != fmt.Sprintf("truncated to %d lines", maxGrepLines) || st.Bytes != wantBytes {
		t.Errorf("capped grep: %d hits, note %q, %d bytes (want %d)", len(hits), st.Note, st.Bytes, wantBytes)
	}
}
