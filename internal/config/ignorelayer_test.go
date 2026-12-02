package config

import (
	"github.com/wamra/code-index/internal/ignore"
	"reflect"
	"strings"
	"testing"
)

func TestIgnoreAppendsDedupesKeepsOrder(t *testing.T) {
	c, notes := loadResolved(t, `{"index":{"ignore":["a","b"]}}`, `{"index":{"ignore":["c","a","d"]}}`)
	if want := []string{"a", "b", "c", "d"}; !reflect.DeepEqual(c.Index.Ignore, want) || len(notes) != 0 {
		t.Errorf("ignore = %v notes %v, want %v", c.Index.Ignore, notes, want)
	}
	// central, repos entry, repo file: in that order
	central := `{"index":{"ignore":["a"]},"repos":{"@ROOT@":{"index":{"ignore":["b"]}}}}`
	c, _ = loadResolved(t, central, `{"index":{"ignore":["c"]}}`)
	if want := []string{"a", "b", "c"}; !reflect.DeepEqual(c.Index.Ignore, want) {
		t.Errorf("three layers: %v, want %v", c.Index.Ignore, want)
	}
}

func TestIgnoreOmittedKeepsEarlier(t *testing.T) {
	for _, repo := range []string{`{"index":{"max_file_size":7}}`, `{"search":{"default_k":3}}`, `{"index":{}}`} {
		c, _ := loadResolved(t, `{"index":{"ignore":["a"]}}`, repo)
		if !reflect.DeepEqual(c.Index.Ignore, []string{"a"}) {
			t.Errorf("repo %s: ignore = %v, want [a]", repo, c.Index.Ignore)
		}
	}
	// no central list: an omitting repo file leaves the defaults
	c, _ := loadResolved(t, `{}`, `{"index":{"max_file_size":7}}`)
	if !reflect.DeepEqual(c.Index.Ignore, DefaultIgnore) {
		t.Errorf("defaults lost: %v", c.Index.Ignore)
	}
}

func TestIgnoreEmptyList(t *testing.T) {
	c, _ := loadResolved(t, `{"index":{"ignore":[]}}`, "")
	if len(c.Index.Ignore) != 0 {
		t.Errorf("central [] must clear the defaults: %v", c.Index.Ignore)
	}
	c, _ = loadResolved(t, `{"index":{"ignore":["a"]}}`, `{"index":{"ignore":[]}}`)
	if !reflect.DeepEqual(c.Index.Ignore, []string{"a"}) {
		t.Errorf("untrusted [] must be a no-op: %v", c.Index.Ignore)
	}
	c, _ = loadResolved(t, `{}`, `{"index":{"ignore":[]}}`)
	if !reflect.DeepEqual(c.Index.Ignore, DefaultIgnore) {
		t.Errorf("untrusted [] over the defaults: %v", c.Index.Ignore)
	}
	// central [] then a repo list: the repo list is all that is left
	c, _ = loadResolved(t, `{"index":{"ignore":[]}}`, `{"index":{"ignore":["x"]}}`)
	if !reflect.DeepEqual(c.Index.Ignore, []string{"x"}) {
		t.Errorf("after central []: %v", c.Index.Ignore)
	}
	// a trusted repos entry may clear the list
	c, _ = loadResolved(t, `{"index":{"ignore":["a"]},"repos":{"@ROOT@":{"index":{"ignore":[]}}}}`, "")
	if len(c.Index.Ignore) != 0 {
		t.Errorf("repos entry []: %v", c.Index.Ignore)
	}
}

func TestIgnoreNegationNeedsTrust(t *testing.T) {
	repo := `{"index":{"ignore":["!private","x","!re:^y"]}}`
	c, notes := loadResolved(t, `{"index":{"ignore":["private","z"]}}`, repo)
	if want := []string{"private", "z", "x"}; !reflect.DeepEqual(c.Index.Ignore, want) {
		t.Errorf("untrusted: %v, want %v", c.Index.Ignore, want)
	}
	if n := joined(notes); !strings.Contains(n, "ignored index.ignore negation(s)") || !strings.Contains(n, `"!private"`) || !strings.Contains(n, `"!re:^y"`) {
		t.Errorf("notes = %q", n)
	}
	// a negation over the defaults is dropped as well
	c, _ = loadResolved(t, `{}`, `{"index":{"ignore":["!node_modules"]}}`)
	if !reflect.DeepEqual(c.Index.Ignore, DefaultIgnore) {
		t.Errorf("negation over defaults: %v", c.Index.Ignore)
	}
	// trusted: kept, and it comes after the central pattern so it wins
	central := `{"index":{"ignore":["private","z"]},"repos":{"@ROOT@":{"trust_repo_config":true}}}`
	c, notes = loadResolved(t, central, repo)
	if want := []string{"private", "z", "!private", "x", "!re:^y"}; !reflect.DeepEqual(c.Index.Ignore, want) || len(notes) != 0 {
		t.Errorf("trusted: %v notes %v, want %v", c.Index.Ignore, notes, want)
	}
	// a negation in the central file is its own business
	c, _ = loadResolved(t, `{"index":{"ignore":["private","!private/keep"]}}`, "")
	if !reflect.DeepEqual(c.Index.Ignore, []string{"private", "!private/keep"}) {
		t.Errorf("central negation: %v", c.Index.Ignore)
	}
}

// Fixture: central skips a private dir; the repo file adds one pattern. Before
// 2.0.0 the repo list replaced the central one (and the defaults).
func TestIgnoreLayeringOldVersusNew(t *testing.T) {
	central := `{"index":{"ignore":["node_modules","private/","secrets"]}}`
	repo := `{"index":{"ignore":["gen"]}}`
	c, _ := loadResolved(t, central, repo)
	old := []string{"gen"} // the repo list alone, what the replacing merge produced
	want := []string{"node_modules", "private/", "secrets", "gen"}
	if !reflect.DeepEqual(c.Index.Ignore, want) {
		t.Fatalf("new effective list = %v, want %v", c.Index.Ignore, want)
	}
	m, err := c.Index.IgnoreMatcher()
	if err != nil {
		t.Fatal(err)
	}
	if m.Match("private", true) != ignore.Ignored {
		t.Errorf("the central private/ pattern no longer applies")
	}
	if reflect.DeepEqual(c.Index.Ignore, old) {
		t.Errorf("new list equals the old one")
	}
	// RepoIgnore is what the doctor note compares with
	cp, root := layeredSetup(t, central, repo)
	if own, ok := RepoIgnore(root); !ok || !reflect.DeepEqual(own, old) {
		t.Errorf("RepoIgnore = %v %v (central %s)", own, ok, cp)
	}
}

func TestIndexKeysMergePerKey(t *testing.T) {
	central := `{"index":{"max_file_size":100,"body_max_file_size":5000,"body_search":false,"auto":"session","auto_debounce_ms":77,"auto_deadline_s":9,"auto_embed":true,"auto_summarize":true,"auto_create":false,"include":["src/**"],"secret_ignore":["*.sec"]}}`
	// a repo that sets one key must not reset the others
	c, notes := loadResolved(t, central, `{"index":{"max_file_size":200}}`)
	x := c.Index
	if x.MaxFileSize != 200 || x.BodyMaxFileSize != 5000 || x.BodySearchOn() || x.Auto != "session" || x.AutoDebounceMS != 77 ||
		x.AutoDeadlineS != 9 || !*x.AutoEmbed || !*x.AutoSummarize || *x.AutoCreate || !reflect.DeepEqual(x.Include, []string{"src/**"}) ||
		x.SecretIgnore == nil || (*x.SecretIgnore)[0] != "*.sec" || len(notes) != 0 {
		t.Errorf("index = %+v notes %v", x, notes)
	}
	c, _ = loadResolved(t, central, `{"index":{"body_max_file_size":1000}}`)
	if c.Index.MaxFileSize != 100 || c.Index.BodyMaxFileSize != 1000 {
		t.Errorf("body limit: %+v", c.Index)
	}
	// the gates apply as before: an untrusted file cannot raise body_max_file_size, auto, or set the spending keys
	repo := `{"index":{"body_max_file_size":9000,"auto":"edit","auto_embed":false,"auto_summarize":false,"body_search":true,"auto_create":true,"secret_ignore":[]}}`
	c, notes = loadResolved(t, central, repo)
	x = c.Index
	if x.BodyMaxFileSize != 5000 || x.Auto != "session" || !*x.AutoEmbed || !*x.AutoSummarize || x.BodySearchOn() || *x.AutoCreate || len(*x.SecretIgnore) != 1 {
		t.Errorf("an untrusted file got through a gate: %+v", x)
	}
	if len(notes) < 5 {
		t.Errorf("notes = %q", joined(notes))
	}
	// trusted: the same keys apply
	tc := strings.Replace(central, `"index":{`, `"repos":{"@ROOT@":{"trust_repo_config":true}},"index":{`, 1)
	c, _ = loadResolved(t, tc, `{"index":{"body_max_file_size":9000,"auto":"edit","auto_embed":false}}`)
	if c.Index.BodyMaxFileSize != 9000 || c.Index.Auto != "edit" || *c.Index.AutoEmbed || c.Index.MaxFileSize != 100 {
		t.Errorf("trusted repo: %+v", c.Index)
	}
}

func TestSearchKeysMergePerKey(t *testing.T) {
	central := `{"search":{"default_k":20,"rrf_k":40,"max_terms":12,"include_peers":true}}`
	c, notes := loadResolved(t, central, `{"search":{"default_k":5}}`)
	s := c.Search
	if s.DefaultK != 5 || s.RRFK != 40 || s.MaxTerms != 12 || !s.IncludePeersOn() || len(notes) != 0 {
		t.Errorf("search = %+v notes %v", s, notes)
	}
	// untrusted false cannot turn it off, trusted false can
	c, _ = loadResolved(t, central, `{"search":{"include_peers":false}}`)
	if !c.Search.IncludePeersOn() || c.Search.RRFK != 40 {
		t.Errorf("untrusted include_peers false: %+v", c.Search)
	}
	tc := strings.Replace(central, `"search"`, `"repos":{"@ROOT@":{"trust_repo_config":true}},"search"`, 1)
	c, _ = loadResolved(t, tc, `{"search":{"include_peers":false}}`)
	if c.Search.IncludePeersOn() || c.Search.DefaultK != 20 {
		t.Errorf("trusted include_peers false: %+v", c.Search)
	}
}
