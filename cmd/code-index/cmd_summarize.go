package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"slices"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarize"
)

const summarizeUsage = "summarize: usage: summarize [TARGET] [--kind function|chunk|all] [--limit N] [--force] [--dry-run] [--quiet] [--budget DURATION] [--ignore-backlog]"

// sumOpts are the settings of one summarize run that do not come from the config.
type sumOpts struct {
	kinds  []string // nil = summarize.kinds from the config
	limit  int
	force  bool
	dryRun bool
	quiet  bool
	// budget stops the run after this long (0 = no limit).
	budget time.Duration
	// ignoreBacklog summarizes even while chunks wait to be embedded.
	ignoreBacklog bool
	scope         summarize.Scope
	label         string // what the scope is, for messages
}

func cmdSummarize(args []string, out, errw io.Writer) int {
	fs := newFlags("summarize", errw)
	kind := fs.String("kind", "all", "function, chunk or all (default: summarize.kinds from the config)")
	limit := fs.Int("limit", 0, "send at most N items to the model in this run (0 = no limit besides the config's caps)")
	force := fs.Bool("force", false, "summarize every item in scope again, even when it has a current summary")
	dryRun := fs.Bool("dry-run", false, "count what is pending and say which model would be called; call nothing")
	quiet := fs.Bool("quiet", false, "print only the summary")
	budget := fs.Duration("budget", 0, "stop after this long (0 = no limit); default: summarize.budget_s, else the capacity preset's (10m, 30m with full)")
	ignoreBacklog := fs.Bool("ignore-backlog", false, "summarize even while chunks wait to be embedded (by default embedding comes first)")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) > 1 || *limit < 0 || *budget < 0 {
		fmt.Fprintln(errw, summarizeUsage)
		return 2
	}
	kinds, err := summarize.ParseKinds(*kind)
	if err != nil {
		fmt.Fprintf(errw, "summarize: %v\n", err)
		return 2
	}
	st, root, err := openExisting(errw)
	if err != nil {
		return fail(errw, "summarize: %v", err)
	}
	defer st.Close()
	so := sumOpts{kinds: kinds, limit: *limit, force: *force, dryRun: *dryRun, quiet: *quiet, ignoreBacklog: *ignoreBacklog, label: "the whole index"}
	if len(pos) == 1 {
		t, err := resolveTarget(context.Background(), st, root, pos[0])
		var amb *ambiguousError
		switch {
		case errors.As(err, &amb):
			fmt.Fprintf(errw, "summarize: %v\n", err)
			amb.print(errw)
			return 1
		case err != nil:
			return fail(errw, "summarize: %v", err)
		}
		so.scope, so.label = t.scope(), t.label
	}
	cfg, _, notes, err := loadConfig(root)
	printNotes(errw, notes)
	if err != nil {
		return fail(errw, "summarize: %v", err)
	}
	so.budget = cfg.SummarizeBudget()
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "budget" {
			so.budget = *budget
		}
	})
	ctx, stop := signal.NotifyContext(context.Background(), stopSignals()...)
	defer stop()
	code, off, _ := runSummarize(ctx, st, root, cfg, so, out, errw)
	if off {
		return 1
	}
	return code
}

// summarizerLine names the summarizer for messages: provider, model, endpoint
// and whether the source leaves the machine.
func summarizerLine(c provider.SummarizeConfig) string {
	where := c.BaseURL
	if c.Provider == provider.Bedrock {
		where = "AWS Bedrock"
		if c.Region != "" {
			where += " in " + c.Region
		}
	}
	kind := "local"
	if provider.Hosted(c.Provider, c.BaseURL) {
		kind = "hosted"
	}
	if provider.CheckModelName(c.Provider, c.BaseURL, c.Model) != nil {
		kind = "hosted cloud model, refused"
	}
	return fmt.Sprintf("%s %s at %s (%s)", c.Provider, c.Model, where, kind)
}

// runSummarize is `summarize` and the summarize step of `index --summarize`. It
// returns the exit code, whether summarize.enabled was false (which `summarize`
// reports as a failure and `index --summarize` as a note) and, for the summary
// line of an automatic run, a clause saying that the run was cut short or did
// not start ("" when it ran to its end or had nothing to do).
func runSummarize(ctx context.Context, st *store.Store, root string, cfg config.Config, so sumOpts, out, errw io.Writer) (code int, disabled bool, note string) {
	sc := cfg.Summarize
	if sc.Enabled != nil && !*sc.Enabled {
		if slices.Contains(cfg.PresetFromKeys(), "summarize.enabled") {
			fmt.Fprintf(errw, "summarize: disabled by the %s preset (%s); set summarize.enabled to true in %s, or preset to custom; no model was called\n", cfg.PresetName(), cfg.PresetLine(), configPath())
		} else {
			fmt.Fprintf(errw, "summarize: disabled (summarize.enabled is false in %s); no model was called\n", configPath())
		}
		return 0, true, ""
	}
	kinds := so.kinds
	if kinds == nil {
		kinds = summarize.KindsFromConfig(sc.Kinds)
	}
	fp := summarize.Fingerprint(sc)
	cache := openSummaryCache(cfg, errw)
	defer cache.Close()
	var cached cacheRun
	if !so.dryRun {
		var err error
		if cached, err = syncSummaryCache(ctx, st, cfg, cache, kinds, so.scope, !so.force); err != nil {
			return fail(errw, "summarize: %v", err), false, ""
		}
		cached.Misses = 0 // counted below as model calls
		saveCacheRun(ctx, st, cached)
		if cached.Hits > 0 {
			fmt.Fprintf(out, "summary cache: reused %d summary(ies), no model call\n", cached.Hits)
		}
	}
	plans, err := summarize.PlanFor(ctx, st.DB(), fp, kinds, so.scope, so.force)
	if err != nil {
		return fail(errw, "summarize: %v", err), false, ""
	}
	capN, capSrc := sc.DailyCap()
	runCap := sc.MaxItemsPerRun
	limit := so.limit
	if runCap > 0 && (limit == 0 || limit > runCap) {
		limit = runCap
	}
	pending := 0
	for _, p := range plans {
		pending += p.Pending()
	}

	if so.dryRun {
		fmt.Fprintf(out, "dry run: no model call was made\n")
		fmt.Fprintf(out, "summarizer:  %s; fingerprint %s\n", summarizerLine(sc), fp)
		fmt.Fprintf(out, "scope:       %s\n", so.label)
		for _, p := range plans {
			fmt.Fprintf(out, "%-12s %d pending (%d new, %d to retry), %d done, %d failed for good\n", p.Kind+":", p.Pending(), p.New, p.Retry, p.Done, p.Parked)
		}
		lim := "none"
		if limit > 0 {
			lim = fmt.Sprint(limit, " item(s)")
		}
		fmt.Fprintf(out, "budget:      %s\n", budgetText(so.budget))
		fmt.Fprintf(out, "limit:       %s per run", lim)
		if capN > 0 {
			used, _ := store.UsageToday(ctx, st.DB(), store.UsageSummarize, time.Now())
			fmt.Fprintf(out, "; %d of %d item(s) used today (UTC), cap: %s", used, capN, capSrc)
		} else {
			fmt.Fprintf(out, "; no daily cap (%s)", capSrc)
		}
		fmt.Fprintln(out)
		if err := provider.CheckModelName(sc.Provider, sc.BaseURL, sc.Model); err != nil {
			fmt.Fprintf(out, "a run would send nothing: %v\n", err)
			return 0, false, ""
		}
		fmt.Fprintf(out, "a run would send %d item(s)", pending)
		if limit > 0 && pending > limit {
			fmt.Fprintf(out, " (the first %d)", limit)
		}
		fmt.Fprintln(out)
		return 0, false, ""
	}

	if pending == 0 {
		fmt.Fprintf(out, "summarize: nothing to summarize in %s (%s)\n", so.label, fp)
		return 0, false, ""
	}
	if !so.ignoreBacklog {
		if n := embedBacklog(ctx, st, cfg); n > 0 {
			fmt.Fprintf(out, "summarize: stopped, %d chunks are waiting to be embedded; embedding comes first (run `code-index index --embed`, or pass --ignore-backlog)\n", n)
			return 0, false, fmt.Sprintf("summarize skipped: %d chunks are waiting to be embedded; embedding comes first", n)
		}
	}
	s, err := provider.NewSummarizer(sc)
	if err != nil {
		return fail(errw, "summarize: %v", err), false, ""
	}
	// The model is checked, and loaded when it is cold, before the budget starts (it
	// starts inside summarize.Run): the load is not charged to it. This is after the
	// early exits above, so a run with nothing to do loads nothing. A model the
	// server lacks, a server that does not answer and a load that does not finish
	// stop the run before any item is touched: nothing is marked failed and no
	// attempt is used.
	if gerr := gateSummarizer(ctx, cfg, s); gerr != nil {
		code, note := summarizeStopped(gerr, cfg, errw)
		return code, false, note
	}
	if provider.Hosted(sc.Provider, sc.BaseURL) {
		fmt.Fprintf(errw, "summarize: sending source code to %s\n", summarizerLine(sc))
	}
	var logw io.Writer = errw
	if so.quiet {
		logw = nil
	}
	stats, err := summarize.Run(metrics.With(ctx, metricsFor(st, errw)), st, s, summarize.Opts{
		Root: root, Fingerprint: fp, Kinds: kinds, Scope: so.scope,
		Limit: limit, MaxPerDay: capN, Force: so.force, Budget: so.budget,
		MaxTokens: sc.MaxTokens, MaxInputChars: sc.MaxInputChars, Log: logw, Cache: cache,
	})
	cached.Hits += stats.Hits
	if cache.Enabled() {
		cached.Misses = stats.Calls
	}
	saveCacheRun(ctx, st, cached)
	fmt.Fprintf(out, "summarized %d function(s) and %d chunk(s) with %s", stats.Done[summarize.KindFunction], stats.Done[summarize.KindChunk], fp)
	if stats.Failed > 0 {
		fmt.Fprintf(out, "; %d failed", stats.Failed)
	}
	if stats.Timeouts > 0 {
		fmt.Fprintf(out, "; %d timed out", stats.Timeouts)
	}
	if stats.Skipped > 0 {
		fmt.Fprintf(out, "; %d skipped (file changed since it was indexed: run `code-index sweep`)", stats.Skipped)
	}
	fmt.Fprintln(out)
	var capErr *summarize.ErrDailyCap
	var brk *summarize.BreakerError
	switch {
	case err == nil:
		if stats.BudgetReached {
			// under --force every item stays "pending", so only the run's own word counts
			if left, e := remaining(ctx, st, fp, kinds, so); so.force || (e == nil && left > 0) {
				fmt.Fprintf(out, "summarize: stopped at the budget of %s; remaining items stay pending (run again, or --budget 0 for no limit)\n", so.budget)
				return 0, false, ""
			}
		}
		if limit > 0 && stats.Calls >= limit {
			if left, e := remaining(ctx, st, fp, kinds, so); e == nil && left > 0 {
				fmt.Fprintf(out, "summarize: stopped at the limit of %d item(s); %d more stay pending\n", limit, left)
			}
		}
		return 0, false, ""
	case errors.As(err, &capErr):
		fmt.Fprintf(out, "summarize: %v (summarize.max_items_per_day)\n", capErr)
		return 0, false, ""
	case errors.Is(err, summarize.ErrLocked):
		return fail(errw, "summarize: another summarize run holds the lock"), false, ""
	case errors.Is(err, context.DeadlineExceeded):
		return fail(errw, "summarize: interrupted; what finished is stored, the rest stays pending"), false, "summarize paused at the deadline; the next run continues"
	case errors.Is(err, context.Canceled):
		return fail(errw, "summarize: interrupted; what finished is stored, the rest stays pending"), false, ""
	case errors.Is(err, provider.ErrAuth):
		return fail(errw, "summarize: authentication failed for %s (api_key_env %q: %s); items stay pending", sc.Provider, sc.APIKeyEnv, provider.KeyState(sc.APIKeyEnv)), false, ""
	case errors.Is(err, provider.ErrDown):
		return fail(errw, "summarize: %s unreachable at %s; items stay pending", sc.Provider, sc.BaseURL), false, ""
	case errors.As(err, &brk), errors.Is(err, summarize.ErrTimeouts):
		return fail(errw, "summarize: %v", err), false, ""
	}
	return fail(errw, "summarize: %v", err), false, ""
}

// budgetText is a budget for messages.
func budgetText(d time.Duration) string {
	if d <= 0 {
		return "none"
	}
	return d.String() + " per run"
}

// embedBacklog is the number of chunks waiting to be embedded when summarizing
// should let embedding go first, else 0. Nothing waits when embedding is off.
// The built-in default embedder (nothing configured, used only while a local
// server answers) counts only once it has embedded in this index (the stored
// embed_fingerprint), because before that nothing says the backlog will drain.
func embedBacklog(ctx context.Context, st *store.Store, cfg config.Config) int {
	if !cfg.EmbedEnabled() {
		return 0
	}
	if cfg.EmbedImplicit() {
		if fp, _ := st.Meta(ctx, "embed_fingerprint"); fp == "" {
			return 0
		}
	}
	n, err := embed.Pending(ctx, st)
	if err != nil {
		return 0
	}
	return n
}

func remaining(ctx context.Context, st *store.Store, fp string, kinds []string, so sumOpts) (int, error) {
	plans, err := summarize.PlanFor(ctx, st.DB(), fp, kinds, so.scope, false)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range plans {
		n += p.Pending()
	}
	return n, nil
}
