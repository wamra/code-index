package summarycache_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cucumber/godog"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"

	"github.com/ncruces/go-sqlite3"

	"github.com/wamra/code-index/internal/summarycache"
)

// the configured summarizer is real ollama|m1|p1; the features call it stub|m1|p1
func realFP(s string) string {
	s = strings.ReplaceAll(s, `\|`, "|")
	if rest, ok := strings.CutPrefix(s, "stub|"); ok {
		return "ollama|" + rest
	}
	if rest, ok := strings.CutPrefix(s, "other|"); ok {
		return "openai|" + rest
	}
	return s
}

const defaultFP = "ollama|m1|p1"

type item struct{ kind, name, sig, doc, body string }

func (i item) text() string {
	return fmt.Sprintf("#item %s %s | %s | %s\n%s\n#end\n", i.kind, i.name, i.sig, i.doc, i.body)
}

func fn(name string) item {
	return item{"function", name, "func " + name + "()", "Does " + name + ".", "  return " + name}
}

// four are K1..K4 of the features.
func four() []item { return []item{fn("K1"), fn("K2"), fn("K3"), fn("K4")} }

type proc struct {
	cmd    *exec.Cmd
	out    bytes.Buffer
	done   chan struct{}
	code   int
	took   time.Duration
	killed bool
}

func (p *proc) wait() {
	select {
	case <-p.done:
	case <-time.After(3 * time.Minute):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

func (p *proc) kill() {
	p.killed = true
	_ = p.cmd.Process.Kill()
	<-p.done
}

type row struct{ key, fp, kind, text string }

type snapshot struct {
	version int
	rows    []row
}

type world struct {
	name, skip string
	death      string // where a matrix row kills its run
	dir        string
	cachePath  string
	stub       *stub
	procs      []*proc
	extraEnv   []string
	folders    map[string]*folder
	items      []item // of the folder under test

	fingerprint string // the configured one
	kinds       []string
	sumArgs     []string
	// extraSummarize are more keys of the summarize section
	extraSummarize map[string]any
	summarizeOn    bool

	companions int
	compProcs  []*proc
	release    []func() // lock holders, released after the last run
	before     snapshot
	row        map[string]string // matrix factors
	op         string
	probeOut   string
	probeTook  time.Duration
	held       time.Duration
	heldSince  time.Time
	group      []string
	lastRuns   []*proc
	stress     *stressState
}

type folder struct {
	root string
}

func (w *world) cleanup() {
	for _, r := range w.release {
		r()
	}
	w.release = nil
	for _, p := range w.procs {
		select {
		case <-p.done:
		default:
			p.kill()
		}
	}
	if w.stub != nil {
		w.stub.close()
	}
	if w.dir != "" {
		_ = os.Chmod(filepath.Dir(w.cachePath), 0o700)
		_ = os.RemoveAll(w.dir)
	}
}

func (w *world) start() error {
	dir, err := os.MkdirTemp("", "ci-bdd")
	if err != nil {
		return err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return err
	}
	w.dir = dir
	w.cachePath = filepath.Join(dir, "cache", "cache.db")
	w.stub = newStub()
	w.folders = map[string]*folder{}
	w.fingerprint = defaultFP
	w.summarizeOn = true
	w.row = map[string]string{}
	return w.writeConfig()
}

func (w *world) configPath() string { return filepath.Join(w.dir, "cfg", "config.json") }

func (w *world) writeConfig() error {
	parts := strings.Split(w.fingerprint, "|")
	sum := map[string]any{"enabled": w.summarizeOn, "provider": parts[0], "model": parts[1], "base_url": w.stub.url}
	if len(w.kinds) > 0 {
		sum["kinds"] = w.kinds
	}
	for k, v := range w.extraSummarize {
		sum[k] = v
	}
	cfg := map[string]any{
		"languages":  map[string]any{"bdd": map[string]any{"extensions": []string{".bdd"}, "extractor": "bdd"}},
		"extractors": map[string]any{"bdd": map[string]any{"type": "exec", "symbols": true, "version": "1", "argv": []string{binary, "bdd-extract", "{listFile}"}}},
		"summarize":  sum,
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(w.configPath()), 0o700); err != nil {
		return err
	}
	return os.WriteFile(w.configPath(), b, 0o600)
}

// env is the environment of a run in the folder name: nothing of the user's
// code-index settings, everything under the scenario's directory.
func (w *world) env(name string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CODE_INDEX_") && !strings.HasPrefix(kv, "CLAUDE") {
			env = append(env, kv)
		}
	}
	home := filepath.Join(w.dir, "home")
	env = append(env, "HOME="+home, "USERPROFILE="+home, "CLAUDE_CONFIG_DIR="+filepath.Join(home, "claude"),
		"XDG_CACHE_HOME="+filepath.Join(home, "xdg"), "LocalAppData="+filepath.Join(home, "local"),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"CODE_INDEX_CONFIG="+w.configPath(), "CODE_INDEX_SUMMARY_CACHE="+w.cachePath,
		"CODE_INDEX_EMBED=off", "CODE_INDEX_PRESET=custom", "CODE_INDEX_METRICS=off",
		"CODE_INDEX_SUMMARIZE_BASE_URL="+w.stub.url+"/"+name)
	env = append(env, w.extraEnv...)
	return append(env, extra...)
}

func (w *world) launch(dir, name string, env []string, args ...string) (*proc, error) {
	p := &proc{done: make(chan struct{})}
	p.cmd = exec.Command(binary, args...)
	p.cmd.Dir = dir
	p.cmd.Env = append(w.env(name), env...)
	p.cmd.Stdout, p.cmd.Stderr = &p.out, &p.out
	start := time.Now()
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	w.stub.mu.Lock()
	w.procs = append(w.procs, p)
	w.stub.mu.Unlock()
	go func() {
		err := p.cmd.Wait()
		p.took = time.Since(start)
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			p.code = ee.ExitCode()
		} else if err != nil {
			p.code = -1
		}
		close(p.done)
	}()
	return p, nil
}

// cli is "index", "summarize", ... in the folder name.
func (w *world) startIn(name string, env []string, args ...string) (*proc, error) {
	f := w.folders[name]
	if f == nil {
		return nil, fmt.Errorf("no folder %q", name)
	}
	if args[0] == "index" {
		args = append(args, "--quiet")
	}
	return w.launch(f.root, name, env, args...)
}

func (w *world) run(name string, env []string, args ...string) (*proc, error) {
	p, err := w.startIn(name, env, args...)
	if err == nil {
		p.wait()
	}
	return p, err
}

func (w *world) mustRun(name string, env []string, args ...string) error {
	p, err := w.run(name, env, args...)
	if err != nil {
		return err
	}
	if p.code != 0 {
		return fmt.Errorf("%s in %s: exit %d\n%s", strings.Join(args, " "), name, p.code, p.out.String())
	}
	return nil
}

func git(dir string, args ...string) error {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "core.autocrlf=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %v: %v\n%s", args, err, out)
	}
	return nil
}

// newFolder makes a git repository that holds one file per entry of files.
func (w *world) newFolder(name string, files map[string]string) error {
	root := filepath.Join(w.dir, "folders", name)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if err := git(root, "init", "-q"); err != nil {
		return err
	}
	w.folders[name] = &folder{root}
	return w.write(name, files)
}

func (w *world) write(name string, files map[string]string) error {
	for f, content := range files {
		if err := os.WriteFile(filepath.Join(w.folders[name].root, f), []byte(content), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func source(items []item) map[string]string {
	var b strings.Builder
	for _, i := range items {
		b.WriteString(i.text())
	}
	return map[string]string{"items.bdd": b.String()}
}

func (w *world) dbPath(name string) string {
	return filepath.Join(w.folders[name].root, ".index", "code.db")
}

func openSQL(path, mode string) (*sql.DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")
	q.Set("_txlock", "deferred") // a plain Begin is a reader, not a writer
	if mode != "" {
		q.Set("mode", mode)
	}
	return driver.Open("file:"+(&url.URL{Path: path}).EscapedPath()+"?"+q.Encode(), func(c *sqlite3.Conn) error { return fts5.Register(c) })
}

func scalar[T any](path, q string, args ...any) (v T, err error) {
	db, err := openSQL(path, "")
	if err != nil {
		return v, err
	}
	defer db.Close()
	err = db.QueryRow(q, args...).Scan(&v)
	return v, err
}

func execSQL(path string, q ...string) error {
	db, err := openSQL(path, "")
	if err != nil {
		return err
	}
	defer db.Close()
	for _, s := range q {
		if _, err := db.Exec(s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

// keys are the content keys of items, read from a scratch folder that is
// indexed with the cache off.
func (w *world) keys(items []item) ([]string, error) {
	name := fmt.Sprintf("oracle%d", len(w.folders))
	if err := w.newFolder(name, source(items)); err != nil {
		return nil, err
	}
	if err := w.mustRun(name, []string{"CODE_INDEX_SUMMARY_CACHE=off"}, "index"); err != nil {
		return nil, err
	}
	var out []string
	for _, i := range items {
		k, err := scalar[string](w.dbPath(name), `SELECT summary_key FROM symbols WHERE qualified_name = ?`, i.name)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, nil
}

func (w *world) putRows(fp, text string, keys []string) error {
	var warn []string
	c := summarycache.New(w.cachePath, func(s string) { warn = append(warn, s) })
	defer c.Close()
	var rows []summarycache.Row
	for n, k := range keys {
		t := text
		if strings.Contains(t, "%d") {
			t = fmt.Sprintf(t, n+1)
		}
		rows = append(rows, summarycache.Row{Key: summarycache.Key{Content: k, Fingerprint: fp}, Kind: "function", Text: t})
	}
	if added := c.Put(context.Background(), rows); added != len(rows) {
		return fmt.Errorf("put %d of %d rows: %v", added, len(rows), warn)
	}
	return nil
}

// emptyCache makes the cache with its schema and no row.
func (w *world) emptyCache() error {
	if err := w.putRows(defaultFP, "x", []string{"tmp"}); err != nil {
		return err
	}
	return execSQL(w.cachePath, `DELETE FROM summaries`)
}

func copyFile(from, to string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, 0o600)
}

// withCopy runs f on a copy of the cache and its write-ahead log, so that
// looking never repairs or checkpoints the file under test.
func (w *world) withCopy(f func(path string) error) error {
	tmp, err := os.MkdirTemp(w.dir, "look")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	to := filepath.Join(tmp, "cache.db")
	if err := copyFile(w.cachePath, to); err != nil {
		return err
	}
	if err := copyFile(w.cachePath+"-wal", to+"-wal"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return f(to)
}

func (w *world) snap() (s snapshot, err error) {
	if _, err := os.Stat(w.cachePath); errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	err = w.withCopy(func(p string) error {
		db, err := openSQL(p, "")
		if err != nil {
			return err
		}
		defer db.Close()
		if err := db.QueryRow(`PRAGMA user_version`).Scan(&s.version); err != nil {
			return err
		}
		rows, err := db.Query(`SELECT content_key, fingerprint, kind, text FROM summaries ORDER BY 1, 2`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.key, &r.fp, &r.kind, &r.text); err != nil {
				return err
			}
			s.rows = append(s.rows, r)
		}
		return rows.Err()
	})
	return s, err
}

func (s snapshot) count(fp string) int {
	n := 0
	for _, r := range s.rows {
		if fp == "" || r.fp == fp {
			n++
		}
	}
	return n
}

// ---- the stub summarizer ----

type stub struct {
	srv *httptest.Server
	url string

	mu      sync.Mutex
	calls   map[string]int
	total   int
	mode    string // "", ok, item-failure, timeout, provider-down
	answer  string // fixed text; "%d" is the request number
	delay   time.Duration
	barrier int
	arrived chan struct{}
	holdFor string        // the first request of this folder is held
	holding chan struct{} // closed when it is
	release chan struct{}
	quit    chan struct{}
	once    sync.Once
}

func newStub() *stub {
	s := &stub{calls: map[string]int{}, arrived: make(chan struct{}), holding: make(chan struct{}), release: make(chan struct{}), quit: make(chan struct{})}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	s.url = s.srv.URL
	return s
}

func (s *stub) close() {
	s.once.Do(func() { close(s.quit) })
	s.srv.CloseClientConnections()
	s.srv.Close()
}

func (s *stub) count() (int, map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := map[string]int{}
	for k, v := range s.calls {
		m[k] = v
	}
	return s.total, m
}

func (s *stub) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total, s.calls = 0, map[string]int{}
}

func (s *stub) serve(rw http.ResponseWriter, r *http.Request) {
	folderName, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	chat, openai := path == "api/chat", path == "v1/chat/completions"
	if !chat && !openai {
		// the model lists a run reads before it sends anything: Ollama's tags, an
		// OpenAI-compatible list, and no LM Studio list (this stub is not one)
		switch path {
		case "api/v1/models":
			http.NotFound(rw, r)
		case "v1/models":
			json.NewEncoder(rw).Encode(map[string]any{"data": []map[string]string{{"id": "m1"}, {"id": "m2"}}})
		default:
			json.NewEncoder(rw).Encode(map[string]any{"models": []map[string]string{{"name": "m1", "model": "m1"}, {"name": "m2", "model": "m2"}}})
		}
		return
	}
	_, _ = io.Copy(io.Discard, r.Body)
	s.mu.Lock()
	s.total++
	n := s.total
	s.calls[folderName]++
	hold := s.holdFor == folderName && s.calls[folderName] == 1
	mode, answer, delay, barrier := s.mode, s.answer, s.delay, s.barrier
	if barrier > 0 && n == barrier {
		close(s.arrived)
	}
	s.mu.Unlock()
	wait := func(c <-chan struct{}) bool {
		select {
		case <-c:
			return true
		case <-r.Context().Done():
		case <-s.quit:
		}
		return false
	}
	if hold {
		close(s.holding)
		if !wait(s.release) {
			return
		}
	}
	if barrier > 0 && !wait(s.arrived) {
		return
	}
	if delay > 0 {
		time.Sleep(delay)
	}
	text := "ok"
	if answer != "" {
		text = strings.ReplaceAll(answer, "%d", strconv.Itoa(n))
	}
	switch mode {
	case "provider-down":
		http.Error(rw, "down", http.StatusServiceUnavailable)
		return
	case "item-failure":
		text = ""
	case "timeout":
		select {
		case <-r.Context().Done():
		case <-s.quit:
		case <-time.After(5 * time.Second):
		}
		return
	}
	msg := map[string]string{"role": "assistant", "content": text}
	if openai {
		json.NewEncoder(rw).Encode(map[string]any{"choices": []map[string]any{{"message": msg, "finish_reason": "stop"}}})
		return
	}
	json.NewEncoder(rw).Encode(map[string]any{"message": msg})
}

// ---- small helpers for the steps ----

func within(got int, want string) error {
	if lo, hi, ok := strings.Cut(want, ".."); ok {
		a, e1 := strconv.Atoi(lo)
		b, e2 := strconv.Atoi(hi)
		if e1 != nil || e2 != nil || got < a || got > b {
			return fmt.Errorf("got %d, want %s", got, want)
		}
		return nil
	}
	n, err := strconv.Atoi(want)
	if err != nil {
		return fmt.Errorf("cell %q is not decided", want)
	}
	if got != n {
		return fmt.Errorf("got %d, want %d", got, n)
	}
	return nil
}

func (w *world) procLog() string {
	var b strings.Builder
	if w.row["matrix"] != "" {
		fmt.Fprintf(&b, "row factors: companions=%d death=%s %v\n", len(w.compProcs), w.death, w.row)
	}
	for _, p := range w.procs {
		select {
		case <-p.done:
			if p.code != 0 && !p.killed {
				fmt.Fprintf(&b, "$ %v (exit %d)\n%s", p.cmd.Args[1:], p.code, p.out.String())
			}
		default:
		}
	}
	for _, p := range w.lastRuns {
		fmt.Fprintf(&b, "$ %v (exit %d)\n%s", p.cmd.Args[1:], p.code, p.out.String())
	}
	return b.String()
}

var errSkip = godog.ErrSkip

func (w *world) skipf(reason string) error {
	w.skip = reason
	return errSkip
}

func onWindows() bool { return runtime.GOOS == "windows" }

func unprivileged() bool { return os.Geteuid() != 0 }

func sorted[T ~string](s []T) []T { slices.Sort(s); return s }
