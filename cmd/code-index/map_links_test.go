package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// givenTwoClusters indexes two groups of functions that call each other (A1..A4
// in a/a.ps1, B1..B4 in b/b.ps1) joined by one call (A1 calls B1), and one
// function nobody calls in each of two more directories.
func givenTwoClusters(t *testing.T) env {
	t.Helper()
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	for _, f := range []string{"cycle.ps1", "d1.ps1", "d2.ps1"} {
		os.Remove(filepath.Join(e.root, f))
	}
	cluster := func(prefix, extra string) string {
		var b strings.Builder
		for i := 1; i <= 4; i++ {
			b.WriteString("function " + prefix + string(rune('0'+i)) + " {\n")
			for j := 1; j <= 4; j++ {
				if j != i {
					b.WriteString("  " + prefix + string(rune('0'+j)) + "\n")
				}
			}
			if i == 1 && extra != "" {
				b.WriteString("  " + extra + "\n")
			}
			b.WriteString("}\n")
		}
		return b.String()
	}
	for p, body := range map[string]string{
		"a/a.ps1":    cluster("A", "B1"),
		"b/b.ps1":    cluster("B", ""),
		"x/lone.ps1": "function LoneX {\n}\n",
		"y/lone.ps1": "function LoneY {\n}\n",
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

// The map of two clusters joined by one call names the link from both sides,
// and --limit says what it left out.
func TestMapLinksLimitAndReport(t *testing.T) {
	e := givenTwoClusters(t)

	out := mustOK(t, "map")
	for _, w := range []string{
		"map: 10 symbols, 8 with call edges, 25 call pairs; 2 communities, 2 directory groups,",
		"C1  a (A1)  [4 symbols, 1 files]\n",
		"    links: C2 b (B1) (1 out, 0 in)\n",
		"C2  b (B1)  [4 symbols, 1 files]\n",
		"    links: C1 a (A1) (0 out, 1 in)\n",
		"D1  x  [1 symbols, 1 files]\nD2  y  [1 symbols, 1 files]\n",
		"  B1  function  b/b.ps1:1  in 4, out 3  [C2]\n",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("map lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "(--limit)") {
		t.Errorf("nothing is left out at the default limit:\n%s", out)
	}

	out = mustOK(t, "map", "--limit", "1")
	for _, w := range []string{"\n... 1 more communities (--limit)\n", "\n... 1 more directory groups (--limit)\n"} {
		if !strings.Contains(out, w) {
			t.Errorf("map --limit 1 lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "C2  b (B1)  [") || strings.Contains(out, "D2  y") || strings.Count(out, "  function  ") != 1 {
		t.Errorf("map --limit 1 lists more than one community, group or hub:\n%s", out)
	}

	// --report writes Markdown to <root>/.index/MAP.md, or to the file named, and prints the path
	def := filepath.Join(e.root, ".index", "MAP.md")
	if got := strings.TrimSpace(mustOK(t, "map", "--report", "--limit", "1")); got != def {
		t.Errorf("report path = %q, want %q", got, def)
	}
	md, err := os.ReadFile(def)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{
		"\nStrongest links:\n- C2 b (B1): calls out 1, called by 0\n",
		"\n1 more communities not listed (`--limit`).\n",
		"| D1 | `x` | 1 | 1 |\n",
		"\n1 more directory groups not listed (`--limit`).\n",
	} {
		if !strings.Contains(string(md), w) {
			t.Errorf("report lacks %q:\n%s", w, md)
		}
	}
	named := filepath.Join(t.TempDir(), "deep", "map.md")
	if got := strings.TrimSpace(mustOK(t, "map", "--report", named)); got != named {
		t.Errorf("report path = %q, want %q", got, named)
	}
	full, err := os.ReadFile(named)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(full), "- C1 a (A1): calls out 0, called by 1\n") || strings.Contains(string(full), "not listed") {
		t.Errorf("full report:\n%s", full)
	}

	// a report cannot be written below a file
	blocked := filepath.Join(named, "below", "map.md")
	if code, out, errw := cli(t, "map", "--report", blocked); code != 1 || out != "" || !strings.HasPrefix(errw, "map: ") {
		t.Errorf("report below a file: exit %d, stdout %q, stderr %q", code, out, errw)
	}

	for _, bad := range [][]string{
		{"map", "--limit", "-1"}, {"map", "--resolution", "0"}, {"map", "stray"}, {"map", "--report", "--json"},
		{"map", "--report", "a.md", "b.md"}, {"map", "--report=a.md", "b.md"}, {"map", "--no-such-flag"},
	} {
		if code, out, errw := cli(t, bad...); code != 2 || out != "" || !strings.Contains(errw, mapUsage) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want the usage and exit 2", bad, code, out, errw)
		}
	}
}
