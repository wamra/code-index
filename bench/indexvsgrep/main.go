// Command indexvsgrep compares two ways of answering the questions a coding
// assistant asks about a repository: the code-index commands and grep plus
// reading files. It runs fixed command sequences (no model involved) and
// scores their output against a hand-verified ground truth. See bench/README.md.
//
//	GOTOOLCHAIN=auto go run ./bench/indexvsgrep --repo DIR [--binary PATH] [--questions FILE] [--json]
package main

import (
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

//go:embed questions.json
var defaultQuestions []byte

// Question is one entry of the question file.
type Question struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`                 // definition, callers, impact, concept
	Symbol    string   `json:"symbol,omitempty"`     // the name an assistant has (definition, callers, impact)
	Query     string   `json:"query,omitempty"`      // the natural-language question (concept) given to code-index search
	Grep      string   `json:"grep,omitempty"`       // concept: the regular expression the grep strategy runs
	DefinedIn string   `json:"defined_in,omitempty"` // callers, impact: file of the definition asked about; picks the candidate when the name is ambiguous
	Expected  []string `json:"expected"`             // ground truth: file or file:START-END
	Notes     string   `json:"notes,omitempty"`
	Verified  string   `json:"verified,omitempty"` // how the ground truth was established
}

// QuestionFile is the file format.
type QuestionFile struct {
	Description string     `json:"description,omitempty"`
	Corpus      string     `json:"corpus,omitempty"`
	Questions   []Question `json:"questions"`
}

// Result is one question's outcome.
type Result struct {
	Question Question `json:"question"`
	Expected []Item   `json:"expected"`
	Grep     *Outcome `json:"grep"`
	Index    *Outcome `json:"index"`
}

// Report is the whole run.
type Report struct {
	Date      string          `json:"date"`
	Repo      string          `json:"repo"`
	Binary    string          `json:"binary"`
	Version   string          `json:"version"`
	GrepTool  string          `json:"grep_tool"`
	GrepVer   string          `json:"grep_version"`
	GOOS      string          `json:"goos"`
	GOARCH    string          `json:"goarch"`
	NumCPU    int             `json:"num_cpu"`
	ReadMode  string          `json:"read_mode"`
	TopK      int             `json:"read_top_k"`
	Before    int             `json:"read_before"`
	After     int             `json:"read_after"`
	Repeat    int             `json:"repeat"`
	Corpus    string          `json:"corpus,omitempty"`
	IndexLine string          `json:"index_summary"`
	IndexSecs float64         `json:"index_seconds"`
	Doctor    []string        `json:"doctor"`
	Results   []Result        `json:"results"`
	Kinds     map[string]*Agg `json:"kinds"`
	Warnings  []string        `json:"warnings,omitempty"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "indexvsgrep:", err)
		os.Exit(1)
	}
}

func run() error {
	repo := flag.String("repo", "", "repository to benchmark (a copy of the tree the questions describe)")
	binary := flag.String("binary", "code-index", "code-index binary under test")
	qfile := flag.String("questions", "", "question file (default: the embedded set for the code-index sources)")
	asJSON := flag.Bool("json", false, "print the full report as JSON")
	asMD := flag.Bool("md", false, "print the report as Markdown tables")
	repeat := flag.Int("repeat", 3, "times each command runs; the median wall time is reported")
	dbPath := flag.String("db", "", "use this existing index database instead of building one in a temp directory")
	only := flag.String("only", "", "comma-separated question ids to run")
	noRG := flag.Bool("grep", false, "use grep -rn even when rg is on PATH")
	readMode := flag.String("read", "window", "grep strategy reads: window (50-line windows) or file (whole files)")
	topK := flag.Int("read-top-k", readTopK, "files the grep strategy reads for definition and concept questions")
	before := flag.Int("read-before", readBefore, "lines above the anchor in a read window")
	after := flag.Int("read-after", readAfter, "lines below the anchor in a read window")
	embedModel := flag.String("embed-model", "", "turn the embedder on with this local Ollama model (index --embed, search uses vectors); off by default, which is the baseline")
	flag.Parse()
	if *repo == "" {
		return fmt.Errorf("--repo is required")
	}
	absRepo, err := filepath.Abs(*repo)
	if err != nil {
		return err
	}
	if st, err := os.Stat(absRepo); err != nil || !st.IsDir() {
		return fmt.Errorf("--repo %s is not a directory", absRepo)
	}
	if *readMode != "window" && *readMode != "file" {
		return fmt.Errorf("--read must be window or file")
	}
	bin, err := exec.LookPath(*binary)
	if err != nil {
		return fmt.Errorf("binary %q: %w", *binary, err)
	}
	bin, _ = filepath.Abs(bin)

	qdata := defaultQuestions
	if *qfile != "" {
		if qdata, err = os.ReadFile(*qfile); err != nil {
			return err
		}
	}
	var qf QuestionFile
	if err := json.Unmarshal(qdata, &qf); err != nil {
		return fmt.Errorf("question file: %w", err)
	}

	work, err := os.MkdirTemp("", "indexvsgrep-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	db := *dbPath
	if db == "" {
		db = filepath.Join(work, "code.db")
	}
	// A config file that does not exist makes code-index discover its languages
	// from PATH and write nothing; pointing CODE_INDEX_CONFIG at it keeps the
	// user's own config file out of the run. Embeddings stay off (the built-in local
	// embedder is switched off below unless --embed-model asks for one) and
	// automatic indexing is off.
	environ := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CODE_INDEX_") {
			environ = append(environ, kv)
		}
	}
	environ = append(environ,
		"CODE_INDEX_DB="+db,
		"CODE_INDEX_CONFIG="+filepath.Join(work, "no-such-config.json"),
		"CODE_INDEX_AUTO=off")
	indexArgs := []string{"index", "."}
	if *embedModel != "" {
		environ = append(environ, "CODE_INDEX_EMBED_PROVIDER=ollama", "CODE_INDEX_EMBED_MODEL="+*embedModel)
		indexArgs = []string{"index", "--embed", "."}
	} else {
		environ = append(environ, "CODE_INDEX_EMBED=off") // the built-in default embedder must not reach a local Ollama
	}

	rgPath, rgErr := exec.LookPath("rg")
	useRG := rgErr == nil && !*noRG
	env := &Env{Repo: absRepo, Binary: bin, Environ: environ, UseRG: useRG, Repeat: *repeat,
		ReadMode: *readMode, TopK: *topK, Before: *before, After: *after}

	rep := &Report{
		Date: time.Now().UTC().Format("2006-01-02"), Repo: absRepo, Binary: bin,
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, NumCPU: runtime.NumCPU(),
		ReadMode: *readMode, TopK: *topK, Before: *before, After: *after, Repeat: *repeat,
		Corpus: qf.Corpus, Kinds: map[string]*Agg{},
	}
	if useRG {
		rep.GrepTool = "rg"
		out, _, _ := env.exec(nil, rgPath, "--version")
		rep.GrepVer = firstLine(out)
	} else {
		rep.GrepTool = "grep"
		out, _, _ := env.exec(nil, "grep", "--version")
		rep.GrepVer = firstLine(out)
	}
	out, _, _ := env.exec(environ, bin, "version")
	rep.Version = strings.TrimSpace(out)

	if *dbPath == "" {
		start := time.Now()
		out, _, code := env.execOnce(environ, bin, indexArgs...)
		rep.IndexSecs = time.Since(start).Seconds()
		if code != 0 {
			return fmt.Errorf("code-index index failed (exit %d):\n%s", code, out)
		}
		rep.IndexLine = lastNonEmpty(out)
	}
	dout, _, _ := env.exec(environ, bin, "doctor")
	for _, l := range strings.Split(dout, "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && (f[1] == "language" || f[1] == "embedder" || f[1] == "index" || f[1] == "summarizer") {
			rep.Doctor = append(rep.Doctor, strings.TrimSpace(l))
		}
	}

	want := map[string]bool{}
	for _, id := range strings.Split(*only, ",") {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = true
		}
	}
	bad := false
	for _, q := range qf.Questions {
		if len(want) > 0 && !want[q.ID] {
			continue
		}
		items, errs := env.parseExpected(q)
		if len(errs) > 0 {
			bad = true
			rep.Warnings = append(rep.Warnings, errs...)
			continue
		}
		fmt.Fprintf(os.Stderr, "running %s (%s)\n", q.ID, q.Kind)
		res := Result{Question: q, Expected: items}
		res.Grep = env.RunGrep(q, items)
		res.Index = env.RunIndex(q, items)
		rep.Results = append(rep.Results, res)
	}
	if bad {
		for _, w := range rep.Warnings {
			fmt.Fprintln(os.Stderr, "ground truth does not fit this tree:", w)
		}
		return fmt.Errorf("the question file does not match %s; use the tree it describes (see bench/README.md)", absRepo)
	}
	rep.Kinds = Aggregate(rep.Results)

	switch {
	case *asJSON:
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	case *asMD:
		WriteMarkdown(os.Stdout, rep)
	default:
		WriteText(os.Stdout, rep)
	}
	return nil
}

// execOnce runs a command once (the index build).
func (e *Env) execOnce(env []string, name string, args ...string) (string, float64, int) {
	r := e.Repeat
	e.Repeat = 1
	defer func() { e.Repeat = r }()
	return e.exec(env, name, args...)
}

// parseExpected parses a question's ground truth and checks it against the
// tree: the files must exist and the ranges lie inside them.
func (e *Env) parseExpected(q Question) ([]Item, []string) {
	var items []Item
	var errs []string
	if q.ID == "" || len(q.Expected) == 0 {
		errs = append(errs, fmt.Sprintf("%q: id and expected are required", q.ID))
	}
	switch q.Kind {
	case "definition", "callers", "impact":
		if q.Symbol == "" {
			errs = append(errs, q.ID+": symbol is required")
		}
	case "concept":
		if q.Query == "" || q.Grep == "" {
			errs = append(errs, q.ID+": query and grep are required for a concept question")
		}
	default:
		errs = append(errs, fmt.Sprintf("%s: unknown kind %q", q.ID, q.Kind))
	}
	for _, s := range q.Expected {
		it, err := ParseItem(s)
		if err != nil {
			errs = append(errs, q.ID+": "+err.Error())
			continue
		}
		if !e.exists(it.File) {
			errs = append(errs, fmt.Sprintf("%s: %s does not exist", q.ID, it.File))
			continue
		}
		if it.End > len(e.lines(it.File)) {
			errs = append(errs, fmt.Sprintf("%s: %s ends past the last line (%d)", q.ID, it, len(e.lines(it.File))))
			continue
		}
		items = append(items, it)
	}
	return items, errs
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func lastNonEmpty(s string) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(ls[len(ls)-1])
}
