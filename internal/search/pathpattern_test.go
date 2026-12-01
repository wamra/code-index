package search_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/search"
)

// patternFiles has many strong matches in noise/ and a weak one in pkg/, so a
// narrow candidate list holds only noise and the --path filter can only find
// pkg/ when the legs are widened.
func patternFiles() map[string]string {
	files := map[string]string{
		"pkg/target.sh":       "# one walrus among many other words in a long long comment about nothing much at all\nwalrus_target() {\n  :\n}\n",
		"pkg/sub/other.sh":    "# walrus walrus in a nested file\nwalrus_nested() {\n  :\n}\n",
		"app/walrus_main.sh":  "# a walrus entry\nwalrus_main() {\n  :\n}\n",
		"app/README.sh":       "# walrus docs\nreadme_fn() {\n  :\n}\n",
		"Lib/Upper.sh":        "# walrus upper case dir\nwalrus_upper() {\n  :\n}\n",
		"top_walrus_level.sh": "# walrus at the top\ntop_walrus() {\n  :\n}\n",
	}
	for i := 0; i < 12; i++ {
		files[fmt.Sprintf("noise/n%02d.sh", i)] = fmt.Sprintf("# walrus walrus walrus walrus walrus walrus\nwalrus() {\n  :\n}\nwalrus_noise_%d() {\n  :\n}\n", i)
	}
	return files
}

func tuned(mult, max int) config.SearchConfig {
	return config.SearchConfig{CandidateMultiplier: 1, MinCandidates: 1, PathFilterMultiplier: mult, PathFilterMax: max}
}

func hitKeys(hits []search.Hit) string {
	var out []string
	for _, h := range hits {
		out = append(out, fmt.Sprintf("%s|%s|%s", h.Kind, h.Path, h.Name))
	}
	return strings.Join(out, "\n")
}

func onlyUnder(t *testing.T, label string, hits []search.Hit, ok func(string) bool) {
	t.Helper()
	for _, h := range hits {
		if !ok(h.Path) {
			t.Errorf("%s: returned a non-matching file %s", label, h.Path)
		}
	}
}

// Plain text stays a substring; * ? [ make a glob; "re:" a regular expression.
func TestPathLiteralGlobRegex(t *testing.T) {
	w := setupFiles(t, patternFiles())
	paths := func(o search.Opts) []string {
		o.K = 40
		hits, _ := runBody(t, w, "walrus", o)
		seen := map[string]bool{}
		var out []string
		for _, h := range hits {
			if !seen[h.Path] {
				seen[h.Path] = true
				out = append(out, h.Path)
			}
		}
		return out
	}
	has := func(l []string, p string) bool {
		for _, x := range l {
			if x == p {
				return true
			}
		}
		return false
	}
	for _, c := range []struct {
		name    string
		path    string
		ok      func(string) bool
		present []string
		absent  []string
	}{
		{"literal substring", "pkg/", func(p string) bool { return strings.Contains(p, "pkg/") }, []string{"pkg/target.sh", "pkg/sub/other.sh"}, []string{"Lib/Upper.sh", "app/walrus_main.sh"}},
		{"literal fragment", "main", func(p string) bool { return strings.Contains(p, "main") }, []string{"app/walrus_main.sh"}, []string{"pkg/target.sh"}},
		{"glob by base name", "*.sh", func(p string) bool { return strings.HasSuffix(p, ".sh") }, []string{"pkg/target.sh", "top_walrus_level.sh"}, nil},
		{"glob base name any depth", "target*", func(p string) bool { return strings.HasPrefix(p[strings.LastIndex(p, "/")+1:], "target") }, []string{"pkg/target.sh"}, []string{"pkg/sub/other.sh"}},
		{"glob with slash is anchored", "pkg/*.sh", func(p string) bool { return strings.HasPrefix(p, "pkg/") && strings.Count(p, "/") == 1 }, []string{"pkg/target.sh"}, []string{"pkg/sub/other.sh", "Lib/Upper.sh"}},
		{"glob ** crosses directories", "pkg/**/*.sh", func(p string) bool { return strings.HasPrefix(p, "pkg/") }, []string{"pkg/target.sh", "pkg/sub/other.sh"}, []string{"noise/n00.sh"}},
		{"glob ? and class", "n0[0-2].sh", func(p string) bool {
			return strings.HasPrefix(p, "noise/n0") && strings.Contains("012", p[len(p)-4:len(p)-3])
		}, []string{"noise/n00.sh", "noise/n02.sh"}, []string{"noise/n03.sh"}},
		{"glob does not match as substring", "pkg*", func(p string) bool { return strings.HasPrefix(p[strings.LastIndex(p, "/")+1:], "pkg") }, nil, []string{"pkg/target.sh", "noise/n00.sh"}},
		{"regex unanchored", `re:/sub/`, func(p string) bool { return strings.Contains(p, "/sub/") }, []string{"pkg/sub/other.sh"}, []string{"pkg/target.sh"}},
		{"regex anchored", `re:^pkg/[a-z]+\.sh$`, func(p string) bool { return strings.HasPrefix(p, "pkg/") && !strings.Contains(p[4:], "/") }, []string{"pkg/target.sh"}, []string{"pkg/sub/other.sh"}},
		{"regex is case-sensitive", `re:^lib/`, func(p string) bool { return false }, nil, []string{"Lib/Upper.sh"}},
		{"regex alternation", `re:(^app/|^Lib/)`, func(p string) bool { return strings.HasPrefix(p, "app/") || strings.HasPrefix(p, "Lib/") }, []string{"app/walrus_main.sh", "Lib/Upper.sh"}, []string{"pkg/target.sh"}},
	} {
		got := paths(search.Opts{Path: c.path})
		for _, p := range got {
			if !c.ok(p) {
				t.Errorf("%s (--path %q): non-matching file %s in %v", c.name, c.path, p, got)
			}
		}
		for _, p := range c.present {
			if !has(got, p) {
				t.Errorf("%s (--path %q): %s missing from %v", c.name, c.path, p, got)
			}
		}
		for _, p := range c.absent {
			if has(got, p) {
				t.Errorf("%s (--path %q): %s must not match, got %v", c.name, c.path, p, got)
			}
		}
	}
	// an invalid glob or regex is an error that names the pattern
	for _, bad := range []string{"re:(", "[z-a]*", "re:"} {
		_, _, err := search.Run(t.Context(), w.st, "walrus", search.Opts{Path: bad})
		if err == nil || !strings.Contains(err.Error(), "--path") {
			t.Errorf("--path %q: err = %v", bad, err)
		}
	}
	// a backslash is no separator: neither a glob nor a regex with one matches pkg/target.sh
	for _, p := range []string{`pkg\target.sh*`, `re:^pkg\\target`} {
		if got := paths(search.Opts{Path: p}); len(got) != 0 {
			t.Errorf("--path %q matched %v", p, got)
		}
	}
	// plain text with a backslash stays a literal substring, which matches no slash-separated path
	if got := paths(search.Opts{Path: `pkg\target`}); len(got) != 0 {
		t.Errorf("literal backslash text matched %v", got)
	}
}

// The same directory written as a literal, a glob and a regex gives the same
// hits in the same order, in every mode and for text hits.
func TestPathFormsAreEquivalent(t *testing.T) {
	w := setupFiles(t, patternFiles())
	for _, o := range []search.Opts{
		{Mode: search.ModeFTS},
		{Mode: search.ModeAuto},
		{Mode: search.ModeHybrid},
		{Kind: "text"},
		{Kind: "function"},
	} {
		for _, q := range []string{"walrus", "walrus_target", "nested file"} {
			var outs []string
			for _, p := range []string{"pkg/", "pkg/**", `re:^pkg/`} {
				oo := o
				oo.Path, oo.K = p, 10
				hits, _ := runBody(t, w, q, oo)
				outs = append(outs, hitKeys(hits))
			}
			if outs[0] != outs[1] || outs[0] != outs[2] {
				t.Errorf("mode %q kind %q query %q:\nliteral:\n%s\nglob:\n%s\nregex:\n%s", o.Mode, o.Kind, q, outs[0], outs[1], outs[2])
			}
			if strings.TrimSpace(outs[0]) == "" && q == "walrus" {
				t.Errorf("mode %q kind %q: no hits under pkg/", o.Mode, o.Kind)
			}
		}
	}
}

// When the best candidates of a leg are all outside the path filter, the Go
// filter drops them and only the widening (path_filter_multiplier and
// path_filter_max) lets the matching file through.
func TestPathWideningFindsHitsTheCandidatesDropped(t *testing.T) {
	w := setupFiles(t, patternFiles())
	for _, c := range []struct {
		name string
		o    search.Opts
		q    string
	}{
		{"name leg", search.Opts{Mode: search.ModeFTS, Kind: "function"}, "walrus"},
		{"full text and name legs", search.Opts{Mode: search.ModeFTS}, "walrus"},
		{"body leg", search.Opts{Kind: "text"}, "walrus"},
		{"auto route", search.Opts{}, "walrus"},
	} {
		for _, path := range []string{"pkg/target.sh", "pkg/*.sh", `re:^pkg/target\.sh$`} {
			o := c.o
			o.K = 1
			// precondition: without a path the one candidate is noise
			o.Tuning = tuned(1, 1000)
			base, _ := runBody(t, w, c.q, o)
			if len(base) == 0 || strings.HasPrefix(base[0].Path, "pkg/") {
				t.Fatalf("%s: precondition, the unfiltered top hit must be outside pkg/: %+v", c.name, base)
			}
			o.Path = path
			if !strings.ContainsAny(path, "*?[") && !strings.HasPrefix(path, "re:") {
				continue // plain text filters in SQL and needs no widening
			}
			// no widening: the single candidate is dropped by the filter
			o.Tuning = tuned(1, 1000)
			if hits, _ := runBody(t, w, c.q, o); len(hits) != 0 {
				t.Errorf("%s --path %q multiplier 1: expected no hit, got %s", c.name, path, hitKeys(hits))
			}
			// widening on: found, and only matching files
			o.Tuning = tuned(50, 1000)
			hits, _ := runBody(t, w, c.q, o)
			if len(hits) == 0 {
				t.Errorf("%s --path %q multiplier 50: no hit", c.name, path)
			}
			onlyUnder(t, c.name+" "+path, hits, func(p string) bool { return strings.HasPrefix(p, "pkg/") })
			// path_filter_max caps the widening: with a cap of 1 nothing is found again
			o.Tuning = tuned(50, 1)
			if hits, _ := runBody(t, w, c.q, o); len(hits) != 0 {
				t.Errorf("%s --path %q max 1: expected no hit, got %s", c.name, path, hitKeys(hits))
			}
		}
	}
}

// Results stay capped at k and ordered like the unfiltered search restricted to the matching files.
func TestPathFilterKeepsOrderAndCap(t *testing.T) {
	w := setupFiles(t, patternFiles())
	o := search.Opts{Mode: search.ModeFTS, Kind: "function", K: 40}
	all, _ := runBody(t, w, "walrus", o)
	o.Path = "re:^(noise|app)/"
	got, _ := runBody(t, w, "walrus", o)
	var want []string
	for _, h := range all {
		if strings.HasPrefix(h.Path, "noise/") || strings.HasPrefix(h.Path, "app/") {
			want = append(want, h.Path+"|"+h.Name)
		}
	}
	var have []string
	for _, h := range got {
		have = append(have, h.Path+"|"+h.Name)
	}
	if strings.Join(have, ",") != strings.Join(want, ",") || len(have) == 0 {
		t.Errorf("order differs:\n got %v\nwant %v", have, want)
	}
	o.K = 3
	capped, _ := runBody(t, w, "walrus", o)
	if len(capped) > 3 {
		t.Errorf("k=3 returned %d hits", len(capped))
	}
}

// The vector legs filter by glob and regex too: same hits as the literal
// directory, and only files that match.
func TestPathGlobAndRegexOnVectorLegs(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	w := setup(t)
	e := embedder(t, srv.URL, "fake")
	if n, err := embed.Drain(t.Context(), w.st, e, embed.Opts{}); err != nil || n == 0 {
		t.Fatalf("drain: n=%d err=%v", n, err)
	}
	var outs []string
	for _, p := range []string{"Widgets/", "Widgets/*", `re:^Widgets/`} {
		hits, route := run(t, w, "returns a widget by name", search.Opts{Mode: search.ModeVector, Embedder: e, Path: p, K: 10})
		if len(hits) == 0 || !strings.HasPrefix(route, "vector") {
			t.Fatalf("--path %q: route %s hits %s", p, route, names(hits))
		}
		onlyUnder(t, p, hits, func(p string) bool { return strings.HasPrefix(p, "Widgets/") })
		outs = append(outs, hitKeys(hits))
	}
	if outs[0] != outs[1] || outs[0] != outs[2] {
		t.Errorf("vector results differ between the literal, glob and regex forms:\n%s\n--\n%s\n--\n%s", outs[0], outs[1], outs[2])
	}
	// the KNN is widened for a glob: with k=1 and no widening room the filter would drop the only candidate
	hits, _ := run(t, w, "uploads the build", search.Opts{Mode: search.ModeVector, Embedder: e, Path: "deploy*", K: 1})
	if len(hits) != 1 || hits[0].Path != "deploy.sh" {
		t.Errorf("glob on the vector leg: %s", hitKeys(hits))
	}
}
