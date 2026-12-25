package main

import (
	"strings"
	"testing"
)

func TestAmbiguousSymbolListsTheCandidatesEverywhere(t *testing.T) {
	givenGraphIndex(t)
	want := ""
	for _, c := range [][]string{
		{"callers", "Dup"}, {"callees", "Dup"}, {"impact", "Dup"}, {"path", "Dup", "Alpha"}, {"path", "Alpha", "Dup"},
		{"graph", "Dup"}, {"usages", "Dup"},
	} {
		code, out, errw := cli(t, c...)
		if code != 1 || out != "" {
			t.Errorf("%v: exit %d, stdout %q", c, code, out)
		}
		// the same wording, whatever the command: "<cmd>: "Dup" is ambiguous (2 candidates); ..." then one line per candidate
		body := strings.TrimPrefix(errw, c[0]+": ")
		if body == errw {
			t.Errorf("%v: stderr does not start with the command name: %q", c, errw)
		}
		if want == "" {
			want = body
		}
		if body != want {
			t.Errorf("%v: stderr differs from callers':\n%s\nwant:\n%s", c, body, want)
		}
	}
	for _, s := range []string{`"Dup" is ambiguous (2 candidates); pick one by qualified name or path:line`, "  function Dup  d1.ps1:1", "  function Dup  d2.ps1:1"} {
		if !strings.Contains(want, s) {
			t.Errorf("candidate list lacks %q:\n%s", s, want)
		}
	}
	// --json does not turn an ambiguity into a silent pick either
	for _, c := range []string{"callers", "callees", "impact", "graph"} {
		if code, out, _ := cli(t, c, "Dup", "--json"); code != 1 || out != "" {
			t.Errorf("%s Dup --json: exit %d, stdout %q", c, code, out)
		}
	}
}
