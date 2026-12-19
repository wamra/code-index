package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

// stringList is a repeatable flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// expandDir is a --peer value: "~" and "~/x" are under the home directory, a
// relative path is relative to the working directory.
func expandDir(p string) (string, error) {
	if p == "~" {
		return homeDir(), nil
	}
	if r, err := config.ExpandPeer(p, homeDir()); err == nil {
		return r, nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("peer %q: %w", p, err)
	}
	return filepath.Clean(abs), nil
}

// peerRoots is the other repos to search: the configured paths.peers when
// configured is true, plus the --peer directories. A root that is the current
// repo, or a repeat, is dropped (compared by canonical path). The result is in
// canonical-path order, so the merge does not depend on how the list was
// written.
func peerRoots(cfg config.Config, configured bool, dirs []string, cur string) ([]string, error) {
	var all []string
	if configured {
		r, err := cfg.PeerRoots()
		if err != nil {
			return nil, err
		}
		all = append(all, r...)
	}
	for _, d := range dirs {
		r, err := expandDir(d)
		if err != nil {
			return nil, err
		}
		all = append(all, r)
	}
	seen := map[string]bool{config.CanonPath(cur): true}
	byKey := map[string]string{}
	var keys []string
	for _, r := range all {
		k := config.CanonPath(r)
		if seen[k] {
			continue
		}
		seen[k] = true
		byKey[k] = r
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = byKey[k]
	}
	return out, nil
}

// repoLabels names each root by its base name. Roots that share one get more of
// their path, parent by parent, until the labels differ ("a/proj", "b/proj"); two
// spellings of one root cannot occur here (peerRoots removes repeats).
func repoLabels(roots []string) []string {
	parts := make([][]string, len(roots))
	for i, r := range roots {
		p := filepath.ToSlash(strings.TrimPrefix(filepath.Clean(r), filepath.VolumeName(r)))
		var segs []string
		for _, s := range strings.Split(p, "/") {
			if s != "" {
				segs = append(segs, s)
			}
		}
		if len(segs) == 0 {
			segs = []string{filepath.VolumeName(r) + "/"}
		}
		parts[i] = segs
	}
	depth := make([]int, len(roots))
	for i := range depth {
		depth[i] = 1
	}
	label := func(i int) string {
		p := parts[i]
		return strings.Join(p[len(p)-min(depth[i], len(p)):], "/")
	}
	for {
		groups := map[string][]int{}
		for i := range roots {
			groups[label(i)] = append(groups[label(i)], i)
		}
		grew := false
		for _, g := range groups {
			if len(g) < 2 {
				continue
			}
			for _, i := range g {
				if depth[i] < len(parts[i]) {
					depth[i]++
					grew = true
				}
			}
		}
		if !grew {
			break
		}
	}
	out := make([]string, len(roots))
	for i := range roots {
		out[i] = label(i)
	}
	return out
}

// repoHit is a hit of a multi-repo search. Score is the fused rank score of the
// merged list (comparable only inside one call); RepoScore is the score the
// repo's own search gave it.
type repoHit struct {
	search.Hit
	Repo      string  `json:"repo"`
	Root      string  `json:"root"`
	Score     float64 `json:"score"`
	RepoScore float64 `json:"repo_score"`
}

// repoResult is one repo's ranked hits, best first.
type repoResult struct {
	Label, Root, Route string
	Hits               []search.Hit
}

// mergeRepos fuses the per-repo rankings by reciprocal rank: a hit at 0-based
// rank r in its repo scores 1/(rrfK+r+1), and hits are ordered by that score.
// The repos' own scores are never compared: they come from different routes
// (name rank, BM25, cosine, or a fusion of them) and BM25 depends on each
// index's own term statistics, so they are not on one scale. Ranks are. The
// effect is an interleaving by rank: every repo's best hit before every repo's
// second, and so on. Ties (the same rank in two repos) go to the repo earlier in
// results, which is the current repo first, then the peers in canonical-path
// order, so the same inputs always give the same list. k limits the result (k <= 0: all).
func mergeRepos(rrfK int, results []repoResult, k int) []repoHit {
	type item struct {
		h        repoHit
		repo, at int
	}
	var all []item
	for ri, r := range results {
		for rank, h := range r.Hits {
			all = append(all, item{repoHit{Hit: h, Repo: r.Label, Root: r.Root, Score: 1.0 / float64(rrfK+rank+1), RepoScore: h.Score}, ri, rank})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.h.Score != b.h.Score {
			return a.h.Score > b.h.Score
		}
		if a.repo != b.repo {
			return a.repo < b.repo
		}
		return a.at < b.at
	})
	if k > 0 && len(all) > k {
		all = all[:k]
	}
	out := make([]repoHit, len(all))
	for i, it := range all {
		out[i] = it.h
	}
	return out
}

// onceEmbedder answers a repeated Embed call (same texts, same prefix) from the
// first result, error included, so one query is embedded once however many
// indexes it is searched in, and an embedder that is down is asked once.
type onceEmbedder struct {
	provider.Embedder
	mu  sync.Mutex
	res map[string]onceResult
}

type onceResult struct {
	v   [][]float32
	err error
}

func newOnceEmbedder(e provider.Embedder) *onceEmbedder {
	return &onceEmbedder{Embedder: e, res: map[string]onceResult{}}
}

func (o *onceEmbedder) Embed(ctx context.Context, texts []string, prefix string) ([][]float32, error) {
	key := prefix + "\x00" + strings.Join(texts, "\x00")
	o.mu.Lock()
	defer o.mu.Unlock()
	if r, ok := o.res[key]; ok {
		return r.v, r.err
	}
	start := time.Now()
	v, err := o.Embedder.Embed(ctx, texts, prefix)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		// search gives the query this long; a repeat of the failure must read as the
		// same timeout (search treats it as "no embedder", not as a failure)
		err = &search.EmbedTimeoutError{After: time.Since(start).Round(time.Millisecond)}
	}
	o.res[key] = onceResult{v, err}
	return v, err
}

func (o *onceEmbedder) DocPrefix() string   { return provider.DocPrefixOf(o.Embedder) }
func (o *onceEmbedder) QueryPrefix() string { return provider.QueryPrefixOf(o.Embedder) }

// peerDB is where the index of the peer repo at root is: the layered config
// evaluated for that root, so its paths.db applies. CODE_INDEX_DB names the
// current repo's database, so it is not applied to a peer. Nothing is moved,
// adopted or created.
func peerDB(root string) (string, []string, error) {
	return resolveDB(root, func(k string) string {
		if k == "CODE_INDEX_DB" {
			return ""
		}
		return os.Getenv(k)
	})
}

// openPeer opens the index of the peer at root read-only. A reason is returned
// instead of an error so that the caller can print it as the note.
func openPeer(label, root string, errw io.Writer) (*store.Store, string) {
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return nil, fmt.Sprintf("%s does not exist", root)
	}
	db, notes, err := peerDB(root)
	for _, n := range notes {
		fmt.Fprintf(errw, "note: peer %s: %s\n", label, n)
	}
	if err != nil {
		return nil, err.Error()
	}
	if fi, err := os.Stat(db); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Sprintf("no index at %s", db)
	}
	st, err := store.OpenReadOnly(db)
	if err != nil {
		return nil, fmt.Sprintf("cannot read %s: %v", db, err)
	}
	return st, ""
}

// searchPeers runs the search in the current repo and in every peer and merges
// the lists. Peers that cannot be searched are skipped with one note each; the
// current repo's own errors are errors.
func searchPeers(ctx context.Context, cur *store.Store, curRoot string, roots []string, q string, o search.Opts, emb provider.Embedder, errw io.Writer) ([]repoResult, []repoHit, error) {
	labels := repoLabels(append([]string{curRoot}, roots...))
	var shared provider.Embedder
	if emb != nil {
		shared = newOnceEmbedder(emb)
	}
	o.Embedder = shared
	hits, route, err := search.Run(ctx, cur, q, o)
	if err != nil {
		return nil, nil, err
	}
	results := []repoResult{{labels[0], curRoot, route, hits}}
	for i, root := range roots {
		label := labels[i+1]
		st, why := openPeer(label, root, errw)
		if st == nil {
			fmt.Fprintf(errw, "search: peer %s skipped: %s\n", label, why)
			continue
		}
		po := o
		po.Root = root
		po.Timing = nil  // the query embedding is measured once, with the own search
		po.Explain = nil // only the own search is explained
		po.Warn = func(m string) { fmt.Fprintf(errw, "search: warning: peer %s: %s\n", label, m) }
		if shared != nil {
			// the query is embedded with the current repo's embedder; a peer
			// embedded by another model has vectors that embedder cannot search
			if fp, _ := st.Meta(ctx, "embed_fingerprint"); fp != "" && fp != shared.Fingerprint() {
				if o.Mode == search.ModeVector {
					st.Close()
					fmt.Fprintf(errw, "search: peer %s skipped: embedded with %q, the query embedder is %q, and --mode vector needs the same\n", label, fp, shared.Fingerprint())
					continue
				}
				fmt.Fprintf(errw, "search: warning: peer %s: embedded with %q, the query embedder is %q; searched without the vector leg\n", label, fp, shared.Fingerprint())
				po.Embedder = nil
			}
		}
		ph, pr, err := search.Run(ctx, st, q, po)
		st.Close()
		if err != nil {
			fmt.Fprintf(errw, "search: peer %s skipped: %v\n", label, err)
			if errors.Is(err, context.Canceled) {
				return nil, nil, err
			}
			continue
		}
		results = append(results, repoResult{label, root, pr, ph})
	}
	return results, mergeRepos(o.Tuning.Resolved().RRFK, results, o.K), nil
}
