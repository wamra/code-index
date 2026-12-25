package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarize"
)

// The model checks of a run. Before an embed drain or a summarize run uses a
// model, provider.Gate asks the driver whether the model is installed and
// loaded, and loads it when it is installed but cold (warmup.mode,
// warmup.timeout_s). A run with nothing to send asks nothing, and a model found
// ready is not asked about again in this process.

// warmupTimeout is warmup.timeout_s as a duration.
func warmupTimeout(cfg config.Config) time.Duration {
	return time.Duration(cfg.Warmup.TimeoutS) * time.Second
}

// embedWhere names the embedder's server for messages.
func embedWhere(c config.Config) string {
	if c.Embed.Provider == provider.Bedrock {
		return "AWS Bedrock"
	}
	return c.Embed.BaseURL
}

// embedWarmup is how a drain prepares the embedder of cfg.
func embedWarmup(cfg config.Config) embed.Warmup {
	return embed.Warmup{Mode: cfg.Warmup.Mode, Timeout: warmupTimeout(cfg), Model: cfg.Embed.Model, Where: embedWhere(cfg)}
}

// gateSummarizer checks the summary model of cfg (see provider.Gate).
func gateSummarizer(ctx context.Context, cfg config.Config, s provider.Summarizer) error {
	sc := cfg.Summarize
	where := sc.BaseURL
	if sc.Provider == provider.Bedrock {
		where = "AWS Bedrock"
	}
	return provider.Gate(ctx, s, cfg.Warmup.Mode, warmupTimeout(cfg), sc.Model, where)
}

// gateEmbedStage checks the model of a configured embedder (not the built-in
// default, which has its own silent probe) before an embed run, when chunks or
// summaries wait for a vector. It returns nil when there is nothing to check;
// otherwise what provider.Gate returned.
func gateEmbedStage(ctx context.Context, st *store.Store, cfg config.Config) error {
	if !cfg.EmbedEnabled() || cfg.EmbedImplicit() {
		return nil
	}
	emb, err := newEmbedder(cfg, st)
	if err != nil || emb == nil {
		return nil // the run reports it
	}
	if need, err := embed.NeedsModel(ctx, st, emb, cfg.EmbedSummaries()); err != nil || !need {
		return nil
	}
	wu := embedWarmup(cfg)
	return provider.Gate(ctx, emb, wu.Mode, wu.Timeout, wu.Model, wu.Where)
}

// summarizeWaiting is the number of items a summarize run of the whole index
// would send now (0 while embedding goes first, or when summaries are off).
func summarizeWaiting(ctx context.Context, st *store.Store, cfg config.Config) int {
	sc := cfg.Summarize
	if sc.Enabled != nil && !*sc.Enabled {
		return 0
	}
	plans, err := summarize.PlanFor(ctx, st.DB(), summarize.Fingerprint(sc), summarize.KindsFromConfig(sc.Kinds), summarize.Scope{}, false)
	if err != nil {
		return 0
	}
	n := 0
	for _, p := range plans {
		n += p.Pending()
	}
	if n == 0 || embedBacklog(ctx, st, cfg) > 0 {
		return 0
	}
	return n
}

// gateSummarizeStage checks the summary model when a summarize run would send
// something. Nothing waiting, or a summarizer that cannot be built, is nil.
func gateSummarizeStage(ctx context.Context, st *store.Store, cfg config.Config) error {
	if summarizeWaiting(ctx, st, cfg) == 0 {
		return nil
	}
	s, err := provider.NewSummarizer(cfg.Summarize)
	if err != nil {
		return nil
	}
	return gateSummarizer(ctx, cfg, s)
}

// prepareModelStages is the model check of an automatic run, made before the
// clock of the model stages (index.auto_model_s) starts so that loading a model
// is not charged to it. It checks the first stage that has something to send:
// the configured embedder when chunks wait for a vector, else the summary model
// when index.auto_summarize is on and nothing waits for embedding. The outcome
// is kept for the process: the stages that follow report it (Missing, Down, a
// load that did not finish) without asking the server again.
func prepareModelStages(ctx context.Context, st *store.Store, cfg config.Config) {
	if *cfg.Index.AutoEmbed {
		_ = gateEmbedStage(ctx, st, cfg)
	}
	if *cfg.Index.AutoSummarize {
		_ = gateSummarizeStage(ctx, st, cfg)
	}
}

// embedStopClause says why an automatic embed run did not start, for the
// summary line of the run; ok is false for an error that is not a model check
// (a refused model, rejected credentials, a cancelled run), which the run itself
// reports as it always did.
func embedStopClause(ctx context.Context, st *store.Store, cfg config.Config, err error) (clause string, ok bool) {
	left, _ := embed.Pending(context.WithoutCancel(ctx), st)
	var missing *provider.MissingError
	var warmErr *provider.WarmError
	switch {
	case errors.As(err, &missing):
		return fmt.Sprintf("embedding skipped: model %s is not installed at %s; %d chunk(s) stay pending", missing.Model, missing.Where, left), true
	case errors.As(err, &warmErr):
		return fmt.Sprintf("embedding skipped: %v (warmup.timeout_s is %d); %d chunk(s) stay pending", warmErr, cfg.Warmup.TimeoutS, left), true
	case errors.Is(err, provider.ErrDown):
		return fmt.Sprintf("embedding skipped: no answer from %s; %d chunk(s) stay pending", embedWhere(cfg), left), true
	}
	return "", false
}

// embedStopped reports an embed run that a model check stopped, and returns the
// exit code; ok is false when err is not one of those.
func embedStopped(ctx context.Context, st *store.Store, cfg config.Config, err error, errw io.Writer) (code int, ok bool) {
	left, _ := embed.Pending(context.WithoutCancel(ctx), st)
	var missing *provider.MissingError
	var warmErr *provider.WarmError
	switch {
	case errors.As(err, &missing):
		return fail(errw, "embed: model %s is not installed at %s; %d chunk(s) stay pending", missing.Model, missing.Where, left), true
	case errors.As(err, &warmErr):
		return fail(errw, "embed: %v (server reachable, warmup.timeout_s is %d); %d chunk(s) stay pending", warmErr, cfg.Warmup.TimeoutS, left), true
	}
	return 0, false
}

// summarizeStopped reports a summarize run that a model check stopped, and
// returns the exit code and the clause for the summary line of an automatic run.
// No item was touched: none is marked failed and no attempt is used.
func summarizeStopped(err error, cfg config.Config, errw io.Writer) (code int, note string) {
	sc := cfg.Summarize
	var missing *provider.MissingError
	var warmErr *provider.WarmError
	switch {
	case errors.As(err, &missing):
		return fail(errw, "summarize: model %s is not installed at %s; items stay pending", missing.Model, missing.Where),
			fmt.Sprintf("summarize skipped: model %s is not installed at %s; items stay pending", missing.Model, missing.Where)
	case errors.As(err, &warmErr):
		return fail(errw, "summarize: %v (server reachable, warmup.timeout_s is %d); items stay pending", warmErr, cfg.Warmup.TimeoutS),
			fmt.Sprintf("summarize skipped: %v; items stay pending", warmErr)
	case errors.Is(err, context.DeadlineExceeded):
		return fail(errw, "summarize: interrupted; what finished is stored, the rest stays pending"), "summarize paused at the deadline; the next run continues"
	case errors.Is(err, context.Canceled):
		return fail(errw, "summarize: interrupted; what finished is stored, the rest stays pending"), ""
	case errors.Is(err, provider.ErrAuth):
		return fail(errw, "summarize: authentication failed for %s (api_key_env %q: %s); items stay pending", sc.Provider, sc.APIKeyEnv, provider.KeyState(sc.APIKeyEnv)), ""
	case errors.Is(err, provider.ErrDown):
		return fail(errw, "summarize: %s unreachable at %s; items stay pending", sc.Provider, sc.BaseURL), ""
	}
	return fail(errw, "summarize: %v", err), ""
}
