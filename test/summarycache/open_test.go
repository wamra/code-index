package summarycache_test

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

func (w *world) registerOpen(sc *godog.ScenarioContext) {
	step := func(expr string, f any) { sc.Step("^"+expr+"$", f) }
	step(`the process in "F" is killed between its two writes of the summary`, func() error {
		p := w.lastRuns[0]
		if err := w.awaitPause(p); err != nil {
			return err
		}
		p.kill()
		return nil
	})
	step(`each folder db holds the reply to its own request and one of them is the text of the kept cache row`, func() error {
		s, err := w.snap()
		if err != nil || len(s.rows) != 1 {
			return fmt.Errorf("rows %v %v", s.rows, err)
		}
		var texts []string
		for _, name := range w.group {
			t, err := scalar[string](w.dbPath(name), `SELECT text FROM summaries WHERE status = 'ok'`)
			if err != nil {
				return err
			}
			texts = append(texts, t)
		}
		sorted(texts)
		if strings.Join(texts, " ") != "T-1 T-2" || (s.rows[0].text != "T-1" && s.rows[0].text != "T-2") {
			return fmt.Errorf("folders %v, cache %q", texts, s.rows[0].text)
		}
		return nil
	})
	step(`the run takes at most (\d+) seconds`, func(n int) error {
		if w.last().took > time.Duration(n)*time.Second {
			return fmt.Errorf("took %v", w.last().took)
		}
		return nil
	})
	step(`the output of the run warns that the cache was not written`, func() error {
		if out := w.last().out.String(); strings.Count(out, "not written in this run") != 1 {
			return errors.New(out)
		}
		return nil
	})
	step(`cache\.db holds 4 rows written by the "newer" binary`, func() error {
		w.kinds = []string{"function"}
		keys, err := w.keys(four())
		if err != nil {
			return err
		}
		if err := w.putRows(defaultFP, "T-newer-%d", keys); err != nil {
			return err
		}
		if err := execSQL(w.cachePath, `PRAGMA user_version = 99`, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			return err
		}
		w.row["state"], err = w.state()
		return err
	})
	step(`cache\.db holds 4 rows written by the "older" binary`, func() error {
		return w.skipf("there is no older cache schema yet")
	})
	step(`"code-index summarize" of the "current" binary runs in folder "(\w+)" until it exits`, func(name string) error {
		p, err := w.run(name, nil, "summarize")
		w.lastRuns = []*proc{p}
		return err
	})
	step(`the cache file is left as it was`, func() error { return w.untouched() })
	step(`the cache path is set to a folder on "([^"]+)"`, func(string) error { return w.skipf("@manual: cannot be automated here") })
	step(`the cache is used as given, the location is not checked`, func() error { return errSkip })
	step(`the summarize guard "([^"]+)" is set to (\d+)`, func(guard string, n int) error {
		if guard == "--limit" {
			w.sumArgs = []string{"--limit", strconv.Itoa(n)}
			return nil
		}
		w.extraSummarize = map[string]any{"max_items_per_day": n}
		return w.writeConfig()
	})
	step(`the usage counter of the folder db of "(\w+)" is 0`, func(name string) error {
		n, err := scalar[int](w.dbPath(name), `SELECT count(*) FROM sqlite_master WHERE name = 'usage'`)
		if err != nil {
			return err
		}
		q := `SELECT COALESCE(sum(n), 0) FROM usage`
		if n == 0 {
			q = `SELECT count(*) FROM meta WHERE key LIKE 'usage:%'`
		}
		used, err := scalar[int](w.dbPath(name), q)
		if err == nil && used != 0 {
			err = fmt.Errorf("usage %d", used)
		}
		return err
	})
}
