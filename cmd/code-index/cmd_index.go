package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/workspace"
)

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func cmdIndex(args []string, out, errw io.Writer) int {
	fs := newFlags("index", errw)
	doEmbed := fs.Bool("embed", false, "embed pending chunks afterwards (always, with the configured embedder; a manual run embeds by itself only with the built-in local embedder)")
	noEmbed := fs.Bool("no-embed", false, "do not embed afterwards, not even with the built-in local embedder")
	doSummarize := fs.Bool("summarize", false, "summarize pending functions and chunks afterwards (calls the configured model)")
	force := fs.Bool("force", false, "re-index files even when unchanged")
	quiet := fs.Bool("quiet", false, "print only the summary")
	noEdges := fs.Bool("no-edges", false, "skip call-graph edges (LSP references, AST extractor)")
	hook := fs.Bool("hook", false, "automatic run: quiet, debounced, bounded, never fails the caller (see index.auto in the config)")
	stdinHook := fs.Bool("stdin-hook", false, "with --hook: read the Claude Code hook JSON from stdin (cwd, event, edited file)")
	event := fs.String("event", eventSession, "with --hook: what triggered the run, session or edit (--stdin-hook takes it from the hook JSON)")
	status := fs.Bool("status", false, "with --hook: print one status line on stdout")
	probe := fs.Bool("probe", false, "with --hook: decide only, run nothing; print {\"state\":\"indexed|will_index|none\",\"reason\":...} (will_index: an automatic run would build the first index)")
	pos, err := parseInterspersed(fs, args)
	if err != nil && hookArgsPresent(args) {
		return 0 // a hook must never fail the host
	}
	if err == nil && len(pos) > 1 && hookArgsPresent(args) {
		fmt.Fprintln(errw, "index --hook: takes at most one PATH; nothing was done")
		return 0
	}
	if err != nil || len(pos) > 1 {
		fmt.Fprintln(errw, "index: usage: index [PATH] [--embed | --no-embed] [--summarize] [--force] [--no-edges] [--quiet] | index --hook [--stdin-hook] [--event session|edit] [--status] [--probe] [PATH]")
		return 2
	}
	if *doEmbed && *noEmbed {
		fmt.Fprintln(errw, "index: --embed and --no-embed together")
		return 2
	}
	if *hook {
		return cmdIndexHook(pos, *stdinHook, *event, *status, *probe, out, errw)
	}
	if *stdinHook || *status || *probe {
		fmt.Fprintln(errw, "index: --stdin-hook, --status and --probe need --hook")
		return 2
	}
	target := "."
	if len(pos) == 1 {
		target = pos[0]
	}
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		return fail(errw, "index: %s is not a directory", target)
	}
	root := workspace.Root(target)
	db, _, mv, err := dbFor(root)
	printNotes(errw, mv.Notes)
	if err != nil {
		return fail(errw, "index: %v", err)
	}
	if mv.Transient {
		// the older index is busy: creating a new one next to it would make the orphan permanent
		return fail(errw, "index: not creating %s while the index at the default location is in use", db)
	}
	st, err := store.Open(db)
	if err != nil {
		return fail(errw, "index: open database: %v", err)
	}
	defer st.Close()
	if workspace.InWorkspaceDir(root, db) {
		if p, err := workspace.EnsureExcluded(root); err != nil {
			fmt.Fprintf(errw, "index: could not exclude %s/ from git: %v\n", workspace.DirName, err)
		} else if p != "" {
			fmt.Fprintf(out, "added %s/ to %s\n", workspace.DirName, p)
		}
	} else if p, added, err := workspace.EnsureDBExcluded(root, db); err != nil {
		fmt.Fprintf(errw, "index: could not exclude the database from git: %v\n", err)
	} else if p != "" {
		fmt.Fprintf(out, "added the database and its lock files (%d entries) to %s\n", len(added), p)
	}
	return runIndex(st, root, *force, *doEmbed, *noEmbed, *doSummarize, *quiet, *noEdges, out, errw)
}

func cmdSweep(args []string, out, errw io.Writer) int {
	fs := newFlags("sweep", errw)
	doEmbed := fs.Bool("embed", false, "embed pending chunks afterwards (always, with the configured embedder; a manual run embeds by itself only with the built-in local embedder)")
	noEmbed := fs.Bool("no-embed", false, "do not embed afterwards, not even with the built-in local embedder")
	doSummarize := fs.Bool("summarize", false, "summarize pending functions and chunks afterwards (calls the configured model)")
	force := fs.Bool("force", false, "re-index files even when unchanged")
	quiet := fs.Bool("quiet", false, "print only the summary")
	noEdges := fs.Bool("no-edges", false, "skip call-graph edges (LSP references, AST extractor)")
	if _, err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if *doEmbed && *noEmbed {
		fmt.Fprintln(errw, "sweep: --embed and --no-embed together")
		return 2
	}
	st, root, err := openExisting(errw)
	if err != nil {
		return fail(errw, "sweep: %v", err)
	}
	defer st.Close()
	return runIndex(st, root, *force, *doEmbed, *noEmbed, *doSummarize, *quiet, *noEdges, out, errw)
}

func runIndex(st *store.Store, root string, force, doEmbed, noEmbed, doSummarize, quiet, noEdges bool, out, errw io.Writer) int {
	cfg, csrc, notes, err := loadConfig(root)
	printNotes(errw, notes)
	if err != nil {
		return fail(errw, "index: %v", err)
	}
	if len(cfg.Languages) == 0 {
		if csrc["discovery_state"] == config.DiscoveryOff {
			return fail(errw, "index: no languages: %s", csrc["discovery"])
		}
		return fail(errw, "index: no languages configured in %s and none discovered on this machine; run `code-index config init` or add them under \"languages\"", configPath())
	}
	ctx, stop := signal.NotifyContext(context.Background(), stopSignals()...)
	defer stop()
	var logw io.Writer = errw
	if quiet {
		logw = nil
	}
	res, err := indexer.Run(ctx, st, cfg, indexer.Options{Root: root, Force: force, Log: logw, NoEdges: noEdges})
	if err != nil {
		if errors.Is(err, indexer.ErrLocked) {
			return fail(errw, "index: %v", err)
		}
		return fail(errw, "index: %v", err)
	}
	registerRepo(root, st.Path(), "index", errw)
	fmt.Fprintf(out, "%s: %d file(s) of configured languages; indexed %d (%d symbols, %d chunks), unchanged %d, failed %d, deleted %d",
		root, res.Scanned, res.Indexed, res.Symbols, res.Chunks, res.Unchanged, res.Failed, res.Deleted)
	if res.TooLarge > 0 {
		fmt.Fprintf(out, ", skipped too large %d", res.TooLarge)
	}
	if res.Binary > 0 {
		fmt.Fprintf(out, ", skipped binary %d", res.Binary)
	}
	if res.BodyFilled > 0 {
		fmt.Fprintf(out, ", body text added for %d unchanged file(s)", res.BodyFilled)
	}
	fmt.Fprintf(out, " (%s)\n", res.Elapsed.Round(1e6))
	if res.EdgeLangs > 0 {
		fmt.Fprintf(out, "edges: %d written, %d alias symbol(s)", res.Edges, res.Aliases)
		if res.Relations > 0 {
			fmt.Fprintf(out, ", %d type relation(s)", res.Relations)
		}
		if res.Uses > 0 {
			fmt.Fprintf(out, ", %d usage(s)", res.Uses)
		}
		fmt.Fprintln(out)
	}
	for _, n := range res.Notes {
		fmt.Fprintf(errw, "index: note: %s\n", n)
	}
	for _, l := range sortedKeys(res.LangErrors) {
		fmt.Fprintf(errw, "index: language %s unusable: %s\n", l, res.LangErrors[l])
	}
	for _, fe := range res.FileErrors {
		fmt.Fprintf(errw, "index: failed %s\n", fe)
	}
	code := 0
	if res.Failed > 0 || len(res.LangErrors) > 0 {
		code = 1
	}
	// before embedding, so that reused summaries get their vectors in this run
	if clause, err := indexSummaryCache(ctx, st, cfg, errw); err != nil {
		code = fail(errw, "index: summaries: %v", err)
	} else if clause != "" {
		fmt.Fprintln(out, clause)
	}
	if doEmbed {
		if c := runEmbed(ctx, st, cfg, out, errw); c != 0 {
			code = c
		}
	}
	if !doEmbed && !noEmbed && cfg.EmbedImplicit() {
		// the built-in local embedder is used by every run, quietly: no server or no model means no
		// vectors and no message (the full-text index above is complete either way), and nothing
		// here changes the exit code. A configured embedder embeds only with --embed.
		if clause, _ := autoEmbed(ctx, st, cfg, eventSession, &autoState{}, "index", errw); clause != "" {
			fmt.Fprintln(out, clause)
		}
	}
	if doSummarize {
		// a disabled summarizer is a note here, not a failure of the index run
		if c, _, _ := runSummarize(ctx, st, root, cfg, sumOpts{quiet: quiet, budget: cfg.SummarizeBudget(), label: "the whole index"}, out, errw); c != 0 {
			code = c
		}
	}
	return code
}

func runEmbed(ctx context.Context, st *store.Store, cfg config.Config, out, errw io.Writer) int {
	emb, err := newEmbedder(cfg, st)
	if err != nil {
		return fail(errw, "embed: %v", err)
	}
	if emb == nil {
		if cfg.EmbedImplicit() {
			return fail(errw, "embed: %s", semanticOffText(cfg, probeDefault(ctx, cfg)))
		}
		return fail(errw, "embed: no embedder configured (set embed.enabled or embed.provider/model in %s); full-text search works without it", configPath())
	}
	cap, _ := cfg.Embed.DailyCap()
	res, err := embed.DrainAll(metrics.With(ctx, metricsFor(st, errw)), st, emb, embed.Opts{MaxPerDay: cap, Summaries: cfg.EmbedSummaries(), Warmup: embedWarmup(cfg)})
	if code, ok := embedStopped(ctx, st, cfg, err, errw); ok {
		return code
	}
	fmt.Fprintf(out, "embedded %d chunk(s) with %s\n", res.Chunks, emb.Fingerprint())
	if res.Summaries > 0 {
		fmt.Fprintf(out, "embedded %d summary(ies)\n", res.Summaries)
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, embed.ErrLocked):
		return fail(errw, "embed: another embedding run holds the lock")
	case errors.Is(err, provider.ErrAuth):
		return fail(errw, "embed: authentication failed for %s (api_key_env %q: %s)", cfg.Embed.Provider, cfg.Embed.APIKeyEnv, provider.KeyState(cfg.Embed.APIKeyEnv))
	case errors.Is(err, provider.ErrDown):
		return fail(errw, "embed: %s unreachable at %s; chunks stay pending", cfg.Embed.Provider, cfg.Embed.BaseURL)
	}
	return fail(errw, "embed: %v", err)
}
