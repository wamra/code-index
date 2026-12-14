package search_test

import (
	"context"
	"errors"
	"path"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/matrixtest"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/search"
)

// Reusable steps of the search matrices.

// givenEmbeddedWorkspace is setup with every chunk embedded by e.
func givenEmbeddedWorkspace(t *testing.T, e provider.Embedder) *workspace {
	t.Helper()
	w := setup(t)
	if n, err := embed.Drain(context.Background(), w.st, e, embed.Opts{}); err != nil || n == 0 {
		t.Fatalf("drain: %d, %v", n, err)
	}
	return w
}

// whenSearching runs a search without the body text leg and collects the warnings.
func whenSearching(w *workspace, q string, o search.Opts) (hits []search.Hit, route string, warnings []string, err error) {
	o.NoBody = true
	o.Root = w.root
	o.Warn = func(m string) { warnings = append(warnings, m) }
	hits, route, err = search.Run(context.Background(), w.st, q, o)
	return hits, route, warnings, err
}

// routeOutcome is what a search must do for one mode and one state of the embeddings.
type routeOutcome struct {
	route   string
	err     error  // the error class, nil for success
	warning string // part of the one warning, "" for none
	// embedRequests is how many query embeddings are asked of a reachable server.
	embedRequests int64
}

// expectedRoute is the oracle of the routing matrix, from the README's search
// section and the doc comments of Run, ErrNoVectors and vectorReady: fts never
// needs the embedder; vector fails without usable vectors and when the
// embedder cannot be reached; hybrid and auto fall back to full text and say
// why; auto sends a query that looks like an identifier to the name index
// first and asks the embedder nothing when the name is found.
func expectedRoute(mode, embeddings, query string) routeOutcome {
	usable := embeddings == "embedded" || embeddings == "server-down"
	down := embeddings == "server-down"
	configured := embeddings != "no-embedder"
	switch mode {
	case "fts":
		return routeOutcome{route: "fts"}
	case "vector":
		switch {
		case !usable:
			return routeOutcome{err: search.ErrNoVectors}
		case down:
			return routeOutcome{err: provider.ErrDown}
		}
		return routeOutcome{route: "vector", embedRequests: 1}
	case "hybrid":
		switch {
		case !configured:
			return routeOutcome{route: "hybrid (fts)"}
		case !usable:
			return routeOutcome{route: "hybrid (fts)", warning: "skipping the vector leg: no embeddings stored yet"}
		case down:
			return routeOutcome{route: "hybrid (fts)", warning: "embedder unreachable, skipping the vector leg"}
		}
		return routeOutcome{route: "hybrid (fts+vector)", embedRequests: 1}
	}
	// auto
	if query == "identifier" {
		return routeOutcome{route: "name"}
	}
	switch {
	case !configured:
		return routeOutcome{route: "fts"}
	case !usable:
		return routeOutcome{route: "fts", warning: "using full-text search: no embeddings stored yet"}
	case down:
		return routeOutcome{route: "fts", warning: "embedder unreachable, using full-text search"}
	}
	return routeOutcome{route: "vector", embedRequests: 1}
}

func TestSearchRouteMatrix(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := embedder(t, srv.URL, "fake")
	plain := setup(t)
	embedded := givenEmbeddedWorkspace(t, e)

	// Full: 20 combinations after the exclusion; the route depends on the mode
	// and the embeddings together and, in auto mode only, on the shape of the query.
	m := matrixtest.Matrix{
		Name: "search route by mode and embeddings",
		Dims: []matrixtest.Dim{
			{Name: "mode", Levels: []string{"auto", "fts", "vector", "hybrid"}},
			{Name: "embeddings", Levels: []string{"no-embedder", "not-embedded", "embedded", "server-down"}},
			{Name: "query", Levels: []string{"identifier", "plain-language"}},
		},
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{{
			Reason: "only auto looks at the shape of the query; fts, vector and hybrid route an identifier as any other text, so one query shape stands for both",
			Match:  func(c matrixtest.Combo) bool { return !c.Is("mode", "auto") && c.Is("query", "identifier") },
		}},
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		want := expectedRoute(c.Get("mode"), c.Get("embeddings"), c.Get("query"))
		w, o := plain, search.Opts{Mode: c.Get("mode")}
		switch c.Get("embeddings") {
		case "not-embedded":
			o.Embedder = e
		case "embedded", "server-down":
			w, o.Embedder = embedded, e
		}
		srv.Down.Store(c.Is("embeddings", "server-down"))
		defer srv.Down.Store(false)
		q := "returns a widget by name"
		if c.Is("query", "identifier") {
			q = "Get-Widget"
		}
		before := srv.Requests.Load()

		hits, route, warnings, err := whenSearching(w, q, o)
		if want.err != nil {
			if !errors.Is(err, want.err) || len(hits) != 0 {
				t.Fatalf("err = %v with %d hits, want the class %v and none", err, len(hits), want.err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if route != want.route {
			t.Errorf("route = %q, want %q", route, want.route)
		}
		if len(hits) == 0 || hits[0].Qualified != "Get-Widget" {
			t.Errorf("hits = %s, want Get-Widget first", names(hits))
		}
		switch {
		case want.warning == "" && len(warnings) != 0:
			t.Errorf("warnings = %q, want none", warnings)
		case want.warning != "" && (len(warnings) != 1 || !strings.Contains(warnings[0], want.warning)):
			t.Errorf("warnings = %q, want one that says %q", warnings, want.warning)
		}
		if !c.Is("embeddings", "server-down") { // the fake does not count the requests it refuses
			if got := srv.Requests.Load() - before; got != want.embedRequests {
				t.Errorf("query embeddings requested = %d, want %d", got, want.embedRequests)
			}
		}
	})
}

// target is one indexed thing of the fixture: a function or a file.
type target struct{ kind, path, name string }

func (x target) String() string { return strings.TrimSpace(x.kind + " " + x.path + " " + x.name) }

// The fixture as the index holds it (testdata/fixture-ps plus deploy.sh of setup).
var fixtureTargets = []target{
	{"function", "deploy.sh", "deploy_release"}, {"file", "deploy.sh", ""},
	{"file", "Widgets/Widgets.psd1", ""},
	{"function", "Widgets/Widgets.psm1", "Get-Widget"}, {"function", "Widgets/Widgets.psm1", "New-Widget"}, {"file", "Widgets/Widgets.psm1", ""},
	{"function", "bad.ps1", "Broken-Thing"}, {"file", "bad.ps1", ""},
	{"function", "lib.ps1", "Invoke-Helper"}, {"file", "lib.ps1", ""},
	{"file", "main.ps1", ""},
}

// mentionsWidget are the targets whose indexed text has the word "widget":
// the two widget functions, the file that lists them and the helper whose
// doc comment says "Looks up a widget".
var mentionsWidget = map[string]bool{
	"function Widgets/Widgets.psm1 Get-Widget": true, "function Widgets/Widgets.psm1 New-Widget": true,
	"file Widgets/Widgets.psm1": true, "function lib.ps1 Invoke-Helper": true,
}

// pathForms are the three forms of the path filter and, for each, the same
// rule written independently of the search code.
var pathForms = map[string]struct {
	filter string
	keep   func(p string) bool
}{
	"none":      {"", func(string) bool { return true }},
	"substring": {"idgets/W", func(p string) bool { return strings.Contains(p, "idgets/W") }},
	"glob":      {"*.psm1", func(p string) bool { ok, _ := path.Match("*.psm1", path.Base(p)); return ok }},
	"regex":     {`re:^(lib|bad)\.ps1$`, func(p string) bool { return regexp.MustCompile(`^(lib|bad)\.ps1$`).MatchString(p) }},
}

// expectedFiltered is the oracle of the filter matrix, from the doc comment
// of Opts.Kind and Opts.Path and pathfilter.go: a hit is returned only for a
// file that matches the path filter in its form (substring, glob on the base
// name, unanchored regular expression) and only of the asked kind; within the
// filters nothing is lost. Full-text search finds the targets whose text has
// the query word; the vector search ranks every embedded target, so with a
// large K it returns all that pass the filters.
func expectedFiltered(mode, kind, pathForm string) []string {
	var out []string
	for _, x := range fixtureTargets {
		if mode == "fts" && !mentionsWidget[x.String()] {
			continue
		}
		if kind != "none" && x.kind != kind {
			continue
		}
		if !pathForms[pathForm].keep(x.path) {
			continue
		}
		out = append(out, x.String())
	}
	sort.Strings(out)
	return out
}

func TestSearchFilterMatrix(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := embedder(t, srv.URL, "fake")
	w := givenEmbeddedWorkspace(t, e)

	// Full: 24 combinations; the path filter runs in SQL for one form and in
	// Go for the others, in every leg, and must agree with the kind filter.
	m := matrixtest.Matrix{
		Name: "search filters by path form and kind",
		Dims: []matrixtest.Dim{
			{Name: "mode", Levels: []string{"fts", "vector"}},
			{Name: "kind", Levels: []string{"none", "function", "file"}},
			{Name: "path", Levels: []string{"none", "substring", "glob", "regex"}},
		},
		Strategy: matrixtest.Full,
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		want := expectedFiltered(c.Get("mode"), c.Get("kind"), c.Get("path"))
		o := search.Opts{Mode: c.Get("mode"), Embedder: e, K: 50, Path: pathForms[c.Get("path")].filter}
		if !c.Is("kind", "none") {
			o.Kind = c.Get("kind")
		}
		hits, _, _, err := whenSearching(w, "widget", o)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range hits {
			x := target{kind: h.Kind, path: h.Path}
			if h.TargetKind != "file" {
				x.name = h.Qualified
			}
			got = append(got, x.String())
		}
		sort.Strings(got)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("hits:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}

func TestSearchRefusesBadInput(t *testing.T) {
	w := setup(t)
	for _, c := range []struct {
		q    string
		o    search.Opts
		want string
	}{
		{"   ", search.Opts{}, "empty query"},
		{"widget", search.Opts{Mode: "fuzzy"}, `unknown mode "fuzzy" (want auto, vector, fts or hybrid)`},
		{"widget", search.Opts{Path: "re:("}, "--path: "},
		{"widget", search.Opts{Path: "[z-a]"}, "--path: "},
	} {
		hits, _, err := search.Run(context.Background(), w.st, c.q, c.o)
		if err == nil || !strings.Contains(err.Error(), c.want) || len(hits) != 0 {
			t.Errorf("Run(%q, %+v): %d hits, err = %v; want %q", c.q, c.o, len(hits), err, c.want)
		}
	}
	// body text search that is switched off is refused, not answered with nothing
	_, _, err := search.Run(context.Background(), w.st, "widget", search.Opts{Kind: "text", NoBody: true})
	if err == nil || !strings.Contains(err.Error(), "body text search is off") {
		t.Errorf("kind text with the body leg off: %v", err)
	}
}
