package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/filelock"
)

func TestVacuumReclaimsSpaceAndWaitsForRuns(t *testing.T) {
	e := setupOpts(t, "", "")
	for i := 0; i < 40; i++ { // enough files that deleting them leaves free pages
		os.WriteFile(filepath.Join(e.root, "gen"+string(rune('a'+i%26))+string(rune('a'+i/26))+".ps1"), []byte("function Gen-"+strings.Repeat("X", 50)+" {\n}\n"), 0o644)
	}
	mustOK(t, "index", e.root, "--quiet")
	files, _ := filepath.Glob(filepath.Join(e.root, "gen*.ps1"))
	for _, f := range files {
		os.Remove(f)
	}
	mustOK(t, "index", e.root, "--quiet")

	l, err := filelock.Try(filepath.Join(filepath.Dir(e.dbPath), "embed.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if code, _, errw := cli(t, "vacuum"); code != 1 || !strings.Contains(errw, "embed.lock") {
		t.Errorf("with a run holding the lock: %d %q", code, errw)
	}
	l.Release()

	before, _ := os.Stat(e.dbPath)
	out := mustOK(t, "vacuum")
	after, _ := os.Stat(e.dbPath)
	if !strings.Contains(out, "vacuum:") || after.Size() >= before.Size() {
		t.Errorf("vacuum did not shrink the file: %d -> %d\n%s", before.Size(), after.Size(), out)
	}
	if out := mustOK(t, "search", "Get-Widget"); !strings.Contains(out, "Get-Widget") {
		t.Error("the index is damaged after vacuum")
	}
	if code, _, _ := cli(t, "vacuum", "extra"); code != 2 {
		t.Errorf("positional argument: %d", code)
	}
}

func TestStatsBriefShowsFreshness(t *testing.T) {
	e := setupOpts(t, "", "")
	mustOK(t, "index", e.root, "--quiet")
	out := mustOK(t, "stats", "--brief")
	for _, want := range []string{"workspace:", "files:      5;", "summaries:", "embedder:   none recorded", "every indexed file matches the disk", "auto:       index.auto edit"} {
		if !strings.Contains(out, want) {
			t.Errorf("brief lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "\n") > 10 {
		t.Errorf("not brief:\n%s", out)
	}
	addFunc(t, e, "Get-Stale")
	os.Remove(filepath.Join(e.root, "lib.ps1"))
	if out := mustOK(t, "stats", "--brief"); !strings.Contains(out, "STALE: 1 file(s) modified, 1 deleted") {
		t.Errorf("stale:\n%s", out)
	}
	if out := mustOK(t, "stats"); strings.Contains(out, "freshness") {
		t.Error("the default stats output changed")
	}
}

func TestDoubleDashEndsFlagsForEveryPositional(t *testing.T) {
	fs := newFlags("t", os.Stderr)
	fs.Bool("json", false, "")
	pos, err := parseInterspersed(fs, []string{"--json", "--", "-a", "-b"})
	if err != nil || strings.Join(pos, ",") != "-a,-b" {
		t.Errorf("pos=%v err=%v", pos, err)
	}
	fs = newFlags("t", os.Stderr)
	fs.Bool("json", false, "")
	if pos, err := parseInterspersed(fs, []string{"x", "--json", "y"}); err != nil || strings.Join(pos, ",") != "x,y" {
		t.Errorf("interspersed: pos=%v err=%v", pos, err)
	}
}
