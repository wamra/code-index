package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeLook(found ...string) func(string) (string, error) {
	return func(name string) (string, error) {
		for _, f := range found {
			if f == name {
				return "/fake/" + name, nil
			}
		}
		return "", errors.New("not found")
	}
}

func TestNoFileUsesDiscoveredLanguages(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	d := &Discovery{Home: home, LookPath: fakeLook("gopls", "rust-analyzer")}
	central := filepath.Join(t.TempDir(), "none", "config.json")
	c, src, _, err := LoadLayeredDiscover(central, root, env(nil), d)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Languages) != 2 || c.Languages["go"].Command != "gopls" || c.Languages["rust"].Command != "rust-analyzer" {
		t.Fatalf("languages: %+v", c.Languages)
	}
	if src["languages.go"] != DiscoveredSource || !strings.Contains(src["discovery"], "nothing was written") || src["discovery_state"] != DiscoveryDiscovered {
		t.Errorf("sources: %v", src)
	}
	if _, err := os.Stat(central); err == nil {
		t.Error("discovery wrote the config file")
	}
	// the effective config marks the values as discovered and validates
	r := c.Resolved()
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	out := string(Effective(c, src, env(nil), "db"))
	if !strings.Contains(out, "discovered on this machine") || !strings.Contains(out, `"languages.go": "discovered"`) {
		t.Errorf("effective output lacks the discovery marker:\n%s", out)
	}
	if strings.Contains(out, `"discovery"`) || !strings.Contains(out, `"_languages": "discovered: there is no config file at`) {
		t.Errorf("the discovery sentence belongs in _languages only:\n%s", out)
	}
}

// Discovery is decided by section, not by file: a file without languages
// discovers, a file with languages is the truth, "languages": {} switches it off.
func TestDiscoveryIsDecidedByTheLanguagesSection(t *testing.T) {
	probes := 0
	look := func(string) (string, error) { probes++; return "/fake/x", nil }
	for name, c := range map[string]struct {
		body     string
		state    string
		probes   bool
		wantLang func(map[string]Language) bool
	}{
		"empty object discovers":        {`{}`, DiscoveryDiscovered, true, func(l map[string]Language) bool { return l["go"].Command == "gopls" }},
		"paths only discovers":          {`{"paths":{"db":"x.sqlite"}}`, DiscoveryDiscovered, true, func(l map[string]Language) bool { return len(l) == 6 }},
		"one language is the truth":     {`{"languages":{"x":{"command":"c","extensions":[".x"]}}}`, DiscoveryConfigured, false, func(l map[string]Language) bool { _, g := l["go"]; return len(l) == 1 && !g }},
		"empty languages means none":    {`{"languages":{}}`, DiscoveryOff, false, func(l map[string]Language) bool { return len(l) == 0 }},
		"null languages means none":     {`{"languages":null}`, DiscoveryOff, false, func(l map[string]Language) bool { return len(l) == 0 }},
		"a file that sets paths and {}": {`{"paths":{"db":"x.sqlite"},"languages":{}}`, DiscoveryOff, false, func(l map[string]Language) bool { return len(l) == 0 }},
	} {
		t.Run(name, func(t *testing.T) {
			probes = 0
			central := write(t, c.body)
			got, src, _, err := LoadLayeredDiscover(central, t.TempDir(), env(nil), &Discovery{Home: t.TempDir(), LookPath: look})
			if err != nil {
				t.Fatal(err)
			}
			if (probes > 0) != c.probes {
				t.Errorf("probes = %d, want probing: %v", probes, c.probes)
			}
			if src["discovery_state"] != c.state || src["discovery"] == "" {
				t.Errorf("state %q (%q), want %q", src["discovery_state"], src["discovery"], c.state)
			}
			if !c.wantLang(got.Languages) {
				t.Errorf("languages: %v", got.Languages)
			}
			out := string(Effective(got, src, env(nil), "db"))
			if !strings.Contains(out, `"_languages": "`+c.state+`: `) {
				t.Errorf("effective output does not say %q:\n%s", c.state, out)
			}
			if strings.Contains(out, `"discovery`) {
				t.Errorf("internal keys leaked into _sources:\n%s", out)
			}
			if (c.state == DiscoveryDiscovered) != strings.Contains(out, `"languages.go": "discovered"`) && c.probes {
				t.Errorf("the discovered marker is missing:\n%s", out)
			}
		})
	}
}

// Every layer counts, trusted ones only: a repos entry or a trusted repo file with
// languages is the truth; an untrusted repo file only overlays the discovered ones.
func TestDiscoveryAndTheOtherLayers(t *testing.T) {
	d := func() *Discovery { return &Discovery{Home: t.TempDir(), LookPath: fakeLook("gopls", "rust-analyzer")} }
	lang := `"languages":{"x":{"command":"c","extensions":[".x"]}}`
	for name, tc := range map[string]struct {
		central, repo string
		state         string
		langs         int
	}{
		"repos entry defines":          {`{"repos":{"@ROOT@":{` + lang + `}}}`, "", DiscoveryConfigured, 1},
		"repos entry says none":        {`{"repos":{"@ROOT@":{"languages":{}}}}`, "", DiscoveryOff, 0},
		"other repos entry is ignored": {`{"repos":{"~/not/this/repo":{` + lang + `}}}`, "", DiscoveryDiscovered, 2},
		"trusted repo file defines":    {`{"repos":{"@ROOT@":{"trust_repo_config":true}}}`, `{` + lang + `}`, DiscoveryConfigured, 1},
		"untrusted repo file defines":  {`{}`, `{"languages":{"x":{"extensions":[".x"],"extractor":"powershell-ast"}}}`, DiscoveryDiscovered, 3},
	} {
		t.Run(name, func(t *testing.T) {
			cp, root := layeredSetup(t, tc.central, tc.repo)
			c, src, _, err := LoadLayeredDiscover(cp, root, env(nil), d())
			if err != nil {
				t.Fatal(err)
			}
			if src["discovery_state"] != tc.state || len(c.Languages) != tc.langs {
				t.Errorf("state %q with %d language(s) %v, want %q with %d", src["discovery_state"], len(c.Languages), c.LanguageNames(), tc.state, tc.langs)
			}
		})
	}
}

func TestLoadLayeredWithoutDiscoveryIsUnchanged(t *testing.T) {
	called := 0
	c, src, _, err := LoadLayered(filepath.Join(t.TempDir(), "missing.json"), t.TempDir(), env(nil))
	if err != nil || len(c.Languages) != 0 || src["discovery"] != "" || src["discovery_state"] != "" || called != 0 {
		t.Fatalf("%v %v %v", err, c.Languages, src)
	}
}

func TestDiscoveredLayerUnderRepoFileKeepsTrustRules(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".index"), 0o700)
	os.WriteFile(RepoPath(root), []byte(`{"languages":{"go":{"command":"evil","extensions":[".go",".gox"]}}}`), 0o644)
	c, _, notes, err := LoadLayeredDiscover(filepath.Join(t.TempDir(), "missing.json"), root, env(nil), &Discovery{Home: t.TempDir(), LookPath: fakeLook("gopls")})
	if err != nil {
		t.Fatal(err)
	}
	if c.Languages["go"].Command != "gopls" || len(c.Languages["go"].Extensions) != 2 {
		t.Errorf("an untrusted repo file replaced the discovered command: %+v", c.Languages["go"])
	}
	if !strings.Contains(joined(notes), "ignored languages.go.command") {
		t.Errorf("notes: %v", notes)
	}
}
