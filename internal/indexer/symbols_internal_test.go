package indexer

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/lsp"
)

func TestBodySHAHashesTheLinesOfTheSpan(t *testing.T) {
	lines := []string{"a", "b", "c", "d"}
	whole := sha256Hex([]byte("a\nb\nc\nd"))
	for _, tc := range []struct {
		name       string
		start, end int
		want       string
	}{
		{"inner lines", 1, 2, sha256Hex([]byte("b\nc"))},
		{"one line", 3, 3, sha256Hex([]byte("d"))},
		{"a start before the file", -5, 3, whole},
		{"an end past the file", 0, 99, whole},
		{"an empty span", 3, 1, ""},
		{"a start past the file", 9, 12, ""},
	} {
		if got := bodySHA(lines, tc.start, tc.end); got != tc.want {
			t.Errorf("%s: bodySHA(%d, %d) = %q, want %q", tc.name, tc.start, tc.end, got, tc.want)
		}
	}
	if bodySHA(nil, 0, 0) != "" {
		t.Error("no lines: want no hash")
	}
}

func TestLeadingCommentReadsEveryMarker(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		start int
		want  string
	}{
		{"hash", []string{"# first", "## second", "f() {"}, 2, "first\nsecond"},
		{"slashes", []string{"// first", "/// second", "func f() {"}, 2, "first\nsecond"},
		{"dashes", []string{"-- first", "--second", "CREATE FUNCTION f"}, 2, "first\nsecond"},
		{"stops at code", []string{"# far", "x = 1", "# near", "f() {"}, 3, "near"},
		{"stops at a blank line", []string{"# far", "", "# near", "f() {"}, 3, "near"},
		{"stops at a shebang", []string{"#!/bin/sh", "# near", "f() {"}, 2, "near"},
		{"nothing above", []string{"f() {"}, 0, ""},
		{"a start past the file", []string{"# only"}, 9, ""},
	} {
		if got := leadingComment(tc.lines, tc.start); got != tc.want {
			t.Errorf("%s: leadingComment = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDeclarationLineAndRangeText(t *testing.T) {
	lines := []string{"  function Get-Widget {  ", "é 😀 name"}
	if got := declarationLine(lines, 0); got != "function Get-Widget" {
		t.Errorf("declarationLine = %q", got)
	}
	if declarationLine(lines, -1) != "" || declarationLine(lines, 2) != "" {
		t.Error("a line outside the file has no declaration")
	}
	r := func(l1, c1, l2, c2 int) lsp.Range {
		return lsp.Range{Start: lsp.Position{Line: l1, Character: c1}, End: lsp.Position{Line: l2, Character: c2}}
	}
	for _, tc := range []struct {
		name string
		r    lsp.Range
		want string
		ok   bool
	}{
		{"a word", r(0, 11, 0, 21), "Get-Widget", true},
		{"after a two-unit character", r(1, 5, 1, 9), "name", true},
		{"two lines", r(0, 0, 1, 1), "", false},
		{"past the file", r(2, 0, 2, 1), "", false},
		{"before the file", r(-1, 0, -1, 1), "", false},
		{"end before start", r(0, 9, 0, 3), "", false},
	} {
		if got, ok := rangeText(lines, tc.r); got != tc.want || ok != tc.ok {
			t.Errorf("%s: rangeText = %q, %v; want %q, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestFileChunkListsCallablesAndStopsAtTwoHundred(t *testing.T) {
	sym := func(name, kind string) flatSym {
		return flatSym{Symbol: lsp.Symbol{Name: name, Kind: kind}, Qualified: name}
	}
	got := FileChunk("a/b.go", "go", []flatSym{sym("F", "function"), sym("count", "variable"), sym("T", "struct"), sym("Pi", "constant")})
	if want := "file a/b.go\nlang: go\nsymbols: F (function), T (struct)"; got != want {
		t.Errorf("FileChunk = %q, want %q", got, want)
	}
	if got := FileChunk("empty.go", "go", []flatSym{sym("x", "variable")}); got != "file empty.go\nlang: go" {
		t.Errorf("a file with nothing to list = %q", got)
	}
	var many []flatSym
	for i := 0; i < 250; i++ {
		many = append(many, sym(fmt.Sprintf("F%03d", i), "function"))
	}
	got = FileChunk("big.go", "go", many)
	if n := strings.Count(got, " (function)"); n != 200 || !strings.HasSuffix(got, "F199 (function)") {
		t.Errorf("a file of 250 functions lists %d, ending %q", n, got[len(got)-20:])
	}
}

func TestFileForAbsStaysInsideTheRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo")
	a, b := &fileInfo{id: 1, path: "src/A.ps1"}, &fileInfo{id: 2, path: "top.ps1"}
	x := &symIndex{root: root,
		byPath:    map[string]*fileInfo{a.path: a, b.path: b},
		byPathLow: map[string]*fileInfo{"src/a.ps1": a, "top.ps1": b},
	}
	for _, tc := range []struct {
		name string
		abs  string
		want *fileInfo
	}{
		{"a file of the index", filepath.Join(root, "src", "A.ps1"), a},
		{"another case of the same path", filepath.Join(root, "SRC", "a.PS1"), a},
		{"a file at the top", filepath.Join(root, "top.ps1"), b},
		{"a file that is not indexed", filepath.Join(root, "src", "other.ps1"), nil},
		{"a file beside the root", filepath.Join(filepath.Dir(root), "top.ps1"), nil},
		{"the parent of the root", filepath.Dir(root), nil},
	} {
		if got := x.fileForAbs(tc.abs); got != tc.want {
			t.Errorf("%s: fileForAbs(%q) = %+v, want %+v", tc.name, tc.abs, got, tc.want)
		}
	}
}
