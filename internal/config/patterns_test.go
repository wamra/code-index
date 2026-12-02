package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func loadResolved(t *testing.T, central, repo string) (Config, []string) {
	t.Helper()
	cp, root := layeredSetup(t, central, repo)
	c, _, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	c = c.Resolved()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c, notes
}

func TestPatternValidationNamesKeyAndPattern(t *testing.T) {
	repoKey := filepath.ToSlash(t.TempDir())
	for _, c := range []struct{ json, want string }{
		{`{"index":{"include":["*.go","re:("]}}`, `index.include: invalid pattern "re:("`},
		{`{"index":{"ignore":["!re:[a-"]}}`, `index.ignore: invalid pattern "!re:[a-"`},
		{`{"index":{"ignore":["src/[z-a].go"]}}`, `index.ignore: invalid pattern "src/[z-a].go"`},
		{`{"index":{"include":["re:"]}}`, `index.include: invalid pattern "re:"`},
		{`{"repos":{"` + repoKey + `":{"index":{"include":["re:("]}}}}`, `repos."` + repoKey + `".index.include: invalid pattern "re:("`},
	} {
		cp, root := layeredSetup(t, c.json, "")
		cfg, _, _, err := LoadLayered(cp, root, env(nil))
		if err == nil {
			err = cfg.Resolved().Validate()
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %s", c.json, err, c.want)
		}
	}
	// valid mixes load
	c, _ := loadResolved(t, `{"index":{"include":["src/**","re:^cmd/.*\\.go$"],"ignore":["re:\\.gen\\.go$","!keep.go"]}}`, "")
	if inc, incRe, ign, ignRe := c.Index.PatternCounts(); inc != 2 || incRe != 1 || ign != 2 || ignRe != 1 {
		t.Errorf("counts = %d %d %d %d", inc, incRe, ign, ignRe)
	}
	// an invalid pattern in a repo's own file is reported too
	cp, root := layeredSetup(t, `{}`, `{"index":{"include":["re:("]}}`)
	cfg, _, _, err := LoadLayered(cp, root, env(nil))
	if err == nil {
		err = cfg.Resolved().Validate()
	}
	if err == nil || !strings.Contains(err.Error(), `index.include: invalid pattern "re:("`) {
		t.Errorf("repo file: err = %v", err)
	}
}

func TestDefaultsHaveNoInclude(t *testing.T) {
	c, _ := loadResolved(t, `{}`, "")
	if c.Index.Include != nil || !reflect.DeepEqual(c.Index.Ignore, DefaultIgnore) {
		t.Errorf("defaults changed: include=%v ignore=%v", c.Index.Include, c.Index.Ignore)
	}
	if m, err := c.Index.IncludeMatcher(); m != nil || err != nil {
		t.Errorf("no include must mean no matcher, got %v %v", m, err)
	}
}

// Pins how index.ignore layers today (unchanged by index.include): the later
// layer's list replaces the earlier one, and an index section that leaves it
// out falls back to the defaults.
func TestIgnoreLayeringUnchanged(t *testing.T) {
	c, _ := loadResolved(t, `{"index":{"ignore":["a"]}}`, `{"index":{"ignore":["b"]}}`)
	if !reflect.DeepEqual(c.Index.Ignore, []string{"b"}) {
		t.Errorf("repo ignore replaces central: %v", c.Index.Ignore)
	}
	c, _ = loadResolved(t, `{"index":{"ignore":["a"]}}`, `{"index":{"max_file_size":7}}`)
	if !reflect.DeepEqual(c.Index.Ignore, DefaultIgnore) {
		t.Errorf("an index section without ignore: %v", c.Index.Ignore)
	}
	c, _ = loadResolved(t, `{"index":{"ignore":["a"]}}`, `{"search":{"default_k":3}}`)
	if !reflect.DeepEqual(c.Index.Ignore, []string{"a"}) {
		t.Errorf("a repo file without an index section keeps central: %v", c.Index.Ignore)
	}
}

func TestIncludeLayering(t *testing.T) {
	// a later layer that omits the key keeps the earlier list
	c, _ := loadResolved(t, `{"index":{"include":["src/**"]}}`, `{"index":{"max_file_size":7}}`)
	if !reflect.DeepEqual(c.Index.Include, []string{"src/**"}) || c.Index.MaxFileSize != 7 {
		t.Errorf("include lost by a layer that omits it: %+v", c.Index)
	}
	// the central file's explicit empty list is an empty list, not "unset"
	c, _ = loadResolved(t, `{"index":{"include":[]}}`, "")
	if c.Index.Include == nil || len(c.Index.Include) != 0 {
		t.Errorf("explicit empty list: %#v", c.Index.Include)
	}
	// a trusted repos entry clears or replaces the central list
	central := `{"index":{"include":["src/**"]},"repos":{"@ROOT@":{"index":{"include":[]}}}}`
	c, _ = loadResolved(t, central, "")
	if len(c.Index.Include) != 0 {
		t.Errorf("repos entry with [] must clear: %v", c.Index.Include)
	}
	central = `{"index":{"include":["src/**"]},"repos":{"@ROOT@":{"index":{"include":["lib/**"]}}}}`
	c, _ = loadResolved(t, central, "")
	if !reflect.DeepEqual(c.Index.Include, []string{"lib/**"}) {
		t.Errorf("repos entry replaces: %v", c.Index.Include)
	}
	// a trusted repo's own file may clear it as well
	central = `{"index":{"include":["src/**"]},"repos":{"@ROOT@":{"trust_repo_config":true}}}`
	c, _ = loadResolved(t, central, `{"index":{"include":[]}}`)
	if len(c.Index.Include) != 0 {
		t.Errorf("trusted repo file with []: %v", c.Index.Include)
	}
}

func TestUntrustedRepoIncludeOnlyNarrows(t *testing.T) {
	// no central list: the repo file may set one, it only narrows
	c, notes := loadResolved(t, `{}`, `{"index":{"include":["src/**"],"ignore":["re:_test\\.go$"]}}`)
	if !reflect.DeepEqual(c.Index.Include, []string{"src/**"}) || !reflect.DeepEqual(c.Index.Ignore, []string{`re:_test\.go$`}) || len(notes) != 0 {
		t.Errorf("repo include/ignore not applied: %+v notes %v", c.Index, notes)
	}
	// a central list is never replaced, widened or cleared by an untrusted file
	for _, repo := range []string{`{"index":{"include":["**"]}}`, `{"index":{"include":["lib/**"]}}`, `{"index":{"include":[]}}`} {
		c, notes := loadResolved(t, `{"index":{"include":["src/**"]}}`, repo)
		if !reflect.DeepEqual(c.Index.Include, []string{"src/**"}) {
			t.Errorf("repo %s changed the central include: %v", repo, c.Index.Include)
		}
		if !strings.Contains(repo, "[]") && !strings.Contains(joined(notes), "ignored index.include") {
			t.Errorf("repo %s: no note:\n%s", repo, joined(notes))
		}
	}
	// the same holds when the central list comes from the repos entry
	central := `{"repos":{"@ROOT@":{"index":{"include":["src/**"]}}}}`
	c, _ = loadResolved(t, central, `{"index":{"include":["**"]}}`)
	if !reflect.DeepEqual(c.Index.Include, []string{"src/**"}) {
		t.Errorf("repos-entry include replaced by an untrusted file: %v", c.Index.Include)
	}
	// a trusted repo may replace it
	central = `{"index":{"include":["src/**"]},"repos":{"@ROOT@":{"trust_repo_config":true}}}`
	c, _ = loadResolved(t, central, `{"index":{"include":["lib/**"]}}`)
	if !reflect.DeepEqual(c.Index.Include, []string{"lib/**"}) {
		t.Errorf("trusted repo include: %v", c.Index.Include)
	}
}
