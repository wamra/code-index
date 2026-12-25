package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

func cmdSearch(args []string, out, errw io.Writer) int {
	cw := metrics.NewCountingWriter(out) // every output form is counted for the savings statistics
	out = cw
	fs := newFlags("search", errw)
	mode := fs.String("mode", "auto", "auto|vector|fts|hybrid")
	k := fs.Int("k", config.DefaultSearchK, "max hits (default: search.default_k, 10)")
	kind := fs.String("kind", "", "symbol kind (function, class, method, ...), file, or text (only body text: comments, literals and code inside functions)")
	lang := fs.String("lang", "", "language name from the config")
	pathSub := fs.String("path", "", "only files whose path matches: plain text is a substring; text with * ? or [ is a glob on the path (no slash: the base name at any depth, with a slash: from the repo root, ** crosses directories, e.g. '*_test.go', 'internal/**/*.go'); re:REGEX is a Go regular expression tested unanchored on the path (e.g. 're:^cmd/.*\\.go$'); wider candidate lists (search.path_filter_multiplier, search.path_filter_max) make up for the filtering")
	asJSON := fs.Bool("json", false, "print JSON")
	explain := fs.Bool("explain", false, "with --json: add an explain object (search-explain/1): the route and why, per-stage timing, each leg's rank and own score for the hits and for up to 200 candidates, cosines of the hits to the query, and their position in the `vectors` map when one was made; the run is not written to the statistics log")
	explainTerms := fs.Bool("explain-terms", false, "with --explain: also embed each query term on its own and give its cosine to the hits")
	peers := fs.Bool("peers", false, "also search paths.peers (read-only); --peers=false switches search.include_peers off for this call")
	within := fs.String("within", "", "only hits in the call-graph neighbourhood of SYMBOL (resolved like graph's TARGET)")
	withinDir := fs.String("within-dir", "both", "with --within: in (everything that reaches SYMBOL), out (everything it reaches) or both")
	withinDepth := fs.Int("within-depth", scopeDefaultDepth, "with --within: hops to walk (1 to 10)")
	rankCentrality := fs.Bool("rank-centrality", false, "add a call-graph fan-in leg to the ranking (config: search.rank_centrality); --rank-centrality=false turns the config key off for this call")
	var peerDirs stringList
	fs.Var(&peerDirs, "peer", "also search the repo at DIR, read-only (repeatable)")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	kSet, peersSet, centralSet, withinOpt := false, false, false, false
	fs.Visit(func(f *flag.Flag) {
		kSet = kSet || f.Name == "k"
		peersSet = peersSet || f.Name == "peers"
		centralSet = centralSet || f.Name == "rank-centrality"
		withinOpt = withinOpt || f.Name == "within-dir" || f.Name == "within-depth"
	})
	if (*within == "" && withinOpt) || (*within != "" && (*withinDepth < 1 || (*withinDir != "in" && *withinDir != "out" && *withinDir != "both") || *peers || len(peerDirs) > 0)) {
		fmt.Fprintln(errw, scopeUsage)
		return 2
	}
	if len(pos) == 0 {
		fmt.Fprintln(errw, "search: QUERY is required")
		return 2
	}
	if *explain && !*asJSON {
		fmt.Fprintln(errw, "search: --explain needs --json")
		return 2
	}
	if *explainTerms && !*explain {
		fmt.Fprintln(errw, "search: --explain-terms needs --explain")
		return 2
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "search: %v", err)
	}
	defer st.Close()
	cfg, _, _, err := loadConfig(root)
	if err != nil {
		return fail(errw, "search: %v", err)
	}
	emb, err := newSearchEmbedder(cfg, st)
	if errors.Is(err, provider.ErrRemoteModel) && *mode != search.ModeVector {
		// a refused model gets no query: search the text that is here
		fmt.Fprintf(errw, "search: warning: %v; using full-text search\n", err)
		emb, err = nil, nil
	}
	if err != nil {
		return fail(errw, "search: %v", err)
	}
	limit := *k
	if !kSet || limit <= 0 {
		limit = cfg.Search.DefaultK
	}
	query := strings.Join(pos, " ")
	opts := search.Opts{
		Mode: *mode, K: limit, Tuning: cfg.Search, Kind: *kind, Lang: *lang, Path: *pathSub,
		Embedder: emb, Root: root, NoSummaryVectors: !cfg.EmbedSummaries(), NoBody: !cfg.Index.BodySearchOn(),
		Warn: func(m string) { fmt.Fprintf(errw, "search: warning: %s\n", m) },
	}
	asked, started, timing := *mode, time.Now(), search.Timing{}
	opts.Timing = &timing
	var ex *explainReq
	if *explain {
		ex = &explainReq{rec: &search.Explain{}, terms: *explainTerms, emb: emb, query: query, mode: asked, st: st}
		opts.Explain = ex.rec
	}
	if centralSet {
		opts.Centrality = *rankCentrality
	} else {
		opts.Centrality = cfg.Search.RankCentralityOn()
	}
	var scope *searchScope
	if *within != "" {
		var ok bool
		if scope, ok = resolveScope(context.Background(), st, root, *within, *withinDir, min(*withinDepth, graphMaxDepth), errw); !ok {
			return 1
		}
		opts.Scope = scope.IDs
		if *withinDepth > graphMaxDepth {
			fmt.Fprintf(errw, "search: --within-depth limited to %d\n", graphMaxDepth)
		}
	}
	withConfigured := cfg.Search.IncludePeersOn()
	if peersSet {
		withConfigured = *peers
	}
	if scope != nil && withConfigured {
		// the scope holds symbol ids of this repo; a peer's index has others
		fmt.Fprintln(errw, "search: --within searches this repo only; search.include_peers is ignored for this call")
		withConfigured = false
	}
	if withConfigured || len(peerDirs) > 0 {
		roots, err := peerRoots(cfg, withConfigured, peerDirs, root)
		if err != nil {
			return fail(errw, "search: %v", err)
		}
		if len(roots) > 0 {
			return searchMany(cw, st, root, roots, query, opts, emb, cfg, *asJSON, asked, started, &timing, ex, out, errw)
		}
	}
	hits, route, err := search.Run(context.Background(), st, query, opts)
	if err != nil {
		return searchFailure(errw, err, cfg)
	}
	took := time.Since(started)
	rc := printHits(hits, route, *asJSON, ex.doc(hits, route, took, ""), scope, out, errw)
	if ex == nil && rc == 0 { // an explained search is a test query: it stays out of the statistics
		if rec := metricsFor(st, errw); rec != nil {
			logSearch(rec, asked, route, limit, took, timing, hits, searchSaving(cw, root, hits))
		}
	}
	return rc
}

// explainReq is what `search --explain` carries: the recorder the search fills
// and what the explain object needs afterwards.
type explainReq struct {
	rec   *search.Explain
	terms bool
	emb   provider.Embedder
	query string
	mode  string
	st    *store.Store
}

// doc builds the explain object of the finished search (nil when --explain is
// off); note is appended to the reason.
func (x *explainReq) doc(hits []search.Hit, route string, took time.Duration, note string) *search.ExplainDoc {
	if x == nil {
		return nil
	}
	ctx := context.Background()
	d := x.rec.Build(ctx, x.st, x.mode, route, hits, took)
	if note != "" {
		d.Reason += "; " + note
	}
	if x.terms {
		d.AddTerms(ctx, x.emb, x.query)
	}
	return d
}

// searchFailure reports an error of the current repo's search.
func searchFailure(errw io.Writer, err error, cfg config.Config) int {
	switch {
	case errors.Is(err, provider.ErrAuth):
		return fail(errw, "search: authentication failed for %s (try --mode fts)", cfg.Embed.Provider)
	case errors.Is(err, provider.ErrDown):
		return fail(errw, "search: %s unreachable at %s (try --mode fts)", cfg.Embed.Provider, cfg.Embed.BaseURL)
	case errors.Is(err, search.ErrNoVectors) && cfg.EmbedImplicit():
		if why := semanticOffText(cfg, probeDefault(context.Background(), cfg)); why != "" {
			return fail(errw, "search: vector search unavailable: %s (try --mode fts)", strings.TrimPrefix(why, "semantic search is off: "))
		}
		return fail(errw, "search: vector search unavailable: no vectors yet for this index (the next automatic run, or `code-index index --embed`, adds them; try --mode fts)")
	case errors.Is(err, search.ErrNoVectors):
		return fail(errw, "search: %v (try --mode fts)", err)
	}
	return fail(errw, "search: %v", err)
}

// printHits prints the hits of one repo.
func printHits(hits []search.Hit, route string, asJSON bool, explain *search.ExplainDoc, scope *searchScope, out, errw io.Writer) int {
	if asJSON {
		if hits == nil {
			hits = []search.Hit{}
		}
		doc := map[string]any{"hits": hits, "route": route}
		if explain != nil {
			doc["explain"] = explain
		}
		if scope != nil {
			doc["scope"] = scope
		}
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return fail(errw, "search: %v", err)
		}
		fmt.Fprintln(out, string(b))
		return 0
	}
	for _, h := range hits {
		stale := ""
		if h.Stale != "" {
			stale = "  [stale: " + h.Stale + "]"
		}
		if h.TargetKind == "text" {
			fmt.Fprintf(out, "[%.3f] text  %s:%d-%d%s\n", h.Score, h.Path, h.Line, max(h.EndLine, h.Line), stale)
			fmt.Fprintf(out, "        %d: %s\n", h.MatchLine, h.Snippet)
			continue
		}
		fmt.Fprintf(out, "[%.3f] %s %s  %s:%d%s\n", h.Score, h.Kind, h.Qualified, h.Path, h.Line, stale)
		if h.Signature != "" {
			fmt.Fprintf(out, "        %s\n", oneLine(h.Signature, 160))
		}
		if h.Summary != "" {
			fmt.Fprintf(out, "        %s\n", oneLine(h.Summary, 160))
		}
	}
	fmt.Fprintf(out, "route: %s\n", route)
	if scope != nil {
		fmt.Fprintln(out, scope.line())
	}
	return 0
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// searchMany is search over the current repo and its peers (see searchPeers).
// When no peer could be searched the output is the one of a single repo.
func searchMany(cw *metrics.CountingWriter, st *store.Store, root string, roots []string, query string, opts search.Opts, emb provider.Embedder, cfg config.Config, asJSON bool, asked string, started time.Time, timing *search.Timing, ex *explainReq, out, errw io.Writer) int {
	results, merged, err := searchPeers(context.Background(), st, root, roots, query, opts, emb, errw)
	if err != nil {
		return searchFailure(errw, err, cfg)
	}
	// only the own index is measured: its own answer, not the peers' hits
	took := time.Since(started)
	logOwn := func() {
		if ex == nil {
			if rec := metricsFor(st, errw); rec != nil {
				logSearch(rec, asked, results[0].Route, opts.K, took, *timing, results[0].Hits, searchSaving(cw, root, results[0].Hits))
			}
		}
	}
	if len(results) == 1 {
		rc := printHits(results[0].Hits, results[0].Route, asJSON, ex.doc(results[0].Hits, results[0].Route, took, "no peer could be searched"), nil, out, errw)
		if rc == 0 {
			logOwn()
		}
		return rc
	}
	defer logOwn()
	type repoInfo struct {
		Repo  string `json:"repo"`
		Root  string `json:"root"`
		Route string `json:"route"`
		Hits  int    `json:"hits"`
	}
	var parts []string
	var repos []repoInfo
	for _, r := range results {
		parts = append(parts, r.Label+": "+r.Route)
		repos = append(repos, repoInfo{r.Label, r.Root, r.Route, len(r.Hits)})
	}
	route := fmt.Sprintf("rank fusion over %d repos (%s)", len(results), strings.Join(parts, "; "))
	if asJSON {
		if merged == nil {
			merged = []repoHit{}
		}
		doc := map[string]any{"hits": merged, "route": route, "repos": repos}
		if d := ex.doc(results[0].Hits, results[0].Route, time.Since(started), fmt.Sprintf("explains the current repo only (its own %d hits, own route %q); the %d peer repos are not explained", len(results[0].Hits), results[0].Route, len(results)-1)); d != nil {
			doc["explain"] = d
		}
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return fail(errw, "search: %v", err)
		}
		fmt.Fprintln(out, string(b))
		return 0
	}
	for _, h := range merged {
		stale := ""
		if h.Stale != "" {
			stale = "  [stale: " + h.Stale + "]"
		}
		if h.TargetKind == "text" {
			fmt.Fprintf(out, "[%.3f] text  %s:%d-%d  (repo: %s)%s\n", h.Score, h.Path, h.Line, max(h.EndLine, h.Line), h.Repo, stale)
			fmt.Fprintf(out, "        %d: %s\n", h.MatchLine, h.Snippet)
			continue
		}
		fmt.Fprintf(out, "[%.3f] %s %s  %s:%d  (repo: %s)%s\n", h.Score, h.Kind, h.Qualified, h.Path, h.Line, h.Repo, stale)
		if h.Signature != "" {
			fmt.Fprintf(out, "        %s\n", oneLine(h.Signature, 160))
		}
		if h.Summary != "" {
			fmt.Fprintf(out, "        %s\n", oneLine(h.Summary, 160))
		}
	}
	fmt.Fprintf(out, "route: %s\n", route)
	return 0
}
