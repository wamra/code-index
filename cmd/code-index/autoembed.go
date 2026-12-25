package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
)

// embedProbeRetry is how long an edit-triggered automatic run trusts an earlier
// "the default embedder is not available" before asking the server again. A
// session-start run always asks (one request, a few hundred milliseconds at most).
const embedProbeRetry = 10 * time.Minute

// autoEmbed is the embedding step of an automatic run. It returns a clause for
// the run's summary line ("" when there is nothing to say) and whether the
// deadline cut the work short.
//
// A configured embedder (embed.enabled, provider or model set) behaves as it
// always did: with index.auto_embed on, the whole `index --embed` path runs and
// reports to errw. Its model is checked first
// (gateEmbedStage): a model the server lacks, or a server that does not answer,
// is one clause of the summary and nothing is sent. The built-in default embedder is quiet: no server or no
// model means nothing happens (the probe result is kept in the auto state so
// edit-triggered runs do not ask again for embedProbeRetry), and it never
// replaces vectors another embedder made. who names the command in the rare
// message (an error other than the server being absent): "index --hook" for an
// automatic run, "index" for a manual one (see runIndex).
func autoEmbed(ctx context.Context, st *store.Store, cfg config.Config, event string, state *autoState, who string, errw io.Writer) (clause string, cut bool) {
	if !*cfg.Index.AutoEmbed || !cfg.EmbedEnabled() {
		return "", false
	}
	if !cfg.EmbedImplicit() {
		// the model is checked first (once per process, and only when chunks wait), so
		// a model the server lacks or cannot load is one clause of the run summary and
		// no request is sent
		if err := gateEmbedStage(ctx, st, cfg); err != nil {
			if clause, ok := embedStopClause(ctx, st, cfg, err); ok {
				return clause, false
			}
		}
		runEmbed(ctx, st, cfg, io.Discard, errw)
		return "", false
	}
	stored, _ := st.Meta(ctx, "embed_fingerprint")
	pend, _ := embed.Pending(ctx, st)
	if pend == 0 && stored != "" {
		sp := 0
		if cfg.EmbedSummaries() {
			_, sp, _, _ = store.SummaryEmbedCounts(ctx, st.DB(), stored)
		}
		if sp == 0 {
			return "", false // nothing new to embed: no probe, no request
		}
	}
	now := time.Now()
	if event == eventEdit && state.EmbedProbe != "" && state.EmbedProbe != provider.ProbeOK &&
		now.Sub(time.UnixMilli(state.EmbedProbeMS)) < embedProbeRetry {
		return "", false
	}
	emb, probe, err := buildEmbedder(ctx, cfg, st)
	state.EmbedProbeMS = now.UnixMilli()
	if !probe.ok() {
		state.EmbedProbe = probe.State
		return "", false
	}
	state.EmbedProbe = provider.ProbeOK
	if err != nil {
		fmt.Fprintf(errw, "%s: embed: %v\n", who, err)
		return "", false
	}
	if stored != "" && stored != emb.Fingerprint() {
		return fmt.Sprintf("kept the vectors made with %s; `code-index index --embed` re-embeds with %s", stored, emb.Fingerprint()), false
	}
	capN, _ := cfg.Embed.DailyCap()
	res, err := embed.DrainAll(metrics.With(ctx, metricsFor(st, errw)), st, emb, embed.Opts{MaxPerDay: capN, Summaries: cfg.EmbedSummaries()})
	if res.Chunks > 0 {
		clause = fmt.Sprintf("embedded %d chunk(s)", res.Chunks)
		if res.Summaries > 0 {
			clause += fmt.Sprintf(" and %d summary(ies)", res.Summaries)
		}
	}
	switch {
	case ctx.Err() != nil:
		left, _ := embed.Pending(context.WithoutCancel(ctx), st)
		if clause != "" {
			clause += "; "
		}
		return clause + fmt.Sprintf("embedding paused at the deadline, %d chunk(s) pending (the next run continues)", left), true
	case err == nil, errors.Is(err, embed.ErrLocked):
	case errors.Is(err, provider.ErrDown):
		state.EmbedProbe = provider.ProbeNoServer // went away between probe and use: retry later, quietly
	default:
		var capErr *embed.ErrDailyCap
		if errors.As(err, &capErr) {
			return clause + "; " + capErr.Error(), false
		}
		fmt.Fprintf(errw, "%s: embed: %v\n", who, err)
	}
	return clause, false
}
