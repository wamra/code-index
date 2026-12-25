package main

import (
	"context"
	"fmt"
	"io"
	"strconv"

	"github.com/wamra/code-index/internal/store"
)

// Scoped search: `search QUERY --within SYMBOL` keeps only hits in the call-graph
// neighbourhood of SYMBOL. The neighbourhood is the walk `graph` makes (calls
// edges, one expansion per node), here with a wide cap per node so the scope is
// the whole neighbourhood unless it is very large.

// scopeNodeCap is how many neighbours per node the scope walk keeps (a var so a test can make it cut).
var scopeNodeCap = 1000

const (
	scopeDefaultDepth = 3

	scopeUsage = "search: --within SYMBOL [--within-dir in|out|both] [--within-depth N]   (N >= 1; depth is at most 10; --within-dir and --within-depth need --within; --within does not combine with --peers)"
)

// searchScope is a resolved --within: the symbol ids of the neighbourhood and
// what the walk saw.
type searchScope struct {
	Symbol  string `json:"symbol"`
	Dir     string `json:"dir"`
	Depth   int    `json:"depth"`
	Symbols int    `json:"symbols"`
	// Cut is how many neighbours the per-node cap left out (0: the walk was whole).
	Cut   int     `json:"cut"`
	Stale int     `json:"stale_files"`
	IDs   []int64 `json:"-"`
}

// resolveScope walks the neighbourhood of arg. It prints its own error and
// returns ok=false when arg is unknown or ambiguous (as graph does).
func resolveScope(ctx context.Context, st *store.Store, root, arg, dir string, depth int, errw io.Writer) (*searchScope, bool) {
	sym, ok := graphSymbol(ctx, st, root, "search", arg, errw)
	if !ok {
		return nil, false
	}
	// like graph: a symbol with no call edge (a variable a path:line landed on) stands for its enclosing function
	target, note := climbToCallable(ctx, st.DB(), symRowNode(sym), []string{"calls"})
	if note != "" {
		fmt.Fprintf(errw, "search: %s\n", note)
	}
	res, err := walkGraph(newSymGraph(ctx, st.DB(), false, []string{"calls"}), target, dir, depth, scopeNodeCap)
	if err != nil {
		fmt.Fprintf(errw, "search: %v\n", err)
		return nil, false
	}
	sc := &searchScope{Symbol: target.Name, Dir: dir, Depth: depth, Cut: res.Cut}
	for _, n := range res.Nodes {
		if len(n.Key) > 1 && n.Key[0] == 's' {
			if id, err := strconv.ParseInt(n.Key[1:], 10, 64); err == nil {
				sc.IDs = append(sc.IDs, id)
			}
		}
	}
	sc.Symbols = len(sc.IDs)
	sc.Stale = staleCount(ctx, st.DB(), root, "symbol", res.Nodes)
	return sc, true
}

// line is the one-line statement of the scope under a text answer.
func (s *searchScope) line() string {
	cut := "the walk was whole"
	if s.Cut > 0 {
		cut = fmt.Sprintf("the walk was cut: %d neighbours left out", s.Cut)
	}
	t := fmt.Sprintf("scope: %d symbols within depth %d (%s) of %s; %s", s.Symbols, s.Depth, s.Dir, s.Symbol, cut)
	if s.Stale > 0 {
		t += fmt.Sprintf("; %d of its files changed since indexing", s.Stale)
	}
	return t
}
