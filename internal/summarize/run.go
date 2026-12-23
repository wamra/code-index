package summarize

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarycache"
)

// batchSize is how many items one query reads.
const batchSize = 50

// Opts tunes Run.
type Opts struct {
	// Root is the workspace root, where the source files are read.
	Root string
	// Fingerprint is the summarizer's (see Fingerprint). Required.
	Fingerprint string
	// Kinds restricts what runs (KindFunction, KindChunk); empty means both.
	Kinds []string
	Scope Scope
	// Limit stops the run after this many model calls (0 = no limit). The
	// caller folds --limit and summarize.max_items_per_run into it.
	Limit int
	// MaxPerDay caps model calls per UTC day across runs (0 = unlimited).
	MaxPerDay int
	// Budget stops the run, between two items, once this much time has passed
	// since it started (0 = no limit). The item being summarized when the time
	// is up finishes; Stats.BudgetReached tells the run stopped for this reason.
	Budget time.Duration
	// Force summarizes every item in scope again, summarized or not.
	Force         bool
	MaxTokens     int
	MaxInputChars int
	// Now is the clock of the daily counter (nil = time.Now).
	// Cache is the machine-wide summary cache (nil = none): looked up before
	// each model call (not under Force) and filled after it.
	Cache *summarycache.Cache
	Now   func() time.Time
	// Log, when set, gets one line per item.
	Log io.Writer
}

// Stats is the outcome of a Run.
type Stats struct {
	Done     map[string]int // summaries written, per kind
	Failed   int            // items marked failed
	Timeouts int            // items that timed out (left pending)
	Skipped  int            // items whose file changed or vanished since indexing (left pending)
	Calls    int            // requests sent to the model
	Hits     int            // items filled from the summary cache during the run
	// BudgetReached is set when the run stopped because Opts.Budget ran out
	// while items were still pending.
	BudgetReached bool
}

// Total is the number of summaries written.
func (s Stats) Total() int {
	n := 0
	for _, v := range s.Done {
		n += v
	}
	return n
}

// Run summarizes the pending items of the selected kinds, functions first.
//
// Pending means: no summary for the item's content key, a summary made by
// another summarizer (another fingerprint), or, after those, a failed one that
// has failed fewer than store.MaxSummaryAttempts times (it is retried on a later
// run, once per run). Every item in scope is tried once under Force. Items that
// share a content key are summarized once.
//
// It stops on the Limit, on the daily cap (*ErrDailyCap), when the provider is
// down or rejects the credentials (the error wraps provider.ErrDown or
// provider.ErrAuth), after BreakerThreshold identical item failures in a row or
// TimeoutLimit timeouts in a row, when the model would run off this machine
// (provider.ErrRemoteModel, before anything is sent or counted), and when ctx
// ends. What was written before stays.
func Run(ctx context.Context, st *store.Store, c provider.Summarizer, o Opts) (Stats, error) {
	stats := Stats{Done: map[string]int{}}
	defer metrics.From(ctx).Flush() // what summarizeOne counted, when ctx carries a metrics log
	l, err := filelock.Try(filepath.Join(filepath.Dir(st.Path()), "summarize.lock"))
	if errors.Is(err, filelock.ErrLocked) {
		return stats, ErrLocked
	}
	if err != nil {
		return stats, err
	}
	defer l.Release()
	// a server that cannot be asked fails at the first request instead
	if err := provider.Verify(ctx, c); errors.Is(err, provider.ErrRemoteModel) {
		return stats, err
	}

	db := st.DB()
	if _, err := store.BackfillSummaryKeys(ctx, db); err != nil {
		return stats, err
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	kinds := o.Kinds
	if len(kinds) == 0 {
		kinds = []string{KindFunction, KindChunk}
	}
	// one tick back: a coarse clock (Windows) can report no time passed, and a
	// budget shorter than its tick must still end the run
	began := time.Now().Add(-time.Nanosecond)
	overBudget := func() bool {
		if o.Budget > 0 && time.Since(began) >= o.Budget {
			stats.BudgetReached = true
		}
		return stats.BudgetReached
	}
	passes := []string{predNew, predRetry}
	if o.Force {
		passes = []string{predAll}
	}
	src := &sources{root: o.Root}
	tried := map[string]bool{}
	brk := &breaker{}

	// budget returns how many more calls may be made (-1 = unlimited), or why none can.
	budget := func() (int, error) {
		left := -1
		if o.Limit > 0 {
			left = o.Limit - stats.Calls
			if left <= 0 {
				return 0, nil
			}
		}
		if o.MaxPerDay > 0 {
			used, err := store.UsageToday(ctx, db, store.UsageSummarize, now())
			if err != nil {
				return 0, err
			}
			if used >= o.MaxPerDay {
				plans, err := PlanFor(ctx, db, o.Fingerprint, kinds, o.Scope, o.Force)
				if err != nil {
					return 0, err
				}
				pending := 0
				for _, p := range plans {
					pending += p.Pending()
				}
				more := pending > 0
				if o.Force { // every item in scope stays "pending" under --force; count the ones already tried
					more = pending > len(tried)
				}
				if more {
					return 0, &ErrDailyCap{Used: used, Cap: o.MaxPerDay}
				}
				return 0, nil
			}
			if r := o.MaxPerDay - used; left < 0 || r < left {
				left = r
			}
		}
		return left, nil
	}

	for _, kind := range kinds {
		for _, pass := range passes {
			cur := cursor{}
			for {
				if err := ctx.Err(); err != nil {
					return stats, err
				}
				if overBudget() {
					return stats, nil
				}
				left, err := budget()
				if err != nil {
					return stats, err
				}
				if left == 0 {
					return stats, nil
				}
				n := batchSize
				if left > 0 && left < n {
					n = left
				}
				items, err := load(ctx, db, kind, pass, o.Fingerprint, o.Scope, cur, n)
				if err != nil {
					return stats, err
				}
				if len(items) == 0 {
					break
				}
				cur = items[len(items)-1].pos
				for _, it := range items {
					if it.key != "" && tried[it.key] {
						continue
					}
					if it.key != "" {
						tried[it.key] = true
					}
					if why := src.open(it.path, it.fileSHA); why != "" {
						stats.Skipped++
						logf(o.Log, "skipped %s: %s; run `code-index sweep`", it.label(), why)
						continue
					}
					if it.key == "" {
						continue
					}
					if overBudget() {
						return stats, nil
					}
					if err := summarizeOne(ctx, st, c, o, src, it, &stats, brk, now); err != nil {
						return stats, err
					}
				}
			}
		}
	}
	return stats, nil
}

func logf(w io.Writer, format string, a ...any) {
	if w != nil {
		fmt.Fprintf(w, format+"\n", a...)
	}
}

// breaker counts consecutive identical item failures and consecutive timeouts.
type breaker struct {
	reason   string
	n        int
	timeouts int
}

func (b *breaker) success() { b.reason, b.n, b.timeouts = "", 0, 0 }

// summarizeOne makes one model call for it and stores the outcome. A non-nil
// error stops the run.
func summarizeOne(ctx context.Context, st *store.Store, c provider.Summarizer, o Opts, src *sources, it item, stats *Stats, brk *breaker, now func() time.Time) error {
	db := st.DB()
	system := FunctionPrompt
	if it.kind == KindChunk {
		system = ChunkPrompt
	}
	// another process may have written it since the run began
	if !o.Force {
		key := summarycache.Key{Content: it.key, Fingerprint: o.Fingerprint}
		if text, ok := o.Cache.Get(ctx, []summarycache.Key{key})[key]; ok {
			if err := store.SummaryOK(ctx, db, it.key, it.kind, o.Fingerprint, text); err != nil {
				return err
			}
			stats.Hits++
			logf(o.Log, "reused %s", it.label())
			return nil
		}
	}
	input := it.input(src.source(it.start, it.end), o.MaxInputChars)
	// counted before the request, so a call that times out or is cut short still counts
	if err := store.AddUsage(context.WithoutCancel(ctx), db, store.UsageSummarize, 1, now()); err != nil {
		return err
	}
	stats.Calls++
	var usage provider.Usage
	start := time.Now()
	text, err := c.Summarize(provider.WithUsage(ctx, &usage), system, input, o.MaxTokens)
	charsOut := len(text)
	if err == nil {
		text = normalize(text)
		if text == "" {
			err = &provider.ItemError{Reason: "empty"}
		}
		if AfterReply != nil {
			AfterReply()
		}
	}
	call := metrics.Call{Stage: metrics.StageSummarize, Model: o.Fingerprint, Items: 1, CharsIn: len(system) + len(input), CharsOut: charsOut,
		TokIn: usage.In.Load(), TokOut: usage.Out.Load(), Start: start, Dur: time.Since(start)}
	if err != nil {
		call.Failed = 1
	}
	metrics.From(ctx).Model(call)
	var ie *provider.ItemError
	switch {
	case err == nil:
		// the folder db first, then the cache: a run that dies between the two
		// leaves a summary that the next run copies over
		if err := store.SummaryOK(ctx, db, it.key, it.kind, o.Fingerprint, text); err != nil {
			return err
		}
		o.Cache.Put(ctx, []summarycache.Row{{Key: summarycache.Key{Content: it.key, Fingerprint: o.Fingerprint}, Kind: it.kind, Text: text}})
		brk.success()
		stats.Done[it.kind]++
		logf(o.Log, "summarized %s", it.label())
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &ie) && ie.Reason == "timeout":
		stats.Timeouts++
		brk.reason, brk.n = "", 0
		brk.timeouts++
		logf(o.Log, "timed out: %s; stays pending", it.label())
		if brk.timeouts >= TimeoutLimit {
			return ErrTimeouts
		}
		return nil
	case errors.As(err, &ie):
		if err := store.SummaryFail(ctx, db, it.key, it.kind, o.Fingerprint, ie.Reason); err != nil {
			return err
		}
		stats.Failed++
		brk.timeouts = 0
		if ie.Reason != brk.reason {
			brk.reason, brk.n = ie.Reason, 0
		}
		brk.n++
		logf(o.Log, "failed %s: %s", it.label(), ie.Reason)
		if brk.n >= BreakerThreshold {
			return &BreakerError{Reason: ie.Reason}
		}
		return nil
	}
	return err // provider down, authentication, anything else: stop, nothing is marked
}

// normalize makes a model reply one line of at most maxSummaryRunes.
func normalize(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxSummaryRunes {
		s = string(r[:maxSummaryRunes])
	}
	return s
}
