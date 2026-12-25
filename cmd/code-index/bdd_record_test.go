package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/summarizetest"
)

// Scenarios of features/run_record.feature and of the status scenarios of
// features/outcomes.feature.

// ---- steps ----

func thenDoctorSays(t *testing.T, parts ...string) {
	t.Helper()
	out := mustOK(t, "doctor")
	for _, p := range parts {
		if !strings.Contains(out, p) {
			t.Errorf("doctor lacks %q:\n%s", p, out)
		}
	}
}

// thenAutoJSON reads auto.json as plain JSON, to see which fields it has.
func thenAutoJSON(t *testing.T, e env) map[string]any {
	t.Helper()
	b, err := os.ReadFile(autoStatePath(e.dbPath))
	if err != nil {
		t.Fatalf("no auto.json: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func statusJSON(t *testing.T) map[string]any {
	t.Helper()
	var doc struct {
		Indexes []map[string]any `json:"indexes"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc); err != nil || len(doc.Indexes) != 1 {
		t.Fatalf("status --json: %v", err)
	}
	return doc.Indexes[0]
}

// ---- scenarios ----

func TestBDDRunRecord(t *testing.T) {
	t.Run("S-record-01 A run records its outcome, times and summary", func(t *testing.T) {
		e := hookEnv(t, nil)
		addFunc(t, e, "Get-Gizmo")
		before := time.Now().UnixMilli()
		whenAutomaticRunStarts(t)
		s := thenAutoState(t, e.dbPath)
		if s.Outcome != "ok" || s.StartedMS < before-1000 || s.FinishedMS < s.StartedMS || !strings.Contains(s.Summary, "indexed 1 file(s)") {
			t.Errorf("auto.json: %+v (the run began after %d)", s, before)
		}
	})

	t.Run("S-record-02 A run in progress is recorded as running", func(t *testing.T) {
		e := setupOpts(t, "", "initdelay=1500")
		givenAutoKeys(t, e, nil)
		mustOK(t, "index", e.root, "--quiet")
		addFunc(t, e, "Get-Spring")
		done := make(chan struct{})
		go func() { whenAutomaticRunStarts(t); close(done) }()
		var seen autoState
		for end := time.Now().Add(1200 * time.Millisecond); time.Now().Before(end); time.Sleep(40 * time.Millisecond) {
			if s, ok := readAutoState(e.dbPath); ok && s.Outcome == "running" {
				seen = s
				break
			}
		}
		<-done
		if seen.Outcome != "running" || seen.StartedMS == 0 || seen.FinishedMS != 0 {
			t.Errorf("while the run was working auto.json was %+v, want outcome running with a start time and no finish time", seen)
		}
	})

	t.Run("S-record-03 A run that gave way to a manual index run records that it was skipped and why", func(t *testing.T) {
		e := hookEnv(t, nil)
		addFunc(t, e, "Get-Bolt")
		l, err := filelock.Try(filepath.Join(filepath.Dir(e.dbPath), "index.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer l.Release()
		whenAutomaticRunStarts(t)
		if s := thenAutoState(t, e.dbPath); s.Outcome != "skipped" || !strings.Contains(s.Summary, "a manual index run holds the lock") {
			t.Errorf("auto.json: %+v, want outcome skipped and the lock named", s)
		}
	})

	t.Run("S-record-04 A run says what each of its stages did", func(t *testing.T) {
		givenAFreshModelCheck(t)
		emb := embedtest.New(defaultDims, defaultModelTag)
		defer emb.Close()
		sum := summarizetest.New("another-model")
		defer sum.Close()
		e := defaultEnv(t)
		defaultOn(t, emb.URL)
		writeSummarize(t, e, sum.URL, nil)
		givenAutoKeys(t, e, map[string]any{"auto_summarize": true})
		mustOK(t, "index", e.root, "--quiet", "--no-embed")
		addFunc(t, e, "Get-Gizmo")
		whenAutomaticRunStarts(t)
		s := thenAutoState(t, e.dbPath)
		if !strings.Contains(s.Summary, "embedded ") || !strings.Contains(s.Summary, "summarize skipped: model sum-model is not installed") {
			t.Errorf("the summary does not say what each stage did:\n%s", s.Summary)
		}
	})

	t.Run("S-record-05 The status and doctor show the last run", func(t *testing.T) {
		e := hookEnv(t, nil)
		thenDoctorSays(t, "no automatic run recorded yet")
		addFunc(t, e, "Get-Gizmo")
		whenAutomaticRunStarts(t)
		last := whenStatusIsRead(t).LastRun
		if last == nil || last.Outcome != "ok" || !strings.Contains(last.Summary, "indexed 1 file(s)") || last.Finished == "" {
			t.Errorf("status last_run: %+v", last)
		}
		thenDoctorSays(t, "last automatic run", " ago: ok; indexed 1 file(s)")
	})

	t.Run("S-record-06 The record keeps a history of runs", func(t *testing.T) {
		t.Skip("gap: auto.json holds the last run only (autoState in cmd_hook.go), and the status shows one last_run")
		e := hookEnv(t, nil)
		for _, f := range []string{"Get-One", "Get-Two", "Get-Three"} {
			addFunc(t, e, f)
			whenAutomaticRunStarts(t)
		}
		runs, _ := statusJSON(t)["runs"].([]any)
		if len(runs) != 3 {
			t.Fatalf("the status lists %d runs, want 3", len(runs))
		}
		for _, r := range runs {
			m, _ := r.(map[string]any)
			for _, k := range []string{"started", "finished", "counts", "stop_reason"} {
				if _, ok := m[k]; !ok {
					t.Errorf("a run has no %q: %v", k, m)
				}
			}
		}
	})

	t.Run("S-record-07 What an automatic run prints carries a time", func(t *testing.T) {
		t.Skip("gap: the lines the hook prints on stderr start with \"index --hook: \" and have no timestamp")
		e := hookEnv(t, nil)
		writeRepoFile(t, e.root, map[string]any{"index": map[string]any{"auto_embed": false}}) // an untrusted file: the run prints a note
		_, _, errw := whenAutomaticRunStarts(t)
		if strings.TrimSpace(errw) == "" {
			t.Fatal("the run printed no note to check")
		}
		stamp := regexp.MustCompile(`^\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d`)
		for _, line := range strings.Split(strings.TrimSpace(errw), "\n") {
			if !stamp.MatchString(line) {
				t.Errorf("a line without a time: %q", line)
			}
		}
	})

	t.Run("S-record-08 A run that is skipped leaves a record of why", func(t *testing.T) {
		t.Skip("gap: a run skipped before it starts (index.auto session, debounce, no index) writes nothing to auto.json")
		e := hookEnv(t, map[string]any{"auto": "session", "auto_debounce_ms": 1})
		whenAutomaticRunStarts(t, "--event", "edit")
		s, ok := readAutoState(e.dbPath)
		if !ok || s.Outcome != "skipped" || !strings.Contains(s.Summary, "edits start no run") || s.FinishedMS == 0 {
			t.Errorf("auto.json: %+v (found %v), want a skipped run with its reason and a time", s, ok)
		}
	})

	t.Run("S-record-09 The record has the outcome of each stage", func(t *testing.T) {
		t.Skip("gap: auto.json has one outcome for the run and a summary text; the stages are not recorded one by one")
		e := hookEnv(t, nil)
		addFunc(t, e, "Get-Gizmo")
		whenAutomaticRunStarts(t)
		stages, _ := thenAutoJSON(t, e)["stages"].(map[string]any)
		for _, id := range []string{"reread", "embed", "summarize"} {
			if _, ok := stages[id]; !ok {
				t.Errorf("auto.json has no outcome for the stage %q: %v", id, stages)
			}
		}
	})
}

func TestBDDStatusNumbers(t *testing.T) {
	t.Run("S-outcome-13 The status counts equal what the index stores", func(t *testing.T) {
		emb := embedtest.New(64, "fake")
		defer emb.Close()
		sum := summarizetest.New("sum-model")
		defer sum.Close()
		e := setupOpts(t, emb.URL, "")
		writeSummarize(t, e, sum.URL, nil)
		mustOK(t, "index", e.root, "--embed", "--quiet")
		mustOK(t, "summarize", "--limit", "2", "--quiet")
		addFunc(t, e, "Get-Pending")
		mustOK(t, "index", e.root, "--quiet") // new chunks wait for a vector
		ix := whenStatusIsRead(t)
		st := openIndexForTest(t, e)
		defer st.Close()
		q := func(sql string) int64 {
			var n int64
			if err := st.DB().QueryRow(sql).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		em := stageOf(t, ix, "embedded")
		if em.Total != q(`SELECT count(*) FROM chunks`) || em.Done != q(`SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`) ||
			em.Pending != q(`SELECT count(*) FROM chunks WHERE embedded_at IS NULL`) || em.Pending == 0 {
			t.Errorf("embedded stage %+v does not match the database", em)
		}
		su := stageOf(t, ix, "summarized")
		dry := mustOK(t, "summarize", "--dry-run")
		if su.Done != q(`SELECT count(*) FROM summaries WHERE status='ok'`) || su.Done == 0 || su.Pending != int64(pending(t, dry, "function")+pending(t, dry, "chunk")) || su.Pending == 0 {
			t.Errorf("summarized stage %+v does not match the database and the dry run:\n%s", su, dry)
		}
		var commands []string
		for _, a := range ix.Attention {
			commands = append(commands, a.Command)
		}
		if !strings.Contains(strings.Join(commands, "|"), "code-index index --embed") || !strings.Contains(strings.Join(commands, "|"), "code-index summarize") {
			t.Errorf("the attention list advises %v, want the embed and the summarize commands", commands)
		}
	})

	t.Run("S-outcome-14 A summarize step that was skipped on purpose does not turn the run into a failure", func(t *testing.T) {
		e, sum, _ := backlogEnv(t)
		givenAutoKeys(t, e, map[string]any{"auto_summarize": true})
		addFunc(t, e, "Get-Nut")
		whenAutomaticRunStarts(t)
		s := thenAutoState(t, e.dbPath)
		if s.Outcome != "ok" || !strings.Contains(s.Summary, "summarize skipped: ") || !strings.Contains(s.Summary, "waiting to be embedded") {
			t.Errorf("auto.json: %+v", s)
		}
		if sum.Calls.Load() != 0 || summaryRows(t, e) != 0 {
			t.Errorf("calls %d, summary rows %d: nothing should have been summarized", sum.Calls.Load(), summaryRows(t, e))
		}
	})

	t.Run("S-outcome-15 A run that paused at its limit is shown as paused, not as an error", func(t *testing.T) {
		t.Skip("gap: the status raises a medium attention item \"The last automatic run ended: deadline.\" advising the doctor (cmd_status.go) and has no word for a pause")
		e := hookEnv(t, nil)
		writeAutoState(e.dbPath, autoState{StartedMS: 1, FinishedMS: 2, Outcome: "deadline", Summary: "embedding paused at the deadline, 40 chunk(s) pending (the next run continues)"})
		ix := whenStatusIsRead(t)
		for _, a := range ix.Attention {
			if strings.Contains(a.Text, "ended: deadline") || a.Command == "code-index doctor" {
				t.Errorf("a pause is reported as an error: %+v", a)
			}
		}
		if ix.LastRun == nil || !strings.Contains(ix.LastRun.Summary, "paused") {
			t.Errorf("last_run %+v does not say the run paused", ix.LastRun)
		}
	})
}
