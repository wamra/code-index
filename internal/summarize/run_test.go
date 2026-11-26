package summarize_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarize"
	"github.com/wamra/code-index/internal/summarizetest"
)

type fixture struct {
	t    *testing.T
	st   *store.Store
	root string
	next int64
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "db", "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &fixture{t: t, st: st, root: filepath.Join(tmp, "ws")}
}

// file writes rel under the workspace, records it as indexed and adds its
// file chunk. It returns the file id.
func (f *fixture) file(rel, content string) int64 {
	f.t.Helper()
	p := filepath.Join(f.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	sha := hex.EncodeToString(sum[:])
	f.next++
	id := f.next
	db := f.st.DB()
	if _, err := db.Exec(`INSERT INTO files(id, path, lang, sha256) VALUES (?,?,?,?)`, id, rel, "bash", sha); err != nil {
		f.t.Fatal(err)
	}
	text := "file " + rel
	tsum := sha256.Sum256([]byte(text))
	if _, err := db.Exec(`INSERT INTO chunks(target_kind, target_id, file_id, text, text_sha256, summary_key) VALUES ('file', ?, ?, ?, ?, ?)`,
		id, id, text, hex.EncodeToString(tsum[:]), store.ChunkKey("file", "", "", hex.EncodeToString(tsum[:]), sha)); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// symbol adds a symbol with its chunk on lines [start, end] (zero-based).
func (f *fixture) symbol(fileID int64, kind, name string, start, end int, body string) int64 {
	f.t.Helper()
	db := f.st.DB()
	sig := name + "()"
	key := store.SymbolKey(kind, name, sig, "", body)
	res, err := db.Exec(`INSERT INTO symbols(file_id, name, qualified_name, kind, start_line, end_line, signature, body_sha256, summary_key) VALUES (?,?,?,?,?,?,?,?,?)`,
		fileID, name, name, kind, start, end, sig, body, key)
	if err != nil {
		f.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	text := kind + " " + name
	tsum := sha256.Sum256([]byte(text))
	var fileSHA string
	db.QueryRow(`SELECT sha256 FROM files WHERE id=?`, fileID).Scan(&fileSHA)
	if _, err := db.Exec(`INSERT INTO chunks(target_kind, target_id, file_id, text, text_sha256, summary_key) VALUES ('symbol', ?, ?, ?, ?, ?)`,
		id, fileID, text, hex.EncodeToString(tsum[:]), store.ChunkKey("symbol", kind, key, hex.EncodeToString(tsum[:]), fileSHA)); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) count(q string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.st.DB().QueryRow(q, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

const script = "#!/bin/sh\nalpha() {\n  echo a\n}\nbeta() {\n  echo b\n}\nTOTAL=1\n"

// basic is one file with two functions and a property: 2 function items and 2
// chunk items (the file chunk and the property's chunk).
func basic(t *testing.T) *fixture {
	f := newFixture(t)
	id := f.file("lib/a.sh", script)
	f.symbol(id, "function", "alpha", 1, 3, "ba")
	f.symbol(id, "function", "beta", 4, 6, "bb")
	f.symbol(id, "property", "TOTAL", 7, 7, "bt")
	return f
}

func summarizer(t *testing.T, srv *summarizetest.Server, model string) provider.Summarizer {
	t.Helper()
	cfg := provider.SummarizeConfig{Provider: provider.Ollama, BaseURL: srv.URL, Model: model}
	s, err := provider.NewSummarizer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func opts(f *fixture, model string) summarize.Opts {
	return summarize.Opts{
		Root:        f.root,
		Fingerprint: summarize.Fingerprint(provider.SummarizeConfig{Provider: provider.Ollama, Model: model}),
	}
}

func TestRunSummarizesOnceAndSkipsDoneItems(t *testing.T) {
	srv := summarizetest.New("m")
	defer srv.Close()
	f := basic(t)
	c := summarizer(t, srv, "m")

	stats, err := summarize.Run(context.Background(), f.st, c, opts(f, "m"))
	if err != nil {
		t.Fatal(err)
	}
	if stats.Done[summarize.KindFunction] != 2 || stats.Done[summarize.KindChunk] != 2 || stats.Calls != 4 || srv.Calls.Load() != 4 {
		t.Fatalf("stats %+v, server calls %d", stats, srv.Calls.Load())
	}
	if n := f.count(`SELECT count(*) FROM summaries WHERE status='ok'`); n != 4 {
		t.Errorf("ok summaries = %d", n)
	}
	if n := f.count(`SELECT count(*) FROM summary_fts`); n != 4 {
		t.Errorf("summary_fts rows = %d", n)
	}
	if n := f.count(`SELECT count(*) FROM summary_fts WHERE summary_fts MATCH 'alpha'`); n != 1 {
		t.Errorf("summary text must be searchable, matches = %d", n)
	}
	// the function prompt got the signature and the source lines, the chunk prompt the file
	var sawSource, sawFile bool
	for _, u := range srv.Users() {
		if strings.Contains(u, "Name: alpha") && strings.Contains(u, "Signature: alpha()") && strings.Contains(u, "  echo a") && !strings.Contains(u, "echo b") {
			sawSource = true
		}
		if strings.Contains(u, "Kind: file") && strings.Contains(u, "echo b") {
			sawFile = true
		}
	}
	if !sawSource || !sawFile {
		t.Errorf("inputs: function source %v, file source %v\n%q", sawSource, sawFile, srv.Users())
	}

	before := srv.Calls.Load()
	stats, err = summarize.Run(context.Background(), f.st, c, opts(f, "m"))
	if err != nil || stats.Calls != 0 || srv.Calls.Load() != before {
		t.Fatalf("second run: stats %+v err %v, extra calls %d", stats, err, srv.Calls.Load()-before)
	}
}

func TestRunResummarizesChangedContentOnly(t *testing.T) {
	srv := summarizetest.New("m")
	defer srv.Close()
	f := basic(t)
	c := summarizer(t, srv, "m")
	if _, err := summarize.Run(context.Background(), f.st, c, opts(f, "m")); err != nil {
		t.Fatal(err)
	}
	// alpha's body changes: new content key; the old summary becomes an orphan
	oldKey := store.SymbolKey("function", "alpha", "alpha()", "", "ba")
	newKey := store.SymbolKey("function", "alpha", "alpha()", "", "ba2")
	f.st.DB().Exec(`UPDATE symbols SET body_sha256='ba2', summary_key=? WHERE name='alpha'`, newKey)
	f.st.DB().Exec(`UPDATE chunks SET summary_key=? WHERE summary_key=?`, newKey, oldKey)
	before := srv.Calls.Load()
	stats, err := summarize.Run(context.Background(), f.st, c, opts(f, "m"))
	if err != nil || stats.Done[summarize.KindFunction] != 1 || srv.Calls.Load()-before != 1 {
		t.Fatalf("stats %+v err %v calls %d", stats, err, srv.Calls.Load()-before)
	}
	if n, err := store.PruneSummaries(context.Background(), f.st.DB()); err != nil || n != 1 {
		t.Errorf("pruned %d (err %v), want the old summary of alpha", n, err)
	}
	if n := f.count(`SELECT count(*) FROM summaries WHERE content_key=?`, oldKey); n != 0 {
		t.Errorf("the old summary of alpha is still there")
	}
}

func TestRunResummarizesWhenTheFingerprintChanges(t *testing.T) {
	srv := summarizetest.New("m1", "m2")
	defer srv.Close()
	f := basic(t)
	if _, err := summarize.Run(context.Background(), f.st, summarizer(t, srv, "m1"), opts(f, "m1")); err != nil {
		t.Fatal(err)
	}
	// until the next run the old summaries still count as summaries
	if got := store.SymbolSummary(context.Background(), f.st.DB(), 1); got == "" {
		t.Error("a summary of an older summarizer must still be shown")
	}
	plans, err := summarize.PlanFor(context.Background(), f.st.DB(), opts(f, "m2").Fingerprint, nil, summarize.Scope{}, false)
	if err != nil || plans[0].New != 2 || plans[1].New != 2 {
		t.Fatalf("plan with another model: %+v err %v", plans, err)
	}
	before := srv.Calls.Load()
	stats, err := summarize.Run(context.Background(), f.st, summarizer(t, srv, "m2"), opts(f, "m2"))
	if err != nil || stats.Total() != 4 || srv.Calls.Load()-before != 4 {
		t.Fatalf("stats %+v err %v calls %d", stats, err, srv.Calls.Load()-before)
	}
	if n := f.count(`SELECT count(*) FROM summaries WHERE fingerprint=?`, opts(f, "m2").Fingerprint); n != 4 {
		t.Errorf("summaries of the new fingerprint = %d", n)
	}
}

func TestFailedItemsAreRetriedOnLaterRunsNotInTheSameRun(t *testing.T) {
	srv := summarizetest.New("m")
	defer srv.Close()
	srv.Reply = func(system, user string) (string, int) {
		if strings.Contains(user, "Name: beta") {
			return "", http.StatusBadRequest
		}
		return "fine.", 0
	}
	f := basic(t)
	c := summarizer(t, srv, "m")
	stats, err := summarize.Run(context.Background(), f.st, c, opts(f, "m"))
	if err != nil || stats.Failed != 1 || stats.Total() != 3 {
		t.Fatalf("run 1: %+v err %v", stats, err)
	}
	// one attempt for beta in this run, not several
	betaCalls := func() int {
		n := 0
		for _, u := range srv.Users() {
			if strings.Contains(u, "Name: beta") {
				n++
			}
		}
		return n
	}
	if betaCalls() != 1 {
		t.Fatalf("beta was sent %d times in one run", betaCalls())
	}
	var status, reason string
	var attempts int
	f.st.DB().QueryRow(`SELECT status, fail_reason, attempts FROM summaries WHERE content_key=?`, store.SymbolKey("function", "beta", "beta()", "", "bb")).Scan(&status, &reason, &attempts)
	if status != "failed" || reason != "http 400" || attempts != 1 {
		t.Fatalf("beta row: %s %s %d", status, reason, attempts)
	}
	// later runs retry it, up to the attempt limit, and only it
	for want := 2; want <= store.MaxSummaryAttempts; want++ {
		stats, err = summarize.Run(context.Background(), f.st, c, opts(f, "m"))
		if err != nil || stats.Calls != 1 || stats.Failed != 1 || betaCalls() != want {
			t.Fatalf("retry %d: %+v err %v beta calls %d", want, stats, err, betaCalls())
		}
	}
	plans, _ := summarize.PlanFor(context.Background(), f.st.DB(), opts(f, "m").Fingerprint, []string{summarize.KindFunction}, summarize.Scope{}, false)
	if plans[0].Parked != 1 || plans[0].Pending() != 0 {
		t.Errorf("plan after the attempt limit: %+v", plans[0])
	}
	stats, _ = summarize.Run(context.Background(), f.st, c, opts(f, "m"))
	if stats.Calls != 0 {
		t.Errorf("a parked item was sent again: %+v", stats)
	}
	// --force tries it once more
	o := opts(f, "m")
	o.Force = true
	o.Kinds = []string{summarize.KindFunction}
	srv.Reply = nil
	stats, _ = summarize.Run(context.Background(), f.st, c, o)
	if stats.Calls != 2 || stats.Done[summarize.KindFunction] != 2 {
		t.Errorf("force: %+v", stats)
	}
}

func TestTimeoutsAreNotMarkedFailedAndStopTheRun(t *testing.T) {
	f := newFixture(t)
	id := f.file("a.sh", script)
	for i := 0; i < 8; i++ {
		f.symbol(id, "function", fmt.Sprint("fn", i), 1, 2, fmt.Sprint("b", i))
	}
	c := &fakeSummarizer{err: &provider.ItemError{Reason: "timeout"}}
	stats, err := summarize.Run(context.Background(), f.st, c, opts(f, "m"))
	if !errors.Is(err, summarize.ErrTimeouts) || stats.Timeouts != summarize.TimeoutLimit {
		t.Fatalf("stats %+v err %v", stats, err)
	}
	if n := f.count(`SELECT count(*) FROM summaries`); n != 0 {
		t.Errorf("timed-out items must leave no row, found %d", n)
	}
}

func TestIdenticalItemFailuresTripTheBreaker(t *testing.T) {
	f := newFixture(t)
	id := f.file("a.sh", script)
	for i := 0; i < 8; i++ {
		f.symbol(id, "function", fmt.Sprint("fn", i), 1, 2, fmt.Sprint("b", i))
	}
	c := &fakeSummarizer{err: &provider.ItemError{Reason: "http 400"}}
	stats, err := summarize.Run(context.Background(), f.st, c, opts(f, "m"))
	var be *summarize.BreakerError
	if !errors.As(err, &be) || stats.Failed != summarize.BreakerThreshold || c.calls != summarize.BreakerThreshold {
		t.Fatalf("stats %+v err %v calls %d", stats, err, c.calls)
	}
}

func TestProviderDownAndAuthStopTheRunWithNothingMarked(t *testing.T) {
	f := basic(t)
	for _, want := range []error{provider.ErrDown, &provider.AuthError{Code: 401}} {
		c := &fakeSummarizer{err: want}
		stats, err := summarize.Run(context.Background(), f.st, c, opts(f, "m"))
		if err == nil || stats.Failed != 0 || c.calls != 1 {
			t.Fatalf("%v: stats %+v err %v calls %d", want, stats, err, c.calls)
		}
		if n := f.count(`SELECT count(*) FROM summaries`); n != 0 {
			t.Errorf("%v marked %d rows", want, n)
		}
	}
}

func TestLimitAndDailyCap(t *testing.T) {
	srv := summarizetest.New("m")
	defer srv.Close()
	f := basic(t)
	c := summarizer(t, srv, "m")

	o := opts(f, "m")
	o.Limit = 3
	stats, err := summarize.Run(context.Background(), f.st, c, o)
	if err != nil || stats.Calls != 3 || stats.Done[summarize.KindFunction] != 2 || stats.Done[summarize.KindChunk] != 1 {
		t.Fatalf("limit: %+v err %v", stats, err)
	}

	// a daily cap of 5 with 3 already used today lets 2 more through, then reports the cap
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	o = opts(f, "m")
	o.MaxPerDay = 5
	o.Now = func() time.Time { return now }
	if err := store.AddUsage(context.Background(), f.st.DB(), store.UsageSummarize, 4, now); err != nil {
		t.Fatal(err)
	}
	f.st.DB().Exec(`DELETE FROM summaries`) // 4 items pending again
	f.st.DB().Exec(`DELETE FROM summary_fts`)
	before := srv.Calls.Load()
	stats, err = summarize.Run(context.Background(), f.st, c, o)
	var capErr *summarize.ErrDailyCap
	if !errors.As(err, &capErr) || capErr.Used != 5 || capErr.Cap != 5 || srv.Calls.Load()-before != 1 {
		t.Fatalf("daily cap: %+v err %v calls %d", stats, err, srv.Calls.Load()-before)
	}
	if used, _ := store.UsageToday(context.Background(), f.st.DB(), store.UsageSummarize, now); used != 5 {
		t.Errorf("usage today = %d", used)
	}
	// the next UTC day continues
	tomorrow := now.Add(24 * time.Hour)
	o.Now = func() time.Time { return tomorrow }
	stats, err = summarize.Run(context.Background(), f.st, c, o)
	if err != nil || stats.Total() != 3 {
		t.Fatalf("next day: %+v err %v", stats, err)
	}
	// nothing left pending is not a cap hit, even with the cap used up
	o.MaxPerDay = 3
	if stats, err = summarize.Run(context.Background(), f.st, c, o); err != nil || stats.Calls != 0 {
		t.Fatalf("finished run at the cap: %+v err %v", stats, err)
	}
}

func TestOnlyOneRunAtATime(t *testing.T) {
	srv := summarizetest.New("m")
	defer srv.Close()
	f := basic(t)
	l, err := filelock.Try(filepath.Join(filepath.Dir(f.st.Path()), "summarize.lock"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = summarize.Run(context.Background(), f.st, summarizer(t, srv, "m"), opts(f, "m"))
	if !errors.Is(err, summarize.ErrLocked) || srv.Calls.Load() != 0 {
		t.Fatalf("err %v, calls %d", err, srv.Calls.Load())
	}
	l.Release()
	if _, err = summarize.Run(context.Background(), f.st, summarizer(t, srv, "m"), opts(f, "m")); err != nil {
		t.Fatal(err)
	}
}

func TestChangedOrMissingFilesAreSkippedNotSummarized(t *testing.T) {
	srv := summarizetest.New("m")
	defer srv.Close()
	f := basic(t)
	if err := os.WriteFile(filepath.Join(f.root, "lib", "a.sh"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stats, err := summarize.Run(context.Background(), f.st, summarizer(t, srv, "m"), opts(f, "m"))
	if err != nil || stats.Calls != 0 || stats.Skipped != 4 || f.count(`SELECT count(*) FROM summaries`) != 0 {
		t.Fatalf("stats %+v err %v", stats, err)
	}
}

func TestIdenticalContentIsSummarizedOnce(t *testing.T) {
	srv := summarizetest.New("m")
	defer srv.Close()
	f := newFixture(t)
	a := f.file("a.sh", script)
	b := f.file("b.sh", script)
	f.symbol(a, "function", "same", 1, 3, "x")
	f.symbol(b, "function", "same", 1, 3, "x")
	o := opts(f, "m")
	o.Kinds = []string{summarize.KindFunction}
	stats, err := summarize.Run(context.Background(), f.st, summarizer(t, srv, "m"), o)
	if err != nil || stats.Calls != 1 {
		t.Fatalf("stats %+v err %v", stats, err)
	}
	plans, _ := summarize.PlanFor(context.Background(), f.st.DB(), o.Fingerprint, []string{summarize.KindFunction}, summarize.Scope{}, false)
	if plans[0].Pending() != 0 || plans[0].Done != 1 {
		t.Errorf("plan %+v", plans[0])
	}
	counts, _ := summarize.CountAll(context.Background(), f.st.DB(), o.Fingerprint)
	if counts[0].Done != 2 || counts[0].Pending != 0 {
		t.Errorf("both symbols count as done: %+v", counts[0])
	}
}

func TestScopeKindsAndDryRunPlan(t *testing.T) {
	srv := summarizetest.New("m")
	defer srv.Close()
	f := basic(t)
	other := f.file("lib/b.sh", script)
	f.symbol(other, "function", "gamma", 1, 3, "bg")
	f.file("top.sh", script)
	db := f.st.DB()
	fp := opts(f, "m").Fingerprint

	plans, err := summarize.PlanFor(context.Background(), db, fp, nil, summarize.Scope{}, false)
	if err != nil || plans[0].New != 3 || plans[1].New != 4 { // chunks: 3 files + the property
		t.Fatalf("plan: %+v err %v", plans, err)
	}
	plans, _ = summarize.PlanFor(context.Background(), db, fp, []string{summarize.KindFunction}, summarize.Scope{PathPrefix: "lib"}, false)
	if len(plans) != 1 || plans[0].New != 3 {
		t.Errorf("directory scope: %+v", plans)
	}
	var gamma int64
	db.QueryRow(`SELECT id FROM symbols WHERE name='gamma'`).Scan(&gamma)
	plans, _ = summarize.PlanFor(context.Background(), db, fp, nil, summarize.Scope{SymbolID: gamma}, false)
	if plans[0].New != 1 || plans[1].New != 0 {
		t.Errorf("symbol scope: %+v", plans)
	}
	if srv.Calls.Load() != 0 {
		t.Fatal("a plan must not call the model")
	}
	o := opts(f, "m")
	o.Scope = summarize.Scope{SymbolID: gamma}
	stats, err := summarize.Run(context.Background(), f.st, summarizer(t, srv, "m"), o)
	if err != nil || stats.Calls != 1 || stats.Done[summarize.KindFunction] != 1 {
		t.Fatalf("scoped run: %+v err %v", stats, err)
	}
}

func TestFunctionKindsAndKindParsing(t *testing.T) {
	for _, k := range []string{"function", "method", "constructor", "class", "interface", "struct", "enum", "module", "namespace", "package", "operator"} {
		if !store.IsFunctionKind(k) {
			t.Errorf("%s should be a function kind", k)
		}
	}
	for _, k := range []string{"property", "variable", "field", "alias"} {
		if store.IsFunctionKind(k) {
			t.Errorf("%s should not be a function kind", k)
		}
	}
	if ks, err := summarize.ParseKinds("all"); err != nil || ks != nil {
		t.Errorf("all: %v %v", ks, err)
	}
	if ks, _ := summarize.ParseKinds("chunk"); len(ks) != 1 || ks[0] != summarize.KindChunk {
		t.Errorf("chunk: %v", ks)
	}
	if _, err := summarize.ParseKinds("tool"); err == nil {
		t.Error("an unknown kind must be rejected")
	}
	if got := summarize.KindsFromConfig([]string{"chunk"}); len(got) != 1 || got[0] != summarize.KindChunk {
		t.Errorf("kinds from config: %v", got)
	}
}

func TestInputIsClippedToMaxInputChars(t *testing.T) {
	srv := summarizetest.New("m")
	defer srv.Close()
	f := newFixture(t)
	id := f.file("big.sh", "f() {\n"+strings.Repeat("echo line of text\n", 400)+"}\n")
	f.symbol(id, "function", "f", 0, 401, "big")
	o := opts(f, "m")
	o.MaxInputChars = 500
	o.Kinds = []string{summarize.KindFunction}
	if _, err := summarize.Run(context.Background(), f.st, summarizer(t, srv, "m"), o); err != nil {
		t.Fatal(err)
	}
	users := srv.Users()
	if len(users) != 1 || len([]rune(users[0])) > 520 || !strings.Contains(users[0], "[...]") {
		t.Errorf("clipped input: %d runes\n%s", len([]rune(users[0])), users[0])
	}
}

func TestCancelledContextStopsWithoutMarking(t *testing.T) {
	srv := summarizetest.New("m")
	defer srv.Close()
	f := basic(t)
	ctx, cancel := context.WithCancel(context.Background())
	srv.OnCall = cancel // the first request cancels the run
	stats, err := summarize.Run(ctx, f.st, summarizer(t, srv, "m"), opts(f, "m"))
	if !errors.Is(err, context.Canceled) || stats.Failed != 0 {
		t.Fatalf("stats %+v err %v", stats, err)
	}
	if n := f.count(`SELECT count(*) FROM summaries WHERE status='failed'`); n != 0 {
		t.Errorf("a cancelled run marked %d items failed", n)
	}
}

type fakeSummarizer struct {
	err   error
	calls int
}

func (f *fakeSummarizer) Summarize(ctx context.Context, system, user string, maxTokens int) (string, error) {
	f.calls++
	return "", f.err
}
func (f *fakeSummarizer) Fingerprint() string              { return "fake:m" }
func (f *fakeSummarizer) Health(ctx context.Context) error { return nil }
