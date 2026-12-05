package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
)

// The built-in default embedder is a local Ollama with the default model. It is
// used only while the server answers and lists the model; otherwise everything
// works through full-text search, silently. A hosted provider is never the
// default: it needs embed.provider (or a model) in a trusted config.

// embedProbe is the outcome of asking the default embedder's server whether it
// can serve: a provider.Probe* state and the error behind a negative one.
type embedProbe struct {
	State string
	Err   error
}

func (p embedProbe) ok() bool { return p.State == provider.ProbeOK }

var (
	probeMu    sync.Mutex
	probeCache = map[string]embedProbe{}
)

// probeDefault probes the server of the default embedder once per process (the
// result, positive or negative, is kept for the life of the process).
func probeDefault(ctx context.Context, cfg config.Config) embedProbe {
	key := cfg.Embed.BaseURL + "|" + cfg.Embed.Model
	probeMu.Lock()
	defer probeMu.Unlock()
	if p, ok := probeCache[key]; ok {
		return p
	}
	state, err := provider.ProbeOllama(ctx, cfg.Embed.BaseURL, cfg.Embed.Model)
	p := embedProbe{state, err}
	probeCache[key] = p
	return p
}

// resetProbeCache forgets the probes of this process (tests).
func resetProbeCache() {
	probeMu.Lock()
	probeCache = map[string]embedProbe{}
	probeMu.Unlock()
}

// semanticOffText is the sentence that says why the default embedder is not in
// use and the commands that turn it on; "" while it is available.
func semanticOffText(cfg config.Config, p embedProbe) string {
	switch p.State {
	case provider.ProbeNoServer:
		return fmt.Sprintf("semantic search is off: no Ollama answers at %s. Start Ollama and run `ollama pull %s`; the next index run then adds the vectors. Search uses names and full text meanwhile", cfg.Embed.BaseURL, cfg.Embed.Model)
	case provider.ProbeNoModel:
		return fmt.Sprintf("semantic search is off: Ollama at %s does not have the model %s. Run `ollama pull %s`; the next index run then adds the vectors. Search uses names and full text meanwhile", cfg.Embed.BaseURL, cfg.Embed.Model, cfg.Embed.Model)
	case provider.ProbeRemote:
		return fmt.Sprintf("semantic search is off: %v (Ollama at %s). Search uses names and full text meanwhile", p.Err, cfg.Embed.BaseURL)
	}
	return ""
}

// embedderOffText says why no embedder is built for cfg ("" when one is).
func embedderOffText(cfg config.Config, p embedProbe) string {
	if !cfg.EmbedEnabled() {
		return "not configured: search uses names and full text only (embed.enabled is false or CODE_INDEX_EMBED is off)"
	}
	return semanticOffText(cfg, p)
}

// buildEmbedder makes the embedder of cfg (nil with no error when embeddings
// are off). The default embedder is also nil, silently, while its server does
// not answer or lacks the model; probe is that outcome (zero for a configured
// embedder, which is not probed: its failures are reported as before).
func buildEmbedder(ctx context.Context, cfg config.Config, st *store.Store) (provider.Embedder, embedProbe, error) {
	if !cfg.EmbedEnabled() {
		return nil, embedProbe{}, nil
	}
	var probe embedProbe
	if cfg.EmbedImplicit() {
		if probe = probeDefault(ctx, cfg); !probe.ok() {
			return nil, probe, nil
		}
	}
	ec := cfg.Embed.EmbedConfig
	if ec.Dims == 0 && st != nil {
		if d, err := st.VecDims(context.Background()); err == nil {
			ec.Dims = d
		}
	}
	emb, err := provider.NewEmbedder(ec)
	return emb, probe, err
}

// newEmbedder builds the embedder for embedding work (`index --embed`, automatic
// runs), or nil when embeddings are off or the default embedder is unavailable.
// When the model's vector size is unknown and st is given, the index's stored
// size is used.
func newEmbedder(cfg config.Config, st *store.Store) (provider.Embedder, error) {
	emb, _, err := buildEmbedder(context.Background(), cfg, st)
	return emb, err
}

// newSearchEmbedder is newEmbedder for queries. With the default embedder an
// index that has no vectors yet, or fewer vectors than chunks still waiting for
// one (a first embed the deadline cut), gets none: auto mode would otherwise
// search the embedded part only and skip the full-text leg, and the next
// automatic run is about to finish the job. The query stays silent and uses
// full text.
func newSearchEmbedder(cfg config.Config, st *store.Store) (provider.Embedder, error) {
	if cfg.EmbedImplicit() && st != nil {
		if fp, _ := st.Meta(context.Background(), "embed_fingerprint"); fp == "" {
			return nil, nil
		}
		if done, pend := embeddedAndPending(context.Background(), st); pend > done {
			return nil, nil
		}
	}
	return newEmbedder(cfg, st)
}

// embedderCheck adds the doctor line of the embedder and returns the embedder
// when there is one to check further (nil when embeddings are off, the default
// embedder is unavailable, or the configuration is unusable). The default
// embedder being unavailable is an ok line that names the commands that turn
// semantic search on; a configured embedder that fails its health check is a
// WARN, as before.
func embedderCheck(ctx context.Context, cfg config.Config, st *store.Store, add func(level, name, format string, a ...any)) provider.Embedder {
	emb, probe, err := buildEmbedder(ctx, cfg, st)
	switch {
	case err != nil:
		add("FAIL", "embedder", "%v", err)
		return nil
	case emb == nil && probe.State == provider.ProbeRemote:
		add("WARN", "embedder", "%s", embedderOffText(cfg, probe))
		return nil
	case emb == nil:
		add("ok", "embedder", "%s", embedderOffText(cfg, probe))
		return nil
	case cfg.EmbedImplicit():
		add("ok", "embedder", "default local embedder: %s %s reachable at %s (embed.enabled false or CODE_INDEX_EMBED=off turns it off)", cfg.Embed.Provider, cfg.Embed.Model, cfg.Embed.BaseURL)
		return emb
	}
	hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	herr := emb.Health(hctx)
	cancel()
	if errors.Is(herr, provider.ErrRemoteModel) {
		add("FAIL", "embedder", "%s %s: %v", cfg.Embed.Provider, cfg.Embed.Model, herr)
	} else if herr != nil {
		add("WARN", "embedder", "%s %s: %v", cfg.Embed.Provider, cfg.Embed.Model, herr)
	} else {
		add("ok", "embedder", "%s %s reachable (api key: %s)", cfg.Embed.Provider, cfg.Embed.Model, provider.KeyState(cfg.Embed.APIKeyEnv))
	}
	return emb
}

// semanticStatus is the "semantic:" line of `stats`: whether search by meaning
// is on for this index and, when it is off, the commands that turn it on. ""
// when the configuration cannot be loaded.
// embeddedAndPending counts the chunks that have a vector and those waiting for one.
func embeddedAndPending(ctx context.Context, st *store.Store) (done, pend int) {
	_ = st.DB().QueryRowContext(ctx, `SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`).Scan(&done)
	_ = st.DB().QueryRowContext(ctx, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`).Scan(&pend)
	return done, pend
}

func semanticStatus(ctx context.Context, st *store.Store, root string) string {
	cfg, _, _, err := loadConfig(root)
	if err != nil {
		return ""
	}
	emb, probe, err := buildEmbedder(ctx, cfg, st)
	efp, _ := st.Meta(ctx, "embed_fingerprint")
	switch {
	case !cfg.EmbedEnabled():
		return "off (embed.enabled is false or CODE_INDEX_EMBED is off): names and full text only"
	case errors.Is(err, provider.ErrRemoteModel):
		return "off: " + err.Error()
	case err != nil:
		return ""
	case emb == nil:
		return "off: " + strings.TrimPrefix(semanticOffText(cfg, probe), "semantic search is off: ")
	case efp == "":
		return "on (" + emb.Fingerprint() + "), no vectors yet: the next automatic run, or `code-index index --embed`, adds them"
	case efp != emb.Fingerprint():
		return "off for this index: its vectors were made with " + efp + ", the embedder is " + emb.Fingerprint() + "; `code-index index --embed` re-embeds"
	}
	if done, pend := embeddedAndPending(ctx, st); pend > 0 {
		return fmt.Sprintf("on (%d of %d chunk(s) embedded); the next automatic run, or `code-index index --embed`, adds the rest", done, done+pend)
	}
	return "on"
}
