package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/store"
)

// The stress tests start real OS processes: they re-execute this test binary
// as code-index (CODE_INDEX_TEST_CLI=1, see TestMain) against one repository,
// the way hooks of several sessions do: automatic runs after edits, manual
// indexing with embeddings, searches, vacuum, stats, while files change, and
// kill processes at random (Process.Kill, no cleanup, as a hook that hits its
// time limit or a closed terminal does). Afterwards a catch-up run must leave
// an index that passes SQLite's and FTS5's integrity checks, matches the
// files on disk and holds one vector for every embedded chunk.
//
// Short mode runs a few seconds in every test run; CODE_INDEX_STRESS_SECS
// sets the length of the window, CODE_INDEX_STRESS_SEED the seed of the
// random choices.
const (
	stressHoldConvertEnv = "CODE_INDEX_STRESS_HOLD_CONVERT"
	stressSecsEnv        = "CODE_INDEX_STRESS_SECS"
	stressSeedEnv        = "CODE_INDEX_STRESS_SEED"
)

func init() {
	// A child with CODE_INDEX_STRESS_HOLD_CONVERT=FILE stops inside the vec0
	// conversion, just before its COMMIT, and announces it by writing FILE.
	stressChildSetup = append(stressChildSetup, func() {
		if f := os.Getenv(stressHoldConvertEnv); f != "" {
			store.BeforeVecConvertCommit = func() {
				os.WriteFile(f, []byte("holding"), 0o600)
				for {
					time.Sleep(time.Hour) // until the test kills this process
				}
			}
		}
	})
}

// stressChildSetup runs in a re-executed CLI before main (see TestMain).
var stressChildSetup []func()

type stressProc struct {
	role   string
	args   []string
	cmd    *exec.Cmd
	out    bytes.Buffer
	killed atomic.Bool
	done   chan struct{}
	code   int
}

type stressRun struct {
	t     *testing.T
	e     env
	mu    sync.Mutex
	procs []*stressProc
	kills atomic.Int64
	fails []string
	rng   *rand.Rand
}

func (r *stressRun) fail(format string, a ...any) {
	r.mu.Lock()
	r.fails = append(r.fails, fmt.Sprintf(format, a...))
	r.mu.Unlock()
}

func (r *stressRun) spawn(role, stdin string, extraEnv []string, args ...string) *stressProc {
	p := &stressProc{role: role, args: args, done: make(chan struct{})}
	p.cmd = exec.Command(os.Args[0], args...)
	p.cmd.Env = append(append(os.Environ(), "CODE_INDEX_TEST_CLI=1"), extraEnv...)
	p.cmd.Stdin = strings.NewReader(stdin)
	p.cmd.Stdout, p.cmd.Stderr = &p.out, &p.out
	if err := p.cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	r.procs = append(r.procs, p)
	r.mu.Unlock()
	go func() {
		err := p.cmd.Wait()
		if ee, ok := err.(*exec.ExitError); ok {
			p.code = ee.ExitCode()
		}
		close(p.done)
	}()
	return p
}

func (r *stressRun) kill(p *stressProc) {
	select {
	case <-p.done:
		return
	default:
	}
	if p.cmd.Process.Kill() == nil {
		p.killed.Store(true)
		r.kills.Add(1)
	}
}

// stressBad are the messages that mean the storage engine or the index broke.
var stressBad = regexp.MustCompile(`(?i)SQL logic error|malformed|corrupt|database is locked|disk image|SQLITE_BUSY|BUSY_SNAPSHOT|duplicate column|panic:|no such table|no such column|vec0 vector table|not a database|constraint failed|readonly database`)

// stressNotYet is the refusal of a read command (read-only open, no migration) that meets an index
// whose schema is not complete yet; it says what to do and breaks nothing.
var stressNotYet = regexp.MustCompile(`(?s)cannot read the index at .*not readable as a current index: sqlite3: (SQL logic error: no such (table|column)|database schema has changed: no such (table|column)).*run .code-index index.`)

// check inspects a process that ended without being killed: only a failure
// that names a busy run or lock is expected, anything else fails the test.
func (r *stressRun) check(p *stressProc) {
	out := p.out.String()
	if p.code == 1 && stressNotYet.MatchString(out) && !p.killed.Load() {
		return // a read-only command that came before the first index run finished the schema: the designed refusal
	}
	if m := stressBad.FindString(out); m != "" && !p.killed.Load() {
		r.fail("%s %v printed %q: %s", p.role, p.args, m, tail(out, 600))
		return
	}
	if p.code != 0 && !p.killed.Load() && !expectedBusy(out) {
		r.fail("%s %v exited %d: %s", p.role, p.args, p.code, tail(out, 600))
	}
}

// expectedBusy: a run that finds another run holding its lock says so and fails; a
// vacuum cannot checkpoint under readers; a vector search has nothing to search
// while a forced run has every chunk pending; a read of a repository whose first
// index run has not created the file yet says there is no index.
func expectedBusy(out string) bool {
	for _, s := range []string{"another", "in progress", "holds the lock", "locked by", "checkpoint failed (busy", "no embeddings stored yet", "no index for"} {
		if strings.Contains(out, s) {
			return true
		}
	}
	return false
}

func tail(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

func (r *stressRun) waitAll(timeout time.Duration) {
	deadline := time.After(timeout)
	r.mu.Lock()
	procs := append([]*stressProc{}, r.procs...)
	r.mu.Unlock()
	for _, p := range procs {
		select {
		case <-p.done:
		case <-deadline:
			r.fail("%s %v still running after %s", p.role, p.args, timeout)
			r.kill(p)
			<-p.done
		}
		r.check(p)
	}
}

var fnLine = regexp.MustCompile(`(?m)^function\s+([\w-]+)`)

// diskFunctions are the functions the fixture files define right now.
func diskFunctions(t *testing.T, root string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.Contains(p, string(filepath.Separator)+".index"+string(filepath.Separator)) {
			return nil
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".ps1", ".psm1", ".psd1":
			b, _ := os.ReadFile(p)
			for _, m := range fnLine.FindAllStringSubmatch(string(b), -1) {
				out[m[1]] = true
			}
		}
		return nil
	})
	return out
}

func stressWindow() time.Duration {
	if s := os.Getenv(stressSecsEnv); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return 8 * time.Second
}

func stressSeed(t *testing.T) int64 {
	seed := time.Now().UnixNano()
	if s := os.Getenv(stressSeedEnv); s != "" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			seed = n
		}
	}
	t.Logf("seed %d (CODE_INDEX_STRESS_SEED)", seed)
	return seed
}

func newStressRun(t *testing.T, dims int, lspDelayMS int) (*stressRun, *embedtest.Server) {
	t.Helper()
	emb := embedtest.New(dims, "fake")
	t.Cleanup(emb.Close)
	e := setupOpts(t, emb.URL, "initdelay="+strconv.Itoa(lspDelayMS))
	if dims != 64 {
		patchConfig(t, e, map[string]any{"embed": map[string]any{"provider": "ollama", "base_url": emb.URL, "model": "fake", "dims": dims, "doc_prefix": "", "query_prefix": ""}})
	}
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto_debounce_ms": 1, "auto_embed": true}})
	return &stressRun{t: t, e: e, rng: rand.New(rand.NewSource(stressSeed(t)))}, emb
}

// TestStressParallelHooksAndKills: several sessions edit and index one
// repository at once while processes are killed at random.
func TestStressParallelHooksAndKills(t *testing.T) {
	if os.Getenv(stressSecsEnv) == "" && testing.Short() {
		t.Skip("-short; starts many processes")
	}
	r, _ := newStressRun(t, 64, 150)
	defer r.reportOnFailure()
	if code, out, errw, _ := reexec(t, "", "index", "--embed", "--quiet"); code != 0 {
		t.Fatalf("first index: %d %s %s", code, out, errw)
	}
	window := stressWindow()
	end := time.Now().Add(window)
	files := []string{filepath.Join(r.e.root, "Widgets", "Widgets.psm1"), filepath.Join(r.e.root, "lib.ps1"), filepath.Join(r.e.root, "main.ps1")}

	// editors: append, rewrite and shrink the fixture files
	var seq atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rng := rand.New(rand.NewSource(r.rng.Int63()))
		orig := map[string][]byte{}
		for _, f := range files {
			orig[f], _ = os.ReadFile(f)
		}
		for time.Now().Before(end) {
			f := files[rng.Intn(len(files))]
			switch rng.Intn(4) {
			case 0: // back to the original text
				os.WriteFile(f, orig[f], 0o644)
			default:
				h, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0o644)
				if err == nil {
					fmt.Fprintf(h, "\nfunction Get-Stress%d {\n    'x%d'\n}\n", seq.Add(1), rng.Intn(1000))
					h.Close()
				}
			}
			time.Sleep(time.Duration(30+rng.Intn(120)) * time.Millisecond)
		}
	}()

	// workers: each runs one process after another, some of them killed
	const workers = 6
	for w := 0; w < workers; w++ {
		wg.Add(1)
		seed := r.rng.Int63()
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			for time.Now().Before(end) {
				var p *stressProc
				switch n := rng.Intn(100); {
				case n < 45:
					f := files[rng.Intn(len(files))]
					in := hookJSON(t, map[string]any{"cwd": r.e.root, "hook_event_name": "PostToolUse", "tool_name": "Edit", "tool_input": map[string]any{"file_path": f}})
					p = r.spawn("hook", in, nil, "index", "--hook", "--stdin-hook")
				case n < 58:
					p = r.spawn("index", "", nil, "index", "--embed", "--quiet")
				case n < 66:
					p = r.spawn("sweep", "", nil, "sweep", "--embed", "--quiet")
				case n < 88:
					mode := []string{"vector", "hybrid", "fts", "auto"}[rng.Intn(4)]
					q := []string{"Get-Widget", "widget gizmo", "Get-Stress" + strconv.Itoa(rng.Intn(50)), "lock"}[rng.Intn(4)]
					p = r.spawn("search", "", nil, "search", q, "--mode", mode, "--json")
				case n < 93:
					p = r.spawn("vacuum", "", nil, "vacuum")
				case n < 97:
					p = r.spawn("stats", "", nil, "stats")
				default:
					p = r.spawn("force", "", nil, "index", "--force", "--embed", "--quiet")
				}
				if rng.Intn(100) < 40 {
					delay := time.Duration(rng.Intn(400)) * time.Millisecond
					if rng.Intn(3) == 0 {
						delay = time.Duration(rng.Intn(15)) * time.Millisecond
					}
					select {
					case <-time.After(delay):
						r.kill(p)
					case <-p.done:
					}
				}
				select {
				case <-p.done:
				case <-time.After(90 * time.Second):
					r.fail("%s %v ran for 90 s", p.role, p.args)
					r.kill(p)
					<-p.done
				}
			}
		}()
	}
	wg.Wait()
	r.waitAll(2 * time.Minute)
	t.Logf("%d processes, %d killed", len(r.procs), r.kills.Load())
	r.catchUpAndVerify(true)
}

// catchUpAndVerify runs the catch-up (nothing else is running) and checks the
// index.
func (r *stressRun) catchUpAndVerify(compareDisk bool) {
	t := r.t
	t.Helper()
	// the catch-up: the changes the killed runs missed, then the missing embeddings
	for i := 0; i < 3; i++ {
		code, out, errw, _ := reexec(t, "", "index", "--embed", "--quiet")
		if code != 0 {
			r.fail("catch-up index %d: %d %s %s", i, code, out, errw)
		}
		if m := stressBad.FindString(out + errw); m != "" {
			r.fail("catch-up index printed %q: %s %s", m, out, errw)
		}
	}
	st, err := store.Open(r.e.dbPath)
	if err != nil {
		t.Fatalf("open after the stress: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	db := st.DB()
	var res string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&res); err != nil || res != "ok" {
		r.fail("integrity_check: %q %v", res, err)
	}
	for _, tb := range []string{"chunk_fts", "name_fts", "summary_fts", "body_fts"} {
		if err := store.FTSCommand(ctx, db, tb, "integrity-check"); err != nil {
			r.fail("%v", err)
		}
	}
	var fk int
	if rows, err := db.Query(`PRAGMA foreign_key_check`); err == nil {
		for rows.Next() {
			fk++
		}
		rows.Close()
	}
	if fk != 0 {
		r.fail("foreign_key_check: %d violations", fk)
	}
	if compareDisk {
		want := diskFunctions(t, r.e.root)
		got := map[string]bool{}
		rows, err := db.Query(`SELECT name FROM symbols WHERE kind = 'function'`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var n string
			rows.Scan(&n)
			got[n] = true
		}
		rows.Close()
		var missing, extra []string
		for n := range want {
			if !got[n] {
				missing = append(missing, n)
			}
		}
		for n := range got {
			if !want[n] {
				extra = append(extra, n)
			}
		}
		sort.Strings(missing)
		sort.Strings(extra)
		if len(missing)+len(extra) > 0 {
			r.fail("index and disk differ after the catch-up: missing %v, extra %v", missing, extra)
		}
		var dup int
		db.QueryRow(`SELECT count(*) FROM (SELECT qualified_name, file_id, count(*) c FROM symbols WHERE kind='function' GROUP BY 1,2 HAVING c > 1)`).Scan(&dup)
		if dup != 0 {
			r.fail("%d functions are indexed twice", dup)
		}
	}
	// vectors: one per embedded chunk, none without a chunk, none for a pending one
	var chunks, embedded, pending, vecs, orphans, noVec int
	db.QueryRow(`SELECT count(*) FROM chunks`).Scan(&chunks)
	db.QueryRow(`SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`).Scan(&embedded)
	db.QueryRow(`SELECT count(*) FROM chunks WHERE embedded_at IS NULL`).Scan(&pending)
	db.QueryRow(`SELECT count(*) FROM chunk_vec`).Scan(&vecs)
	db.QueryRow(`SELECT count(*) FROM chunk_vec WHERE rowid NOT IN (SELECT id FROM chunks)`).Scan(&orphans)
	db.QueryRow(`SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed' AND id NOT IN (SELECT rowid FROM chunk_vec)`).Scan(&noVec)
	if chunks == 0 || pending != 0 || noVec != 0 || (compareDisk && (orphans != 0 || vecs != embedded)) {
		r.fail("vectors: %d chunks, %d embedded, %d pending, %d vectors, %d orphan vectors, %d embedded chunks without a vector", chunks, embedded, pending, vecs, orphans, noVec)
	}
	var stash int
	db.QueryRow(`SELECT count(*) FROM vec_stash`).Scan(&stash)
	if compareDisk && stash != 0 {
		r.fail("%d stashed vectors left", stash)
	}
	r.reportOnFailure()
	if len(r.fails) > 0 {
		t.FailNow()
	}
}

func (r *stressRun) reportOnFailure() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.fails) == 0 {
		return
	}
	for _, f := range r.fails {
		r.t.Errorf("%s", f)
	}
	r.fails = nil
}

// vecSnapshot is the vectors of the index by rowid as "sha256 kind lang".
func vecSnapshot(t *testing.T, db, table string) map[int64]string {
	t.Helper()
	ro, err := store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	m := map[int64]string{}
	err = store.ScanVectors(context.Background(), ro.DB(), table, store.VecFilter{Meta: true}, func(r *store.VecRow) error {
		s := sha256.Sum256(r.Embedding)
		m[r.ID] = fmt.Sprintf("%s %s %s", hex.EncodeToString(s[:]), r.Kind, r.Lang)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TestStressLegacyConversionKilled: an index of v3.1.1 (vec0 vector tables)
// meets several first opens at once while the process converting it is killed
// just before its COMMIT. Nothing may be lost: the conversion rolls back, the
// next open converts, every vector of the old index is kept, and the processes
// that waited for it do not fail.
func TestStressLegacyConversionKilled(t *testing.T) {
	if os.Getenv(stressSecsEnv) == "" && testing.Short() {
		t.Skip("-short; starts many processes")
	}
	fixture, err := filepath.Abs(filepath.Join("..", "..", "internal", "store", "testdata", "legacy-vec0-multi.db.gz")) // before setup changes directory
	if err != nil {
		t.Fatal(err)
	}
	r, _ := newStressRun(t, 4, 0)
	defer r.reportOnFailure()
	in, err := os.Open(fixture)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(in)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(r.e.dbPath), 0o700)
	out, err := os.Create(r.e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, zr); err != nil {
		t.Fatal(err)
	}
	out.Close()
	in.Close()
	beforeChunks := vecSnapshot(t, r.e.dbPath, "chunk_vec")
	beforeSummaries := vecSnapshot(t, r.e.dbPath, "summary_vec")
	if l, _ := layoutOf(t, r.e.dbPath); l != store.VecLegacy || len(beforeChunks) != 1880 {
		t.Fatalf("fixture: layout %v, %d vectors", l, len(beforeChunks))
	}

	flag := filepath.Join(t.TempDir(), "holding")
	holder := r.spawn("holder", "", []string{stressHoldConvertEnv + "=" + flag}, "index", "--quiet")
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(flag); err == nil {
			break
		}
		if time.Now().After(deadline) {
			r.kill(holder)
			<-holder.done
			t.Fatalf("the converting process never reached its COMMIT: %s", holder.out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	// the other first opens start while the conversion holds the write lock
	var others []*stressProc
	for i := 0; i < 3; i++ {
		others = append(others, r.spawn("index", "", nil, "index", "--embed", "--quiet"))
		in := hookJSON(t, map[string]any{"cwd": r.e.root, "hook_event_name": "SessionStart"})
		others = append(others, r.spawn("hook", in, nil, "index", "--hook", "--stdin-hook"))
	}
	others = append(others, r.spawn("search", "", nil, "search", "Get-Widget", "--mode", "fts", "--json"), r.spawn("stats", "", nil, "stats"))
	time.Sleep(700 * time.Millisecond)
	r.kill(holder)
	<-holder.done
	r.waitAll(3 * time.Minute)
	_ = others
	if l, _ := layoutOf(t, r.e.dbPath); l != store.VecTable {
		// a hook that exited early may have left it: one more open converts
		reexec(t, "", "stats")
	}
	if l, _ := layoutOf(t, r.e.dbPath); l != store.VecTable {
		r.fail("layout %v after the processes ended", l)
	}
	afterChunks := vecSnapshot(t, r.e.dbPath, "chunk_vec")
	afterSummaries := vecSnapshot(t, r.e.dbPath, "summary_vec")
	// a vector is replaced when a new chunk of the repository takes its rowid (the old rows belong to no chunk)
	chunkIDs := map[int64]bool{}
	if ro, err := store.OpenReadOnly(r.e.dbPath); err == nil {
		rows, _ := ro.DB().Query(`SELECT id FROM chunks`)
		for rows != nil && rows.Next() {
			var id int64
			rows.Scan(&id)
			chunkIDs[id] = true
		}
		if rows != nil {
			rows.Close()
		}
		ro.Close()
	}
	for id, v := range beforeChunks {
		if !chunkIDs[id] && afterChunks[id] != v {
			r.fail("chunk vector %d of the old index changed or was lost", id)
			break
		}
	}
	for id, v := range beforeSummaries {
		if afterSummaries[id] != v {
			r.fail("summary vector %d of the old index changed or was lost", id)
			break
		}
	}
	if len(afterChunks) != len(beforeChunks) || len(afterSummaries) != len(beforeSummaries) {
		r.fail("vectors: %d -> %d chunk, %d -> %d summary", len(beforeChunks), len(afterChunks), len(beforeSummaries), len(afterSummaries))
	}
	r.reportOnFailure()
	r.catchUpAndVerify(false)
	t.Logf("%d chunk vectors, %d summary vectors kept; %d processes, %d killed", len(afterChunks), len(afterSummaries), len(r.procs), r.kills.Load())
}

func layoutOf(t *testing.T, db string) (store.VecLayout, error) {
	t.Helper()
	ro, err := store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	return store.VecTableLayout(context.Background(), ro.DB(), "chunk_vec")
}

// TestStressFirstOpens: many processes open a repository that has no index yet
// at the same moment (the first hook of several sessions, a manual run), three
// times over with a new index each round. They race on creating the file,
// switching it to WAL and migrating it; none may fail on the storage layer.
func TestStressFirstOpens(t *testing.T) {
	if os.Getenv(stressSecsEnv) == "" && testing.Short() {
		t.Skip("-short; starts many processes")
	}
	r, _ := newStressRun(t, 64, 0)
	defer r.reportOnFailure()
	for round := 0; round < 3; round++ {
		os.RemoveAll(filepath.Join(r.e.root, ".index"))
		var ps []*stressProc
		for i := 0; i < 10; i++ {
			ps = append(ps, r.spawn("index", "", nil, "index", "--embed", "--quiet"))
			if i%3 == 0 {
				ps = append(ps, r.spawn("stats", "", nil, "stats", "--brief"))
			}
		}
		for _, p := range ps {
			<-p.done
		}
		ok := 0
		for _, p := range ps {
			if p.role == "index" && p.code == 0 {
				ok++
			}
		}
		if ok == 0 {
			r.fail("round %d: no index run succeeded", round)
		}
	}
	r.waitAll(2 * time.Minute)
	r.catchUpAndVerify(true)
}
