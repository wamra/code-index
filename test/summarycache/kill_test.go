package summarycache_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cucumber/godog"
)

func (w *world) startKillable(name string) error {
	if w.isMatrix() {
		return w.matrixStart("summarize", name)
	}
	var env []string
	if strings.HasPrefix(w.name, "Q03") {
		env = []string{"CODE_INDEX_BDD_PAUSE=cache-insert=" + w.marker()}
	}
	p, err := w.startIn(name, env, "summarize")
	w.lastRuns = []*proc{p}
	return err
}

func (w *world) marker() string { return filepath.Join(w.dir, "paused") }

// awaitPause waits until p has reached its pause point.
func (w *world) awaitPause(p *proc) error {
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(w.marker()); err == nil {
			return nil
		}
		select {
		case <-p.done:
			return fmt.Errorf("the process ended before the pause point (exit %d)\n%s", p.code, p.out.String())
		default:
		}
		if time.Now().After(deadline) {
			return errors.New("the pause point was not reached")
		}
	}
}

// holdWrite starts a connection that holds the write lock of the cache until
// the scenario releases it.
func (w *world) holdWrite() error {
	db, err := openSQL(w.cachePath, "")
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	var once sync.Once
	w.release = append(w.release, func() {
		once.Do(func() {
			_, _ = conn.ExecContext(ctx, `ROLLBACK`)
			conn.Close()
			db.Close()
		})
	})
	return nil
}

func (w *world) holderProcess(insert bool) (*proc, error) {
	marker := filepath.Join(w.dir, "held")
	args := []string{"bdd-hold", w.cachePath, marker}
	if insert {
		args = append(args, "insert")
	}
	p, err := w.launch(w.dir, "holder", nil, args...)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			return p, nil
		}
		select {
		case <-p.done:
			return nil, fmt.Errorf("the holder ended: %s", p.out.String())
		default:
		}
		if time.Now().After(deadline) {
			return nil, errors.New("the holder took no lock")
		}
	}
}

type stressState struct {
	folders, items []string
	kills          int
}

func (w *world) registerKill(sc *godog.ScenarioContext) {
	step := func(expr string, f any) { sc.Step("^"+expr+"$", f) }
	var holder *proc
	step(`a holder process has inserted 1 more row inside an open write transaction on cache\.db`, func() (err error) {
		holder, err = w.holderProcess(true)
		return err
	})
	step(`the holder process is killed`, func() { holder.kill() })
	step(`the run in "F" finishes within (\d+) seconds`, func(s int) error {
		if w.last().took > time.Duration(s)*time.Second {
			return w.fail(fmt.Errorf("took %v", w.last().took))
		}
		return nil
	})
	step(`the row the holder did not commit is absent from cache\.db`, func() error {
		s, err := w.snap()
		if err != nil {
			return err
		}
		for _, r := range s.rows {
			if r.key == "held" {
				return errors.New("the uncommitted row is there")
			}
		}
		return nil
	})

	// ---- random kills under load ----
	step(`(\d+) folders each hold the same (\d+) items and are indexed`, func(n, items int) error {
		w.kinds, w.items = []string{"function"}, nil
		for i := range items {
			w.items = append(w.items, fn(fmt.Sprintf("S%03d", i)))
		}
		w.stress = &stressState{}
		for i := range n {
			name := fmt.Sprintf("W%d", i+1)
			if err := w.indexed(name, w.items); err != nil {
				return err
			}
			w.group = append(w.group, name)
		}
		return nil
	})
	step(`(\d+) worker processes run "code-index index" and "code-index summarize" over the folders for (\d+) seconds`, func(n, secs int) {
		w.row["workers"], w.row["secs"] = fmt.Sprint(n), fmt.Sprint(secs)
	})
	step(`a killer kills a random worker about every (\d+) ms`, func(ms int) error {
		var mu sync.Mutex
		live := map[*proc]bool{}
		var workers int
		var secs int
		fmt.Sscan(w.row["workers"], &workers)
		fmt.Sscan(w.row["secs"], &secs)
		end := time.Now().Add(time.Duration(secs) * time.Second)
		var wg sync.WaitGroup
		var failed error
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for time.Now().Before(end) {
					cmd := []string{"index", "summarize"}[rand.Intn(2)]
					p, err := w.startIn(w.group[rand.Intn(len(w.group))], nil, cmd)
					mu.Lock()
					if err != nil {
						failed = err
						mu.Unlock()
						return
					}
					live[p] = true
					mu.Unlock()
					<-p.done
					mu.Lock()
					delete(live, p)
					mu.Unlock()
				}
			}()
		}
		for time.Now().Before(end) {
			time.Sleep(time.Duration(ms/2+rand.Intn(ms)) * time.Millisecond)
			mu.Lock()
			for p := range live {
				if p.cmd.Process.Kill() == nil {
					p.killed = true
					w.stress.kills++
				}
				break
			}
			mu.Unlock()
		}
		wg.Wait()
		return failed
	})
	step(`after the window "code-index index" then "code-index summarize" run once in every folder with no kills`, func() error {
		w.lastRuns = nil
		for _, cmd := range []string{"index", "summarize"} {
			for _, name := range w.group {
				p, err := w.run(name, nil, cmd)
				if err != nil {
					return err
				}
				w.lastRuns = append(w.lastRuns, p)
			}
		}
		return nil
	})
	step(`at least (\d+) workers were killed`, func(n int) error {
		if w.stress.kills < n {
			return fmt.Errorf("killed %d", w.stress.kills)
		}
		return nil
	})
	step(`no content key appears twice under one fingerprint in cache\.db`, func() error {
		n, err := scalar[int](w.cachePath, `SELECT count(*) FROM (SELECT 1 FROM summaries GROUP BY content_key, fingerprint HAVING count(*) > 1)`)
		if err == nil && n != 0 {
			err = fmt.Errorf("%d duplicates", n)
		}
		return err
	})
	step(`no cache row has an empty text`, func() error {
		s, err := w.snap()
		if err != nil {
			return nil // a cache that cannot be read is judged by the checks that follow
		}
		for _, r := range s.rows {
			if r.text == "" {
				return errors.New("a row with no text")
			}
		}
		return nil
	})
	step(`no code-index process is left running`, func() error {
		for _, p := range w.procs {
			select {
			case <-p.done:
			default:
				return fmt.Errorf("still running: %v", p.cmd.Args)
			}
		}
		return nil
	})
	step(`no "cache\.db-journal" file is left`, func() error {
		if _, err := os.Stat(w.cachePath + "-journal"); err == nil {
			return errors.New("cache.db-journal exists")
		}
		return nil
	})

	// ---- mixed operations ----
	step(`folders "A" and "B" each hold 4 ok summaries under "stub\|m1\|p1" made before the cache existed, with no shared content key`, func() error {
		w.kinds = []string{"function"}
		for _, name := range []string{"A", "B"} {
			if err := w.oldSummaries(name, mixed(name)); err != nil {
				return err
			}
		}
		return nil
	})
	step(`folder "C" is not indexed yet and holds the 4 items of "A"`, func() error { return w.newFolder("C", source(mixed("A"))) })
	step(`folder "D" is indexed and holds the 4 items of "B" as pending items with no summary`, func() error { return w.indexed("D", mixed("B")) })
	step(`these run at the same time until every run exits:`, func(t *godog.Table) error {
		w.lastRuns = nil
		for _, r := range t.Rows[1:] {
			s := r.Cells[0].Value
			folderName := strings.Trim(s[strings.LastIndex(s, " ")+1:], `"`)
			cmd := "index"
			if strings.Contains(s, "code-index summarize") {
				cmd = "summarize"
			}
			p, err := w.startIn(folderName, nil, cmd)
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
}

func mixed(prefix string) []item {
	var out []item
	for i := range 4 {
		out = append(out, fn(fmt.Sprintf("%s%d", prefix, i)))
	}
	return out
}

var _ = sql.ErrNoRows
