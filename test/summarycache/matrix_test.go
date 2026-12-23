package summarycache_test

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/cucumber/godog"
)

func (w *world) isMatrix() bool { return w.row["matrix"] != "" }

func (w *world) registerMatrix(sc *godog.ScenarioContext) {
	step := func(expr string, f any) { sc.Step("^"+expr+"$", f) }
	step(`cache\.db is in state "(\w+)" on "([\w-]+)" with rows under fingerprint "([\w-]+)"`, func(cache, fs, fp string) error {
		w.row["matrix"], w.row["cache"], w.row["fs"], w.row["fp"] = "yes", cache, fs, fp
		switch {
		case fs == "synced" || fs == "network":
			return w.skipf("fs " + fs + ": needs a synced or network volume")
		case fs == "readonly-dir" && (onWindows() || !unprivileged()):
			return w.skipf("fs readonly-dir needs Unix permissions and a user other than root")
		}
		return nil
	})
	step(`the cache file damage is "([\w-]+)" and the cache volume is "([\w-]+)"`, func(corruption, disk string) error {
		w.row["corruption"] = corruption
		if disk != "free" {
			return w.skipf("disk " + disk + ": needs a volume that can be filled")
		}
		return nil
	})
	step(`the cache schema skew is "([\w-]+)"`, func(skew string) error {
		w.row["skew"] = skew
		if skew == "cache-older" || skew == "mixed-live" {
			return w.skipf("skew " + skew + ": there is only one cache schema version so far")
		}
		return nil
	})
	step(`the cache lock state is "([\w-]+)"`, func(lock string) { w.row["lock"] = lock })
	step(`folder "(\w+)" is indexed and its folder db holds 4 ok summaries for K1\.\.K4(?: under "stub\|m1\|p1")?`, func(name string) error {
		w.kinds, w.items = []string{"function"}, four()
		return w.oldSummaries(name, w.items)
	})
	step(`the code of K3 and K4 is deleted in "(\w+)"`, func(name string) error { return w.write(name, source(w.items[:2])) })
	step(`folder "(\w+)" is prepared for "([\w-]+)"`, func(name, op string) error {
		w.op = op
		w.kinds, w.items = []string{"function"}, four()
		if op == "index-apply" {
			if err := w.writeConfig(); err != nil {
				return err
			}
			return w.newFolder(name, source(w.items))
		}
		if err := w.oldSummaries(name, w.items); err != nil {
			return err
		}
		return w.write(name, source(w.items[:2]))
	})
	step(`(\d+) companion folders run summarize at the same time`, func(n int) error {
		w.companions = n
		for i := range n {
			if err := w.indexed(fmt.Sprintf("C%d", i+1), four()); err != nil {
				return err
			}
		}
		return nil
	})
	step(`the cache backfill runs over folder "(\w+)" until it exits`, func(name string) error { return w.matrixRun("index", name) })
	step(`the cache backfill starts over folder "(\w+)"`, func(name string) error { return w.matrixStart("index", name) })
	step(`"code-index index" starts in folder "(\w+)"`, func(name string) error { return w.matrixStart("index", name) })
	step(`the process in "(\w+)" is killed at "([\w-]+)"`, func(string, string) error {
		w.lastRuns[0].kill()
		return nil
	})
	step(`the backfill process is killed at "during-cache-commit"`, func() { w.lastRuns[0].kill() })
}

// setModel sets what the stub answers with; a timeout also shortens the
// request timeout of the binary.
func (w *world) setModel(mode string) {
	w.stub.mode = mode
	if mode == "timeout" {
		w.extraEnv = append(w.extraEnv, "CODE_INDEX_BDD_HTTP_TIMEOUT=700ms")
	}
}

// matrixPrepare builds the cache and its lock as the row says; once.
func (w *world) matrixPrepare() error {
	if w.row["prepared"] != "" {
		return nil
	}
	w.row["prepared"] = "yes"
	fp := defaultFP
	switch w.row["fp"] {
	case "other-model":
		fp = "ollama|m0|p1"
	case "other-prompt":
		fp = "ollama|m1|p0"
	}
	if w.row["cache"] != "missing" {
		keys, err := w.keys(four())
		if err != nil {
			return err
		}
		switch w.row["cache"] {
		case "empty":
			err = w.emptyCache()
		case "partial":
			err = w.putRows(fp, "T-prior-%d", keys[:2])
		case "full":
			err = w.putRows(fp, "T-prior-%d", keys)
		}
		if err != nil {
			return err
		}
	}
	if w.row["skew"] == "cache-newer" {
		if err := execSQL(w.cachePath, `PRAGMA user_version = 99`, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			return err
		}
	}
	damage := map[string]string{
		"not-a-db":     "replacing the file with 4096 bytes of text",
		"damaged-page": "overwriting the page that holds the summary rows",
		"damaged-wal":  "truncating cache.db-wal in the middle of a frame",
	}[w.row["corruption"]]
	if damage != "" {
		if err := w.damage(damage); err != nil {
			return err
		}
	}
	if w.row["cache"] != "missing" {
		var err error
		if w.before, err = w.snap(); err != nil {
			w.before = snapshot{}
		}
		if w.row["state"], err = w.state(); err != nil {
			return err
		}
	}
	if w.row["fs"] == "readonly-dir" {
		if err := os.MkdirAll(filepath.Dir(w.cachePath), 0o700); err != nil {
			return err
		}
		_ = os.Chmod(w.cachePath, 0o400)
		if err := os.Chmod(filepath.Dir(w.cachePath), 0o500); err != nil {
			return err
		}
	}
	switch w.row["lock"] {
	case "writer-short", "writer-past-timeout":
		return w.holdWrite()
	case "long-reader":
		db, err := openSQL(w.cachePath, "")
		if err != nil {
			return err
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
			return err
		}
		w.release = append(w.release, func() { _ = tx.Rollback(); db.Close() })
	case "holder-killed":
		p, err := w.holderProcess(false)
		if err != nil {
			return err
		}
		p.kill()
	}
	return nil
}

func (w *world) releaseLocks() {
	for _, r := range w.release {
		r()
	}
}

func (w *world) shortRelease() {
	if w.row["lock"] == "writer-short" && len(w.release) > 0 {
		release := w.release[0]
		time.AfterFunc(time.Second, release)
	}
}

func (w *world) startCompanions() error {
	for i := range w.companions {
		p, err := w.startIn(fmt.Sprintf("C%d", i+1), nil, "summarize")
		if err != nil {
			return err
		}
		w.compProcs = append(w.compProcs, p)
	}
	w.companions = 0 // they run once per scenario
	return nil
}

func (w *world) matrixRun(cmd, name string) error {
	if err := w.matrixPrepare(); err != nil {
		return err
	}
	p, err := w.startIn(name, nil, cmd)
	if err != nil {
		return err
	}
	w.lastRuns = []*proc{p}
	if w.row["started"] == "" {
		w.shortRelease()
	}
	if err := w.startCompanions(); err != nil {
		return err
	}
	p.wait()
	for _, c := range w.compProcs {
		c.wait()
	}
	w.releaseLocks()
	return nil
}

func (w *world) matrixStart(cmd, name string) error {
	death := w.death
	point := ""
	switch death {
	case "during-call":
		w.stub.holdFor = name
	case "after-reply":
		point = "after-reply"
	case "during-cache-commit":
		if cmd == "index" && w.row["cache"] == "full" && w.row["fp"] == "same" && w.row["corruption"] == "none" {
			return w.skipf("kill point unreachable: the cache already holds every row, so the backfill inserts nothing")
		}
		point = "cache-commit"
		if w.row["lock"] == "writer-past-timeout" {
			point = "cache-wait" // the lock is never granted: kill while waiting for it
		}
	case "during-folder-commit":
		point = "prune-commit"
		usable := (w.row["cache"] == "partial" || w.row["cache"] == "full") && w.row["fp"] == "same" &&
			w.row["corruption"] == "none" && w.row["skew"] == "same" && w.row["fs"] == "local"
		if cmd == "summarize" || (w.op == "index-apply" && usable) {
			point = "store-commit"
		}
	default:
		return fmt.Errorf("unknown death %q", death)
	}
	if err := w.matrixPrepare(); err != nil {
		return err
	}
	var env []string
	if point != "" {
		env = []string{"CODE_INDEX_BDD_PAUSE=" + point + "=" + w.marker()}
	}
	p, err := w.startIn(name, env, cmd)
	if err != nil {
		return err
	}
	w.lastRuns = []*proc{p}
	w.row["started"] = "yes"
	w.shortRelease()
	if point == "" {
		select {
		case <-w.stub.holding:
		case <-p.done:
			return fmt.Errorf("the process ended without a request (exit %d)\n%s", p.code, p.out.String())
		case <-time.After(60 * time.Second):
			return fmt.Errorf("no request")
		}
	} else if err := w.awaitPause(p); err != nil {
		return err
	}
	if point == "cache-wait" {
		time.Sleep(500 * time.Millisecond)
	}
	return w.startCompanions()
}
