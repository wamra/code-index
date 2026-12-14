package main

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const questionFile = `{
  "description": "questions about the small repository of the tests",
  "corpus": "test corpus",
  "questions": [
    {"id": "d1", "kind": "definition", "symbol": "Alpha", "expected": ["lib/a.go:3-5"]},
    {"id": "k1", "kind": "concept", "query": "how are widgets built", "grep": "buildwidget", "expected": ["lib/b.go:1-4"]},
    {"id": "c1", "kind": "callers", "symbol": "Dup", "defined_in": "lib/b.go", "expected": ["main.go:5"]},
    {"id": "i1", "kind": "impact", "symbol": "Alpha", "expected": ["main.go:4"]}
  ]
}`

// whenBenchRuns runs the benchmark program in this process with the given
// command line, the fake as its code-index binary unless args name another,
// and returns what it printed on stdout.
func whenBenchRuns(t *testing.T, args ...string) (string, error) {
	t.Helper()
	tmp := t.TempDir()
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} { // where the run makes its work directory
		t.Setenv(k, tmp)
	}
	t.Setenv(envFake, "1")
	outPath := filepath.Join(t.TempDir(), "stdout.txt")
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	errOut, err := os.Create(filepath.Join(t.TempDir(), "stderr.txt"))
	if err != nil {
		t.Fatal(err)
	}
	oldArgs, oldFlags, oldOut, oldErr := os.Args, flag.CommandLine, os.Stdout, os.Stderr
	os.Args = append([]string{"indexvsgrep", "--binary", os.Args[0], "--repeat", "1", "--grep"}, args...)
	flag.CommandLine = flag.NewFlagSet("indexvsgrep", flag.ContinueOnError)
	os.Stdout, os.Stderr = out, errOut
	runErr := run()
	os.Args, flag.CommandLine, os.Stdout, os.Stderr = oldArgs, oldFlags, oldOut, oldErr
	out.Close()
	errOut.Close()
	b, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("the run left %d entries in its temp directory", len(left))
	}
	return string(b), runErr
}

func givenQuestions(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "questions.json")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunWritesTheJSONReport(t *testing.T) {
	needGrep(t) // every run includes the grep strategy
	repo := givenRepo(t)
	t.Setenv("CODE_INDEX_PEERS", "must-not-reach-the-binary")
	out, err := whenBenchRuns(t, "--repo", repo, "--questions", givenQuestions(t, questionFile), "--json")
	if err != nil {
		t.Fatal(err)
	}
	var rep Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("stdout is not the report: %v\n%s", err, out)
	}
	if rep.Repo != repo && filepath.Base(rep.Repo) != filepath.Base(repo) {
		t.Errorf("repo = %q", rep.Repo)
	}
	if rep.Version != "code-index 9.9.9-fake" || rep.IndexLine != "indexed 3 files, 5 symbols [.]" || rep.GrepTool != "grep" ||
		rep.Repeat != 1 || rep.ReadMode != "window" || rep.TopK != readTopK || rep.Corpus != "test corpus" {
		t.Errorf("report header = %+v", rep)
	}
	// the lines of doctor about languages, the embedder, the index and the
	// summarizer; the last one shows the environment the binary ran in: its
	// own database and config file, automatic indexing and the embedder off,
	// and none of the caller's CODE_INDEX_ variables
	wantDoctor := []string{"ok language go (gopls)", "-- embedder off", "ok index 3 files",
		"ok summarizer db=code.db config=no-such-config.json auto=off embed=off provider= model= other="}
	if !reflect.DeepEqual(rep.Doctor, wantDoctor) {
		t.Errorf("doctor lines = %q\nwant %q", rep.Doctor, wantDoctor)
	}
	var ids []string
	for _, r := range rep.Results {
		ids = append(ids, r.Question.ID)
		if r.Index.Score.Recall != 1 {
			t.Errorf("%s: index recall = %v", r.Question.ID, r.Index.Score.Recall)
		}
		if r.Grep == nil || r.Grep.GrepOnly == nil || len(r.Expected) != 1 {
			t.Errorf("%s: incomplete result %+v", r.Question.ID, r)
		}
	}
	if strings.Join(ids, " ") != "d1 k1 c1 i1" {
		t.Errorf("results = %v", ids)
	}
	if rep.Results[2].Index.Calls != 2 {
		t.Errorf("the ambiguous callers question took %d index calls, want 2", rep.Results[2].Index.Calls)
	}
	if all := rep.Kinds["all"]; all == nil || all.Index.Questions != 4 || all.Index.Found != 4 || len(rep.Kinds) != 5 {
		t.Errorf("kinds = %+v", rep.Kinds)
	}
	if len(rep.Warnings) != 0 {
		t.Errorf("warnings = %q", rep.Warnings)
	}
}

func TestRunOptions(t *testing.T) {
	needGrep(t) // every run includes the grep strategy
	repo := givenRepo(t)
	questions := givenQuestions(t, questionFile)

	// text by default; --only picks questions; --embed-model turns the embedder on
	out, err := whenBenchRuns(t, "--repo", repo, "--questions", questions, "--only", "c1, i1", "--embed-model", "local-model", "--read", "file")
	if err != nil {
		t.Fatal(err)
	}
	thenHasLines(t, out,
		"binary "+os.Args[0]+" (code-index 9.9.9-fake)",
		"doctor: ok summarizer db=code.db config=no-such-config.json auto=off embed= provider=ollama model=local-model other=",
		"callers    n=1", "impact     n=1", "all        n=2")
	if !strings.Contains(out, "index: indexed 3 files, 5 symbols [--embed .] [") || !strings.Contains(out, "read mode file, top-K 3") {
		t.Errorf("header:\n%s", out)
	}
	if strings.Contains(out, "definition") || strings.Contains(out, "\nd1 ") {
		t.Errorf("questions outside --only ran:\n%s", out)
	}

	// Markdown; an existing database is used as it is and nothing is indexed
	db := filepath.Join(t.TempDir(), "existing.db")
	out, err = whenBenchRuns(t, "--repo", repo, "--questions", questions, "--md", "--db", db, "--read-top-k", "1", "--read-before", "0", "--read-after", "0")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "```text\n") || strings.Contains(out, "index: ") {
		t.Errorf("markdown header:\n%s", out)
	}
	thenHasLines(t, out,
		"doctor: ok summarizer db=existing.db config=no-such-config.json auto=off embed=off provider= model= other=",
		"grep tool grep ("+firstLineOfGrepVersion(t)+"); read mode window, top-K 1, window 0 above, the anchor line, 0 below")
	if !strings.Contains(out, "| d1 | definition | Alpha | 1 | ") {
		t.Errorf("per-question table:\n%s", out)
	}

	// the embedded question set describes the code-index sources, not this repository
	out, err = whenBenchRuns(t, "--repo", repo)
	if err == nil || !strings.Contains(err.Error(), "the question file does not match") || out != "" {
		t.Errorf("embedded questions on another tree: err = %v, stdout %q", err, out)
	}
}

func firstLineOfGrepVersion(t *testing.T) string {
	t.Helper()
	e := &Env{Repo: t.TempDir(), Repeat: 1}
	out, _, _ := e.exec(nil, "grep", "--version")
	return firstLine(out)
}

func TestRunRefusesBadInput(t *testing.T) {
	repo := givenRepo(t)
	questions := givenQuestions(t, questionFile)
	notADir := filepath.Join(repo, "main.go")
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no repository", nil, "--repo is required"},
		{"a file as the repository", []string{"--repo", notADir}, "is not a directory"},
		{"an unknown read mode", []string{"--repo", repo, "--read", "page"}, "--read must be window or file"},
		{"a binary that is not there", []string{"--repo", repo, "--binary", "no-such-code-index-binary"}, `binary "no-such-code-index-binary"`},
		{"a question file that is not there", []string{"--repo", repo, "--questions", filepath.Join(repo, "none.json")}, "none.json"},
		{"a question file that is not JSON", []string{"--repo", repo, "--questions", notADir}, "question file: "},
		{"ground truth that does not fit the tree", []string{"--repo", repo, "--questions",
			givenQuestions(t, `{"questions":[{"id":"x","kind":"definition","symbol":"A","expected":["lib/none.go:1"]}]}`)}, "the question file does not match"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := whenBenchRuns(t, c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want one that says %q", err, c.want)
			}
			if out != "" {
				t.Errorf("a refused run printed %q", out)
			}
		})
	}
	t.Run("an index build that fails", func(t *testing.T) {
		t.Setenv(envIndexFails, "1")
		_, err := whenBenchRuns(t, "--repo", repo, "--questions", questions)
		if err == nil || !strings.Contains(err.Error(), "code-index index failed (exit 3)") || !strings.Contains(err.Error(), "cannot index") {
			t.Fatalf("err = %v", err)
		}
	})
}
