package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// editFile appends a comment, so the file differs from what was indexed.
func editFile(t *testing.T, e env, name string) {
	t.Helper()
	f := filepath.Join(e.root, name)
	b, _ := os.ReadFile(f)
	if err := os.WriteFile(f, append(b, []byte("# edited\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
}

const staleNoteOne = "note: 1 file(s) in this answer changed since indexing; run code-index index\n"

func TestNavigationAnswersSayWhenFilesChanged(t *testing.T) {
	e := givenGraphIndex(t)
	nav := [][]string{
		{"callers", "Gamma"}, {"callees", "Gamma"}, {"impact", "Gamma"}, {"path", "Delta", "Alpha"},
	}
	fresh := map[string]string{}
	for _, c := range nav {
		out := mustOK(t, c...)
		fresh[strings.Join(c, " ")] = out
		if strings.Contains(out, "changed since indexing") {
			t.Errorf("%v on a fresh index:\n%s", c, out)
		}
		if strings.Contains(mustOK(t, append(append([]string{}, c...), "--json")...), "stale_files") {
			t.Errorf("%v --json on a fresh index has stale_files", c)
		}
	}
	editFile(t, e, "cycle.ps1")
	for _, c := range nav {
		out := mustOK(t, c...)
		if want := fresh[strings.Join(c, " ")] + staleNoteOne; out != want {
			t.Errorf("%v after an edit:\n%s\nwant:\n%s", c, out, want)
		}
		var j struct {
			StaleFiles int `json:"stale_files"`
		}
		if err := json.Unmarshal([]byte(mustOK(t, append(append([]string{}, c...), "--json")...)), &j); err != nil || j.StaleFiles != 1 {
			t.Errorf("%v --json: stale_files=%d err=%v", c, j.StaleFiles, err)
		}
	}
	// a file that is not behind the answer does not count
	editFile(t, e, "d1.ps1")
	if out := mustOK(t, "callers", "Gamma"); !strings.HasSuffix(out, staleNoteOne) {
		t.Errorf("callers Gamma counts only the files behind it:\n%s", out)
	}
	// the symbol's own file counts even without edges, and a deleted file too
	os.Remove(filepath.Join(e.root, "cycle.ps1"))
	if out := mustOK(t, "callers", "Gamma"); !strings.HasSuffix(out, staleNoteOne) {
		t.Errorf("deleted file:\n%s", out)
	}
}
