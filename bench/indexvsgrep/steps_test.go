package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Reusable steps of the benchmark tests: a small repository with a known call
// graph, and the test binary standing in for the code-index binary.

const (
	envFake       = "INDEXVSGREP_TEST_FAKE_CODE_INDEX"
	envIndexFails = "INDEXVSGREP_TEST_INDEX_FAILS"
)

// TestMain makes the test binary answer like `code-index` when asked, so the
// strategies and the whole run have a binary to execute that prints fixed text.
func TestMain(m *testing.M) {
	if os.Getenv(envFake) == "1" {
		os.Exit(fakeCodeIndex(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// fakeCodeIndex prints what the commands of the benchmark would print for the
// repository of givenRepo, in the shape the strategies read: path:line tokens,
// and the "is ambiguous (" answer with indented candidates.
func fakeCodeIndex(args []string) int {
	if len(args) == 0 {
		return 2
	}
	rest := strings.Join(args[1:], " ")
	switch args[0] {
	case "version":
		fmt.Println("code-index 9.9.9-fake")
	case "index":
		if os.Getenv(envIndexFails) == "1" {
			fmt.Fprintln(os.Stderr, "cannot index")
			return 3
		}
		fmt.Println("scanning")
		fmt.Println("indexed 3 files, 5 symbols [" + rest + "]")
		fmt.Println()
	case "doctor":
		fmt.Println("  ok language go (gopls)")
		fmt.Println("  -- embedder off")
		fmt.Println("  ok index 3 files")
		// the environment the benchmark gave this process, for the tests of the whole run
		fmt.Printf("  ok summarizer db=%s config=%s auto=%s embed=%s provider=%s model=%s other=%s\n",
			filepath.Base(os.Getenv("CODE_INDEX_DB")), filepath.Base(os.Getenv("CODE_INDEX_CONFIG")), os.Getenv("CODE_INDEX_AUTO"),
			os.Getenv("CODE_INDEX_EMBED"), os.Getenv("CODE_INDEX_EMBED_PROVIDER"), os.Getenv("CODE_INDEX_EMBED_MODEL"), os.Getenv("CODE_INDEX_PEERS"))
		fmt.Println("  note this line is not kept")
	case "search":
		lines, ok := fakeSearch[rest]
		if !ok {
			lines = []string{"no results"}
		}
		for _, l := range lines {
			fmt.Println(l)
		}
	case "callers", "impact":
		if rest == ambiguousName {
			fmt.Fprintf(os.Stderr, "%q is ambiguous (%d candidates):\n", rest, len(fakeCandidates))
			for _, l := range fakeCandidates {
				fmt.Fprintln(os.Stderr, "  "+l)
			}
			return 1
		}
		lines, ok := fakeCallSites[rest]
		if !ok {
			lines = []string{"no callers"}
		}
		for _, l := range lines {
			fmt.Println(l)
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown command", args[0])
		return 2
	}
	return 0
}

// What the fake binary prints, as data, so that the expectations of the tests
// are worked out from the same lines by a stated rule and not copied from a run.
// Every line starts with the location it cites.
var (
	// fakeSearch: the lines of `search QUERY`.
	fakeSearch = map[string][]string{
		"Alpha":                 {"lib/a.go:3-5 function Alpha"},
		"how are widgets built": {"lib/b.go:1-4 function BuildWidget", "lib/a.go:3-5 function Alpha", "lib/gone.go:1-2 a file that does not exist"},
	}
	// fakeCallSites: the lines of `callers SYMBOL` and `impact SYMBOL`.
	fakeCallSites = map[string][]string{
		"Alpha":      {"main.go:4 main calls Alpha"},
		"lib/b.go:6": {"main.go:5 main calls Dup"},
	}
	// fakeCandidates: the candidates listed when the symbol is ambiguousName.
	fakeCandidates = []string{"lib/a.go:7 function Dup", "lib/b.go:6 function Dup"}
)

const ambiguousName = "Dup"

var repoFiles = map[string]string{
	"lib/a.go": "package lib\n\nfunc Alpha() int {\n\treturn Beta() + 1\n}\n\nfunc Dup() {}\n",
	"lib/b.go": "func BuildWidget() {\n\t// Alpha is not called here\n\tAlpha()\n}\n\nfunc Dup() {}\nfunc Beta() int { return 2 }\n",
	"main.go":  "package main\n\nfunc main() {\n\tlib.Alpha()\n\tlib.Dup()\n}\n",
}

// givenRepo writes the small repository and returns its root.
func givenRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for rel, text := range repoFiles {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// givenEnv is an Env on the small repository whose code-index binary is the fake.
func givenEnv(t *testing.T) *Env {
	t.Helper()
	return &Env{
		Repo: givenRepo(t), Binary: os.Args[0],
		Environ: append(os.Environ(), envFake+"=1"),
		Repeat:  1, ReadMode: "window", TopK: readTopK, Before: readBefore, After: readAfter,
	}
}

// needGrep skips a test of the grep strategy where there is no grep to run.
func needGrep(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("grep"); err != nil {
		t.Skip("no grep on PATH: the grep strategy cannot run here")
	}
}

// items parses ground-truth items.
func items(t *testing.T, specs ...string) []Item {
	t.Helper()
	var out []Item
	for _, s := range specs {
		it, err := ParseItem(s)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, it)
	}
	return out
}

// cmds lists the commands of an outcome's steps.
func cmds(o *Outcome) []string {
	var out []string
	for _, s := range o.Steps {
		out = append(out, s.Cmd)
	}
	return out
}
