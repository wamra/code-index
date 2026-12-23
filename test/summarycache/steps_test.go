package summarycache_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

func (w *world) register(sc *godog.ScenarioContext) {
	given := func(expr string, f any) { sc.Step("^"+expr+"$", f) }

	// ---- background ----
	given(`a scratch home folder with no code-index state`, func() error {
		if w.skip != "" {
			return errSkip
		}
		return w.start()
	})
	given(`the cache path is set to "cache\.db" in a scratch folder on local disk`, func() error { return nil })
	given(`a summarizer stub that counts the requests it receives, can hold a request open and answers as each scenario says`, func() error { return nil })
	given(`the configured summarizer fingerprint is "stub\|m1\|p1"`, func() error { return nil })
	given(`summarize\.enabled is true with no daily cap, no per-run limit and no time budget`, func() error { return nil })
	given(`embedding is off, so no chunk is waiting to be embedded`, func() error { return nil })
	given(`every database check opens a fresh connection`, func() error { return nil })

	// ---- fixtures ----
	given(`folder "(\w+)" is indexed and holds 1 pending item of kind "([^"]+)" with no summary`, w.folderWithKind)
	given(`folder "(\w+)" is indexed and holds (\d+) pending items? with no summary`, func(name string, n int) error {
		w.kinds, w.items = []string{"function"}, four()[:n]
		return w.indexed(name, w.items)
	})
	given(`cache\.db holds 1 row for that item's content key under "stub\|m1\|p1" with text "([^"]+)"`, w.rowForItem)
	given(`cache\.db is in state "(\w+)"`, func(state string) error {
		switch state {
		case "empty":
			return w.emptyCache()
		case "missing":
			return nil
		}
		return fmt.Errorf("unknown state %q", state)
	})
	given(`the summarizer stub answers every request with text "([^"]+)"`, func(t string) error { w.stub.answer = t; return nil })
	given(`the summarizer stub answers every request with "([^"<]+)"(?: after (\d+) ms)?`, func(mode, ms string) error {
		if mode != "<model>" {
			w.setModel(mode)
		}
		if ms != "" {
			n, _ := strconv.Atoi(ms)
			w.stub.delay = time.Duration(n) * time.Millisecond
		}
		return nil
	})
	given(`folder "(\w+)" holds 4 items summarized through the cache under "stub\|m1\|p1"`, func(name string) error {
		w.kinds, w.items = []string{"function"}, []item{fn("N.A"), fn("N.B"), fn("N.C"), {"struct", "N.S", "struct S", "A thing.", "  int x"}}
		for i := range w.items[:3] {
			w.items[i].kind = "method"
		}
		if err := w.indexed(name, w.items); err != nil {
			return err
		}
		return w.mustRun(name, nil, "summarize")
	})
	given(`folder "(\w+)" is a git checkout with 4 items summarized through the cache under "stub\|m1\|p1"`, func(name string) error {
		w.kinds, w.items = []string{"function"}, four()
		if err := w.indexed(name, w.items); err != nil {
			return err
		}
		root := w.folders[name].root
		if err := git(root, "add", "items.bdd"); err != nil {
			return err
		}
		if err := git(root, "commit", "-qm", "items"); err != nil {
			return err
		}
		return w.mustRun(name, nil, "summarize")
	})
	given(`the summarizer stub request count is reset to 0`, func() { w.stub.reset() })

	// ---- source changes ----
	given(`the source in "(\w+)" is changed by "([^"]+)"`, w.change)
	given(`a git worktree "(\w+)" of "(\w+)" is added at the same commit`, func(wt, main string) error {
		root := filepath.Join(w.dir, "folders", wt)
		if err := git(w.folders[main].root, "worktree", "add", "-q", "-b", wt, root); err != nil {
			return err
		}
		w.folders[wt] = &folder{root}
		return nil
	})
	given(`(\d+) of the 4 items are edited in "(\w+)"`, func(n int, name string) error {
		items := four()
		for i := range items[:n] {
			items[i].body += " + 1"
		}
		return w.write(name, source(items))
	})
	given(`the branch of "(\w+)" is rebased onto and fast-forwarded into "(\w+)"`, func(wt, main string) error {
		root := w.folders[wt].root
		if err := git(root, "commit", "-q", "--allow-empty", "-am", "edit"); err != nil {
			return err
		}
		return git(w.folders[main].root, "merge", "-q", "--ff-only", wt)
	})
	given(`the code of (\d+) of the 4 items is deleted in "(\w+)"`, func(n int, name string) error {
		return w.write(name, source(w.items[:4-n]))
	})
	given(`the deleted code is restored in "(\w+)"`, func(name string) error { return w.write(name, source(w.items)) })
	given(`the configured summarizer fingerprint becomes "([^"]+)"`, func(fp string) error {
		w.fingerprint = realFP(fp)
		w.extraEnv = nil
		parts := strings.Split(w.fingerprint, "|")
		if parts[2] != "p1" {
			w.extraEnv = []string{"CODE_INDEX_BDD_PROMPT_VERSION=" + parts[2]}
		}
		return w.writeConfig()
	})

	// ---- runs ----
	given(`"code-index (index|summarize)( --force)?" runs in folder "(\w+)" until it exits`, func(cmd, force, name string) error {
		if w.isMatrix() {
			return w.matrixRun(cmd, name)
		}
		args := []string{cmd}
		if force != "" {
			args = append(args, "--force")
		}
		args = append(args, w.sumArgs...)
		if s, err := w.snap(); err == nil {
			w.before = s
		}
		p, err := w.run(name, nil, args...)
		w.lastRuns = []*proc{p}
		return err
	})

	// ---- results ----
	given(`the exit code of the run in "(\w+)" is (\d+|open\(OQ-\d+\))`, func(_ string, code string) error {
		return w.fail(within(w.last().code, code))
	})
	given(`the exit code of the backfill is (\S+)`, func(code string) error { return w.fail(within(w.last().code, code)) })
	given(`the exit code of every(?: catch-up)? run is 0`, func() error {
		for _, p := range w.lastRuns {
			if p.code != 0 {
				return w.fail(fmt.Errorf("exit %d\n%s", p.code, p.out.String()))
			}
		}
		if len(w.lastRuns) == 0 {
			return errors.New("no run")
		}
		return nil
	})
	given(`the summarizer stub received (\d+(?:\.\.\d+)?) requests? in total`, func(want string) error {
		n, _ := w.stub.count()
		return w.fail(within(n, want))
	})
	given(`the summarizer stub received at least (\d+) requests in total`, func(min int) error {
		if n, _ := w.stub.count(); n < min {
			return fmt.Errorf("got %d", n)
		}
		return nil
	})
	given(`the summarizer stub received 0 requests from the run in "(\w+)"`, func(name string) error {
		_, by := w.stub.count()
		return w.fail(within(by[name], "0"))
	})
	given(`the folder db of "(\w+)" holds (\S+) ok summaries(?: with fingerprint "([^"]+)")?`, func(name, want, fp string) error {
		q, args := `SELECT count(*) FROM summaries WHERE status = 'ok'`, []any{}
		if fp != "" {
			q, args = q+` AND fingerprint = ?`, []any{realFP(fp)}
		}
		n, err := scalar[int](w.dbPath(name), q, args...)
		if err != nil {
			return err
		}
		if fts, err := scalar[int](w.dbPath(name), `SELECT count(*) FROM summary_fts`); err != nil || (fp == "" && fts != n) {
			return fmt.Errorf("summary_fts has %d rows for %d summaries (%v)", fts, n, err)
		}
		return w.fail(within(n, want))
	})
	given(`the folder db of every folder holds (\d+) ok summaries`, func(want string) error {
		return w.eachFolder(func(name string) error {
			n, err := scalar[int](w.dbPath(name), `SELECT count(*) FROM summaries WHERE status = 'ok'`)
			if err != nil {
				return err
			}
			return w.fail(within(n, want))
		})
	})
	given(`every folder db holds (\d+) ok summaries`, func(want string) error {
		return w.eachFolder(func(name string) error {
			n, err := scalar[int](w.dbPath(name), `SELECT count(*) FROM summaries WHERE status = 'ok'`)
			if err != nil {
				return err
			}
			return within(n, want)
		})
	})
	given(`the folder db of "(\w+)" holds (\d+) summaries in any status`, func(name, want string) error {
		n, err := scalar[int](w.dbPath(name), `SELECT count(*) FROM summaries`)
		if err != nil {
			return err
		}
		return w.fail(within(n, want))
	})
	given(`the summary of the item in the folder db of "(\w+)" has text "([^"]+)" and fingerprint "([^"]+)"`, func(name, text, fp string) error {
		got, err := scalar[string](w.dbPath(name), `SELECT text || '#' || fingerprint FROM summaries WHERE status = 'ok'`)
		if err != nil {
			return w.fail(err)
		}
		if want := text + "#" + realFP(fp); got != want {
			return fmt.Errorf("got %q, want %q", got, want)
		}
		return nil
	})
	given(`cache\.db holds (\S+) rows for the configured fingerprint(?: after the holder rolls back)?`, func(want string) error {
		return w.cacheRows(w.fingerprint, want)
	})
	given(`cache\.db holds (\d+) rows under fingerprint "([^"]+)"`, func(want, fp string) error { return w.cacheRows(realFP(fp), want) })
	given(`cache\.db holds (\d+) rows in total`, func(want string) error { return w.cacheRows("", want) })
	given(`the cache row of the item has the same content key, text "([^"]+)" and fingerprint "([^"]+)"`, func(text, fp string) error {
		s, err := w.snap()
		if err != nil {
			return err
		}
		key, err := scalar[string](w.dbPath("F"), `SELECT content_key FROM summaries WHERE status = 'ok'`)
		if err != nil {
			return err
		}
		for _, r := range s.rows {
			if r.key == key && r.text == text && r.fp == realFP(fp) {
				return nil
			}
		}
		return fmt.Errorf("no such row in %v", s.rows)
	})
	given(`the cache integrity check on a fresh connection is "([^"]+)"`, w.cacheCheck)
	given(`the folder db integrity check on a fresh connection returns "ok"(?: for every folder)?`, func() error {
		return w.eachFolder(w.folderCheck)
	})
	given(`the cache rows that existed before the run are "([^"]+)"`, w.priorRows)

	// ---- concurrency ----
	given(`(\d+) folders "G1"\.\."G\d+" are indexed and each holds the same (\d+) pending items?`, func(n, items int) error {
		w.kinds, w.items = []string{"function"}, four()[:items]
		for i := 1; i <= n; i++ {
			name := fmt.Sprintf("G%d", i)
			if err := w.indexed(name, w.items); err != nil {
				return err
			}
			w.group = append(w.group, name)
		}
		return nil
	})
	given(`the summarizer stub holds every request until it has received (\d+) requests, then answers request i with text "T-i"`, func(n int) {
		w.stub.barrier, w.stub.answer = n, "T-%d"
	})
	given(`"code-index summarize" runs in all (\d+) folders at the same time until every run exits`, func(int) error {
		w.lastRuns = nil
		for _, name := range w.group {
			p, err := w.startIn(name, nil, "summarize")
			if err != nil {
				return err
			}
			w.lastRuns = append(w.lastRuns, p)
		}
		for _, p := range w.lastRuns {
			p.wait()
		}
		return nil
	})
	given(`the text of that cache row is one of "T-1"\.\."T-(\d+)"`, func(n int) error {
		s, err := w.snap()
		if err != nil || len(s.rows) != 1 {
			return fmt.Errorf("rows %v %v", s.rows, err)
		}
		if i, err := strconv.Atoi(strings.TrimPrefix(s.rows[0].text, "T-")); err != nil || i < 1 || i > n {
			return fmt.Errorf("text %q", s.rows[0].text)
		}
		return nil
	})
	given(`"PRAGMA journal_mode" on cache\.db returns "wal"`, func() error {
		m, err := scalar[string](w.cachePath, `PRAGMA journal_mode`)
		if err == nil && m != "wal" {
			err = fmt.Errorf("journal_mode %q", m)
		}
		return err
	})

	// ---- no transaction across a call ----
	given(`the summarizer stub holds the request from "(\w+)" for (\d+) seconds`, func(name string, s int) {
		w.stub.holdFor, w.held = name, time.Duration(s)*time.Second
	})
	given(`"code-index summarize" starts in folder "(\w+)"`, w.startKillable)
	given(`the stub reports that it holds the request from "(\w+)"`, func(string) error {
		select {
		case <-w.stub.holding:
			w.heldSince = time.Now()
			return nil
		case <-time.After(30 * time.Second):
			return errors.New("no request: " + w.procLog())
		}
	})
	given(`a probe process runs "([^"]+)"`, w.probe)
	given(`the probe finishes within (\d+) seconds with no SQLITE_BUSY error`, func(s int) error {
		if w.probeTook > time.Duration(s)*time.Second || strings.Contains(w.probeOut, "error") {
			return fmt.Errorf("%v: %s", w.probeTook, w.probeOut)
		}
		return nil
	})
	given(`the probe result is "([^"]+)"`, func(want string) error {
		if w.probeOut != want {
			return fmt.Errorf("probe: %q", w.probeOut)
		}
		return nil
	})
	given(`the stub releases the request`, func() {
		time.Sleep(time.Until(w.heldSince.Add(w.held)))
		close(w.stub.release)
		w.lastRuns[0].wait()
	})

	// ---- backfill ----
	given(`(\d+) folders each hold 4 ok summaries under "stub\|m1\|p1" made before the cache existed`, func(n int) error {
		w.kinds = []string{"function"}
		for i := range n {
			w.group = append(w.group, fmt.Sprintf("B%d", i+1))
		}
		return nil
	})
	given(`the folders share (\d+) of their content keys`, func(shared int) error {
		for i, name := range w.group {
			items := four()
			for j := shared; j < 4; j++ {
				items[j] = fn(fmt.Sprintf("F%d_%d", i, j))
			}
			if err := w.oldSummaries(name, items); err != nil {
				return err
			}
		}
		return nil
	})
	given(`the cache backfill runs over those folders until it exits`, func() error {
		w.lastRuns = nil
		if s, err := w.snap(); err == nil {
			w.before = s // "kept" is judged against what was there when this run began
		}
		for _, name := range w.group {
			p, err := w.run(name, nil, "index")
			if err != nil {
				return err
			}
			w.lastRuns = append(w.lastRuns, p)
		}
		for _, p := range w.lastRuns {
			if p.code != 0 {
				w.lastRuns = []*proc{p}
				break
			}
		}
		return nil
	})

	// ---- busy, broken, missing ----
	given(`folder "(\w+)" is (not indexed yet and holds|indexed and holds) 4 (pending )?items`, func(name, how, _ string) error {
		w.kinds, w.items = []string{"function"}, four()
		if strings.HasPrefix(how, "not") {
			if err := w.writeConfig(); err != nil {
				return err
			}
			return w.newFolder(name, source(w.items))
		}
		return w.indexed(name, w.items)
	})
	given(`cache\.db holds (\d) rows for (?:\d of )?the (?:\d )?items of "(\w+)" under "([^"]+)"`, func(n int, _, fp string) error {
		keys, err := w.keys(w.items[:n])
		if err != nil {
			return err
		}
		return w.putRows(realFP(fp), "T-prior-%d", keys)
	})
	given(`cache\.db held 4 rows for the items of "\w+" before it was broken by "([^"]+)"`, w.breakCache)
	given(`the broken cache file is "([^"]+)"`, w.brokenIs)
	given(`a holder process keeps a write transaction open on cache\.db until the scenario ends`, func() error {
		if _, err := os.Stat(w.cachePath); err != nil {
			if err := w.emptyCache(); err != nil {
				return err
			}
		}
		return w.holdWrite()
	})
	given(`the cache location is "([^"]+)"`, func(loc string) error {
		switch loc {
		case "an existing folder with no cache.db":
			return os.MkdirAll(filepath.Dir(w.cachePath), 0o700)
		case "a folder path that does not exist yet":
			w.cachePath = filepath.Join(w.dir, "not", "there", "cache.db")
			return nil
		case "a folder the user cannot write to":
			if onWindows() || !unprivileged() {
				return w.skipf("an unwritable folder needs Unix permissions and a user other than root")
			}
			if err := os.MkdirAll(filepath.Dir(w.cachePath), 0o700); err != nil {
				return err
			}
			return os.Chmod(filepath.Dir(w.cachePath), 0o500)
		}
		return fmt.Errorf("unknown location %q", loc)
	})

	w.registerKill(sc)
	w.registerMatrix(sc)
	w.registerOpen(sc)
}

func (w *world) fail(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w\n%s", err, w.procLog())
}

func (w *world) last() *proc {
	if len(w.lastRuns) == 0 {
		return &proc{code: -99}
	}
	return w.lastRuns[0]
}

func (w *world) eachFolder(f func(string) error) error {
	for name := range w.folders {
		if strings.HasPrefix(name, "oracle") {
			continue
		}
		if _, err := os.Stat(w.dbPath(name)); err != nil {
			continue
		}
		if err := f(name); err != nil {
			return fmt.Errorf("folder %s: %w", name, err)
		}
	}
	return nil
}

func (w *world) folderCheck(name string) error {
	res, err := scalar[string](w.dbPath(name), `PRAGMA integrity_check`)
	if err == nil && res != "ok" {
		err = errors.New(res)
	}
	return err
}

func (w *world) indexed(name string, items []item) error {
	if err := w.writeConfig(); err != nil {
		return err
	}
	if err := w.newFolder(name, source(items)); err != nil {
		return err
	}
	// with the cache off, so that the fixture does not fill itself from it
	return w.mustRun(name, []string{"CODE_INDEX_SUMMARY_CACHE=off"}, "index")
}

// oldSummaries makes a folder with summaries no cache has seen.
func (w *world) oldSummaries(name string, items []item) error {
	if err := w.indexed(name, items); err != nil {
		return err
	}
	saved := w.stub.answer
	before, by := w.stub.count()
	if err := w.mustRun(name, []string{"CODE_INDEX_SUMMARY_CACHE=off"}, "summarize"); err != nil {
		return err
	}
	w.stub.mu.Lock()
	w.stub.total, w.stub.calls, w.stub.answer = before, by, saved
	w.stub.mu.Unlock()
	return nil
}

func (w *world) folderWithKind(name, kind string) error {
	it := item{kind, "Thing", kind + " Thing", "A thing.", "  body"}
	var files map[string]string
	switch kind {
	case "file chunk":
		w.kinds, files = []string{"chunk"}, map[string]string{"plain.bdd": "just a file\n"}
	case "property chunk":
		it.kind = "property"
		w.kinds, files = []string{"chunk"}, source([]item{it})
	default:
		w.kinds, files = []string{"function"}, source([]item{it})
	}
	if err := w.writeConfig(); err != nil {
		return err
	}
	if err := w.newFolder(name, files); err != nil {
		return err
	}
	if err := w.mustRun(name, []string{"CODE_INDEX_SUMMARY_CACHE=off"}, "index"); err != nil {
		return err
	}
	if kind == "property chunk" { // leave the property's chunk as the only item
		return execSQL(w.dbPath(name), `DELETE FROM chunks WHERE target_kind = 'file'`)
	}
	return nil
}

func (w *world) rowForItem(text string) error {
	q := `SELECT summary_key FROM symbols`
	if w.kinds[0] == "chunk" {
		q = `SELECT summary_key FROM chunks ORDER BY id LIMIT 1`
	}
	key, err := scalar[sql.NullString](w.dbPath("F"), q)
	if err != nil || !key.Valid {
		return fmt.Errorf("no key: %v", err)
	}
	return w.putRows(defaultFP, text, []string{key.String})
}

func (w *world) change(name, how string) error {
	items := append([]item(nil), w.items...)
	files := source(items)
	switch how {
	case "moving one method to another file":
		files = source(items[1:])
		files["other.bdd"] = items[0].text()
	case "inserting blank lines above one method":
		files["items.bdd"] = strings.Replace(files["items.bdd"], items[1].text(), "\n\n\n"+items[1].text(), 1)
	case "renaming the file that holds one method":
		if err := os.Remove(filepath.Join(w.folders[name].root, "items.bdd")); err != nil {
			return err
		}
		files = map[string]string{"renamed.bdd": files["items.bdd"]}
	case "editing the body of one method":
		items[0].body += " + 1"
		files = source(items)
	case "changing the signature of one method":
		items[0].sig = "func N.A(x int)"
		files = source(items)
	case "changing the doc comment of one method":
		items[0].doc = "Does something else."
		files = source(items)
	case "renaming one method (its qualified name)":
		items[0].name = "N.Renamed"
		files = source(items)
	case "turning one struct into a class (its kind)":
		items[3].kind = "class"
		files = source(items)
	default:
		return fmt.Errorf("unknown change %q", how)
	}
	return w.write(name, files)
}

func (w *world) cacheRows(fp, want string) error {
	if _, err := os.Stat(w.cachePath); errors.Is(err, os.ErrNotExist) {
		if want == "absent" || want == "0-or-absent" || want == "0" {
			return nil
		}
		return w.fail(fmt.Errorf("no cache file, want %s rows", want))
	}
	if want == "absent" {
		return errors.New("the cache file exists")
	}
	if want == "0-or-absent" {
		want = "0"
	}
	s, err := w.snap()
	if want == "untouched" {
		return w.untouched()
	}
	if err != nil {
		return w.fail(err)
	}
	seen := map[string]bool{}
	for _, r := range s.rows {
		if r.text == "" {
			return errors.New("a row with no text")
		}
		if seen[r.key+r.fp] {
			return errors.New("a key appears twice")
		}
		seen[r.key+r.fp] = true
	}
	return w.fail(within(s.count(fp), want))
}

func (w *world) cacheCheck(want string) error {
	if _, err := os.Stat(w.cachePath); errors.Is(err, os.ErrNotExist) {
		if want == "ok-or-absent" {
			return nil
		}
		return w.fail(errors.New("no cache file"))
	}
	switch want {
	case "untouched":
		return w.untouched()
	case "ok", "ok-or-absent":
		return w.withCopy(func(p string) error {
			res, err := scalar[string](p, `PRAGMA integrity_check`)
			if err == nil && res != "ok" {
				err = errors.New(res)
			}
			return w.fail(err)
		})
	}
	return fmt.Errorf("cell %q is not decided", want)
}

// untouched: what the cache held before the run (its version and rows, or for
// a file that cannot be read its bytes) is what it holds now.
func (w *world) untouched() error {
	now, err := w.state()
	if err != nil {
		return err
	}
	if now != w.row["state"] {
		return w.fail(fmt.Errorf("the cache changed:\nbefore %.300s\nafter  %.300s", w.row["state"], now))
	}
	return nil
}

func (w *world) state() (string, error) {
	s, err := w.snap()
	if err != nil {
		b, rerr := os.ReadFile(w.cachePath)
		if rerr != nil {
			return "", rerr
		}
		return fmt.Sprintf("bytes %d %x", len(b), b[:min(len(b), 200)]), nil
	}
	return fmt.Sprint(s.version, s.rows), nil
}

func (w *world) priorRows(want string) error {
	switch want {
	case "none":
		if len(w.before.rows) != 0 {
			return errors.New("there were rows before the run")
		}
		return nil
	case "untouched":
		return w.untouched()
	case "kept":
		s, err := w.snap()
		if err != nil {
			return err
		}
		have := map[row]bool{}
		for _, r := range s.rows {
			have[r] = true
		}
		for _, r := range w.before.rows {
			if !have[r] {
				return fmt.Errorf("row %v is gone or changed", r)
			}
		}
		return nil
	}
	return fmt.Errorf("cell %q is not decided", want)
}

var probeRe = regexp.MustCompile(`on (cache\.db|the folder db of \w+)$`)

func (w *world) probe(what string) error {
	m := probeRe.FindStringSubmatch(what)
	if m == nil {
		return fmt.Errorf("unknown probe %q", what)
	}
	path := w.cachePath
	if m[1] != "cache.db" {
		path = w.dbPath("F")
	}
	start := time.Now()
	defer func() { w.probeTook = time.Since(start) }()
	db, err := openSQL(path, "")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `PRAGMA busy_timeout = 0`); err != nil {
		return err
	}
	if strings.HasPrefix(what, "PRAGMA wal_checkpoint") {
		var busy, a, b int
		if err := db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &a, &b); err != nil {
			w.probeOut = "error: " + err.Error()
			return nil
		}
		w.probeOut = "busy=" + strconv.Itoa(busy)
		return nil
	}
	ins := `INSERT INTO summaries VALUES ('probe','p','function','x','now')`
	if m[1] != "cache.db" {
		ins = `INSERT INTO meta(key, value) VALUES ('probe', 'x')`
	}
	for _, q := range []string{`BEGIN IMMEDIATE`, ins, `COMMIT`} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			w.probeOut = "error: " + err.Error()
			return nil
		}
	}
	w.probeOut = "committed"
	return nil
}

// damage breaks the cache file as the feature says.
func (w *world) damage(how string) error {
	switch how {
	case "replacing the file with 4096 bytes of text":
		_ = os.Remove(w.cachePath + "-wal")
		_ = os.Remove(w.cachePath + "-shm")
		return os.WriteFile(w.cachePath, []byte(strings.Repeat("text ", 4096/5)+"\n"), 0o600)
	case "truncating it to 0 bytes and deleting its -wal":
		_ = os.Remove(w.cachePath + "-wal")
		_ = os.Remove(w.cachePath + "-shm")
		return os.Truncate(w.cachePath, 0)
	case "overwriting the page that holds the summary rows":
		if err := execSQL(w.cachePath, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			return err
		}
		size, err := scalar[int](w.cachePath, `PRAGMA page_size`)
		if err != nil {
			return err
		}
		page, err := scalar[int](w.cachePath, `SELECT rootpage FROM sqlite_master WHERE name = 'summaries'`)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(w.cachePath, os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteAt([]byte(strings.Repeat("\xa5", size)), int64((page-1)*size))
		return err
	case "truncating cache.db-wal in the middle of a frame":
		db, err := openSQL(w.cachePath, "")
		if err != nil {
			return err
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		for _, q := range []string{`PRAGMA wal_autocheckpoint = 0`, `PRAGMA wal_checkpoint(TRUNCATE)`,
			`INSERT INTO summaries VALUES ('in-wal','x','function','x','x')`, `DELETE FROM summaries WHERE content_key = 'in-wal'`} {
			if _, err := db.Exec(q); err != nil {
				return err
			}
		}
		main, err := os.ReadFile(w.cachePath)
		if err != nil {
			return err
		}
		wal, err := os.ReadFile(w.cachePath + "-wal")
		if err != nil || len(wal) < 200 {
			return fmt.Errorf("no write-ahead log: %d bytes, %v", len(wal), err)
		}
		if err := db.Close(); err != nil {
			return err
		}
		if err := os.WriteFile(w.cachePath, main, 0o600); err != nil {
			return err
		}
		return os.WriteFile(w.cachePath+"-wal", wal[:len(wal)-100], 0o600)
	case "deleting cache.db-shm while no process has it open":
		if err := os.Remove(w.cachePath + "-shm"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	case "replacing the file with a directory of that name":
		for _, s := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(w.cachePath + s)
		}
		return os.Mkdir(w.cachePath, 0o700)
	}
	return fmt.Errorf("unknown damage %q", how)
}

func (w *world) breakCache(how string) error {
	keys, err := w.keys(w.items)
	if err != nil {
		return err
	}
	if err := w.putRows(defaultFP, "T-prior-%d", keys); err != nil {
		return err
	}
	return w.damage(how)
}

func (w *world) brokenIs(state string) error {
	aside, _ := filepath.Glob(w.cachePath + ".damaged-*")
	fi, err := os.Stat(w.cachePath)
	if err != nil {
		return err
	}
	switch state {
	case "renamed aside and replaced":
		if len(aside) == 0 {
			return w.fail(errors.New("nothing was renamed aside"))
		}
		return w.cacheCheck("ok")
	case "in use":
		if len(aside) != 0 {
			return fmt.Errorf("renamed aside: %v", aside)
		}
		return w.cacheCheck("ok")
	case "left where it is":
		if len(aside) != 0 || !fi.IsDir() {
			return errors.New("the directory is gone")
		}
		return nil
	}
	return fmt.Errorf("unknown state %q", state)
}
