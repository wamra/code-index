package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/matrixtest"
)

// givenTargetIndex indexes graphTree plus a directory tree in which one file
// name occurs twice:
//
//	cycle.ps1        Alpha, Beta, Gamma, Delta, Lone
//	d1.ps1, d2.ps1   Dup in each
//	sub/only.ps1     Only
//	sub/a/util.ps1   Get-A
//	sub/b/util.ps1   Get-B
func givenTargetIndex(t *testing.T) env {
	t.Helper()
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	for p, body := range map[string]string{
		"sub/only.ps1":   "function Only {\n}\n",
		"sub/a/util.ps1": "function Get-A {\n}\n",
		"sub/b/util.ps1": "function Get-B {\n}\n",
	} {
		abs := filepath.Join(e.root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustOK(t, "index", e.root, "--quiet")
	return e
}

// targetWant is what `chunks TARGET` must answer: the kind of the target and
// its chunks, or the words of the refusal.
type targetWant struct {
	kind   string
	chunks int
	first  string   // start of the first chunk's heading, after the chunk id
	refuse []string // exit 1 with these words on stderr
}

// expectedTarget is the oracle of the matrix, from the doc comment of
// resolveTarget and the usage of chunks: a TARGET is read as a file of the
// index (the exact path, else a path ending in it when only one does), then as
// a directory that holds indexed files, then as a symbol (path:line, qualified
// name or name, a different case accepted last). A file has its file chunk
// and one chunk per symbol, the file chunk first; a symbol has its own chunk;
// a directory and anything ambiguous or unknown are refused.
func expectedTarget(form string) targetWant {
	switch form {
	case "file-path", "file-dot-slash", "file-absolute":
		return targetWant{kind: "file", chunks: 6, first: "file cycle.ps1  cycle.ps1"}
	case "file-suffix":
		return targetWant{kind: "file", chunks: 2, first: "file sub/only.ps1  sub/only.ps1"}
	case "file-suffix-twice":
		return targetWant{refuse: []string{`"util.ps1" is ambiguous (2 files)`, "  sub/a/util.ps1\n", "  sub/b/util.ps1\n"}}
	case "directory", "directory-slash", "whole-index":
		return targetWant{refuse: []string{"is a directory; name a file, a symbol or path:line"}}
	case "symbol", "symbol-other-case":
		return targetWant{kind: "symbol", chunks: 1, first: "function Alpha  cycle.ps1:1-3"}
	case "path-line":
		return targetWant{kind: "symbol", chunks: 1, first: "function Beta  cycle.ps1:4-6"}
	case "symbol-twice":
		return targetWant{refuse: []string{`"Dup" is ambiguous (2 symbols)`, "  function Dup  d1.ps1:1\n", "  function Dup  d2.ps1:1\n"}}
	case "unknown":
		return targetWant{refuse: []string{`no file, directory or symbol matches "Nope"`}}
	}
	panic("no expectation for " + form)
}

func TestChunksTargetMatrix(t *testing.T) {
	// Full: 26 combinations.
	m := matrixtest.Matrix{
		Name: "chunks by target form",
		Dims: []matrixtest.Dim{
			{Name: "target", Levels: []string{"file-path", "file-dot-slash", "file-absolute", "file-suffix", "file-suffix-twice",
				"directory", "directory-slash", "whole-index", "symbol", "symbol-other-case", "path-line", "symbol-twice", "unknown"}},
			{Name: "output", Levels: []string{"text", "json"}},
		},
		Strategy: matrixtest.Full,
	}
	e := givenTargetIndex(t)
	args := map[string]string{
		"file-path":         "cycle.ps1",
		"file-dot-slash":    "./cycle.ps1",
		"file-absolute":     filepath.Join(e.root, "cycle.ps1"),
		"file-suffix":       "only.ps1",
		"file-suffix-twice": "util.ps1",
		"directory":         "sub",
		"directory-slash":   "sub/a/",
		"whole-index":       ".",
		"symbol":            "Alpha",
		"symbol-other-case": "alpha",
		"path-line":         "cycle.ps1:5",
		"symbol-twice":      "Dup",
		"unknown":           "Nope",
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		want := expectedTarget(c.Get("target"))
		argv := []string{"chunks", args[c.Get("target")]}
		if c.Is("output", "json") {
			argv = append(argv, "--json")
		}
		code, out, errw := cli(t, argv...)

		if want.refuse != nil {
			if code != 1 || out != "" {
				t.Fatalf("exit %d, stdout %q; want exit 1 and nothing printed (stderr %q)", code, out, errw)
			}
			for _, w := range want.refuse {
				if !strings.Contains(errw, w) {
					t.Errorf("stderr lacks %q:\n%s", w, errw)
				}
			}
			return
		}
		if code != 0 || errw != "" {
			t.Fatalf("exit %d, stderr %q", code, errw)
		}
		if c.Is("output", "json") {
			var got struct {
				Kind      string `json:"kind"`
				Total     int    `json:"total"`
				Truncated bool   `json:"truncated"`
				Chunks    []struct {
					Kind string `json:"kind"`
					Name string `json:"name"`
					Path string `json:"path"`
				} `json:"chunks"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if got.Kind != want.kind || got.Total != want.chunks || len(got.Chunks) != want.chunks || got.Truncated {
				t.Fatalf("kind %q, total %d, %d chunk(s), truncated %v; want %q with %d", got.Kind, got.Total, len(got.Chunks), got.Truncated, want.kind, want.chunks)
			}
			if first := got.Chunks[0].Kind + " " + got.Chunks[0].Name + "  " + got.Chunks[0].Path; !strings.HasPrefix(want.first, first) {
				t.Errorf("first chunk = %q, want the start of %q", first, want.first)
			}
			return
		}
		var headings []string
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "chunk ") {
				headings = append(headings, l)
			}
		}
		if len(headings) != want.chunks {
			t.Fatalf("%d chunk heading(s), want %d:\n%s", len(headings), want.chunks, out)
		}
		if f := strings.Fields(headings[0]); len(f) < 2 || !strings.HasPrefix(strings.TrimPrefix(headings[0], "chunk "+f[1]+"  "), want.first) {
			t.Errorf("first heading = %q, want %q after the id", headings[0], want.first)
		}
	})
}

// --limit bounds the chunks printed and says how many there are.
func TestChunksLimitAndUsage(t *testing.T) {
	givenTargetIndex(t)
	out := mustOK(t, "chunks", "cycle.ps1", "--limit", "2")
	if n := strings.Count(out, "\nchunk ") + 1; n != 2 || !strings.Contains(out, "[showing 2 of 6 chunks; raise --limit") {
		t.Errorf("limit 2 printed %d chunk(s):\n%s", n, out)
	}
	var got struct {
		Total     int               `json:"total"`
		Truncated bool              `json:"truncated"`
		Chunks    []json.RawMessage `json:"chunks"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "chunks", "cycle.ps1", "--limit", "2", "--json")), &got); err != nil || got.Total != 6 || !got.Truncated || len(got.Chunks) != 2 {
		t.Errorf("json with limit 2: %v %+v", err, got)
	}
	for _, bad := range [][]string{{"chunks"}, {"chunks", "a", "b"}, {"chunks", "cycle.ps1", "--limit", "0"}, {"chunks", "cycle.ps1", "--no-such-flag"}} {
		code, out, errw := cli(t, bad...)
		if code != 2 || out != "" || !strings.Contains(errw, "chunks: usage: chunks TARGET [--limit N] [--json]") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want the usage and exit 2", bad, code, out, errw)
		}
	}
}
