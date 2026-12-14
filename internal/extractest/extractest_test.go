package extractest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const golden = `{"record":"symbol","file":"<root>/lib/a.sh","name":"f"}

{"record":"edge","file":"<root>/lib/a.sh","to":"<root>/lib/b.sh","path":"<root>/lib/b.sh"}
{"record":"symbol","file":"<root>/b.sh","name":"g","to":"elsewhere/<root>/x"}
`

// records decodes JSON lines.
func records(t *testing.T, out []byte) []map[string]any {
	t.Helper()
	var recs []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("output line %q: %v", sc.Text(), err)
		}
		recs = append(recs, m)
	}
	return recs
}

func TestRewritePutsTheRootInFilePathAndTo(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "lib", "a.sh"), filepath.Join(root, "lib", "b.sh")
	out, err := Rewrite([]byte(golden), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	recs := records(t, out)
	if len(recs) != 3 {
		t.Fatalf("%d records, want 3 (the blank line is skipped): %s", len(recs), out)
	}
	if recs[0]["file"] != a || recs[0]["name"] != "f" {
		t.Errorf("record 0 = %v", recs[0])
	}
	if recs[1]["file"] != a || recs[1]["to"] != b || recs[1]["path"] != b {
		t.Errorf("record 1 = %v", recs[1])
	}
	// only a leading <root>/ is a root mark
	if recs[2]["to"] != "elsewhere/<root>/x" {
		t.Errorf("record 2 to = %v", recs[2]["to"])
	}
}

func TestRewriteKeepsOnlyTheListedFiles(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "lib", "a.sh")
	out, err := Rewrite([]byte(golden), root, []string{a})
	if err != nil {
		t.Fatal(err)
	}
	recs := records(t, out)
	if len(recs) != 2 || recs[0]["file"] != a || recs[1]["file"] != a {
		t.Fatalf("records = %v", recs)
	}
	// an empty, non-nil list keeps nothing; nil keeps everything
	if out, err := Rewrite([]byte(golden), root, []string{}); err != nil || len(out) != 0 {
		t.Errorf("empty list: %q %v", out, err)
	}
}

func TestRewriteRejectsABrokenGoldenLine(t *testing.T) {
	_, err := Rewrite([]byte("{\"file\":\"<root>/a\"}\nnot json\n"), t.TempDir(), nil)
	if err == nil || !strings.Contains(err.Error(), "not json") {
		t.Fatalf("err = %v, want one that quotes the line", err)
	}
}

func TestMainIsOffInANormalTestRun(t *testing.T) {
	t.Setenv(EnvServe, "")
	if Main() {
		t.Fatal("Main served without " + EnvServe)
	}
}

// With EnvServe set, Main prints the golden records of the files in the list
// file, rooted at --root, on stdout.
func TestMainServesTheGoldenFile(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	a := filepath.Join(root, "lib", "a.sh")
	goldenPath := filepath.Join(dir, "golden.jsonl")
	listPath := filepath.Join(dir, "list.txt")
	outPath := filepath.Join(dir, "stdout.txt")
	if err := os.WriteFile(goldenPath, []byte(golden), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(listPath, []byte(a+"\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvServe, "1")
	t.Setenv(EnvGolden, goldenPath)
	oldArgs, oldStdout := os.Args, os.Stdout
	os.Args = []string{"wammybash", "extract", "--root", root, "--list-file", listPath}
	os.Stdout = outFile
	served := Main()
	os.Args, os.Stdout = oldArgs, oldStdout
	if err := outFile.Close(); err != nil {
		t.Fatal(err)
	}
	if !served {
		t.Fatal("Main did not serve")
	}
	out, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	recs := records(t, out)
	if len(recs) != 2 || recs[0]["file"] != a || recs[1]["to"] != filepath.Join(root, "lib", "b.sh") {
		t.Fatalf("served %s", out)
	}
}
