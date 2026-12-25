package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSearchAndAutoDefaults(t *testing.T) {
	c := Config{}.Resolved()
	if c.Search.EmbedTimeoutMS != 3000 || c.Search.MaxTerms != 24 {
		t.Errorf("search defaults: %+v", c.Search)
	}
	x := c.Index
	if x.Auto != AutoEdit || x.AutoDebounceMS != DefaultAutoDebounceMS || x.AutoDeadlineS != DefaultAutoDeadlineS || x.AutoModelS != DefaultAutoModelS ||
		x.AutoEmbed == nil || *x.AutoEmbed || x.AutoSummarize == nil || *x.AutoSummarize {
		t.Errorf("index defaults: %+v", x)
	}
	if again := c.Resolved(); *again.Index.AutoEmbed != false || again.Index.Auto != AutoEdit {
		t.Errorf("Resolved is not idempotent: %+v", again.Index)
	}
}

func TestSearchAndAutoValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		mut  func(*Config)
		want string
	}{
		"embed_timeout_ms": {func(c *Config) { c.Search.EmbedTimeoutMS = -1 }, "search.embed_timeout_ms must not be negative"},
		"max_terms":        {func(c *Config) { c.Search.MaxTerms = -2 }, "search.max_terms must not be negative"},
		"auto":             {func(c *Config) { c.Index.Auto = "always" }, `index.auto must be "off", "session" or "edit"`},
		"debounce":         {func(c *Config) { c.Index.AutoDebounceMS = -1 }, "index.auto_debounce_ms must not be negative"},
		"deadline":         {func(c *Config) { c.Index.AutoDeadlineS = -1 }, "index.auto_deadline_s must not be negative"},
		"model limit":      {func(c *Config) { c.Index.AutoModelS = -1 }, "index.auto_model_s must not be negative"},
		"repos entry":      {func(c *Config) { c.Repos = map[string]Config{"/x": {Index: Index{Auto: "x"}}} }, `repos."/x".index.auto`},
	} {
		t.Run(name, func(t *testing.T) {
			var c Config
			tc.mut(&c)
			if err := c.Resolved().Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Validate = %v, want %q", err, tc.want)
			}
		})
	}
	ok := Config{Index: Index{Auto: AutoOff}, Search: SearchConfig{MaxTerms: 5}}
	if err := ok.Resolved().Validate(); err != nil {
		t.Errorf("valid config rejected: %v", err)
	}
}

func TestAutoEnvOverridesFile(t *testing.T) {
	cp, root := layeredSetup(t, `{"index":{"auto":"session"}}`, "")
	c, _, _, err := LoadLayered(cp, root, env(map[string]string{"CODE_INDEX_AUTO": "off"}))
	if err != nil || c.Resolved().Index.Auto != "off" {
		t.Fatalf("env override: %v %+v", err, c.Index)
	}
	c, _, _, err = LoadLayered(cp, root, env(nil))
	if err != nil || c.Resolved().Index.Auto != "session" {
		t.Fatalf("file value: %v %+v", err, c.Index)
	}
}

func TestSearchAndAutoLayering(t *testing.T) {
	central := `{"search":{"embed_timeout_ms":500,"max_terms":8},"index":{"auto":"edit","auto_debounce_ms":1000,"auto_embed":true,"auto_summarize":true},
		"repos":{"@ROOT@":{"search":{"max_terms":4},"index":{"auto_debounce_ms":2000}}}}`
	cp, root := layeredSetup(t, central, `{"search":{"embed_timeout_ms":900},"index":{"auto":"session","auto_deadline_s":7}}`)
	c, src, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Resolved()
	// search: merged key by key, the most specific layer that sets a key wins
	if r.Search.EmbedTimeoutMS != 900 || r.Search.MaxTerms != 4 {
		t.Errorf("search: %+v", r.Search)
	}
	if !strings.Contains(src["search"], "config.json") || strings.Contains(src["search"], "#repos") {
		t.Errorf("search source: %v", src)
	}
	// index: the repo file (untrusted) lowers auto and sets the deadline; the repos entry's
	// debounce and the central auto_embed survive because the later layers leave them out
	x := r.Index
	if x.Auto != "session" || x.AutoDeadlineS != 7 || x.AutoDebounceMS != 2000 || !*x.AutoEmbed || !*x.AutoSummarize {
		t.Errorf("index: %+v", x)
	}
	if len(notes) != 0 {
		t.Errorf("unexpected notes: %v", notes)
	}
}

func TestUntrustedRepoFileKeepsAutoButLosesSpend(t *testing.T) {
	repo := `{"index":{"auto":"session","auto_debounce_ms":5,"auto_embed":true,"auto_summarize":false,"ignore":["x"],"max_file_size":10},"search":{"embed_timeout_ms":1,"max_terms":2}}`
	cp, root := layeredSetup(t, `{"embed":{"model":"m"}}`, repo)
	c, _, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	x := c.Resolved().Index
	if x.Auto != "session" || x.AutoDebounceMS != 5 || x.Ignore[len(x.Ignore)-1] != "x" || x.MaxFileSize != 10 {
		t.Errorf("allowed keys lost: %+v", x)
	}
	if *x.AutoEmbed || *x.AutoSummarize {
		t.Errorf("an untrusted file set a spending key: %+v", x)
	}
	all := joined(notes)
	for _, want := range []string{"ignored index.auto_embed (a repo file cannot make automatic runs spend money or compute unless trusted)", "ignored index.auto_summarize"} {
		if !strings.Contains(all, want) {
			t.Errorf("notes lack %q:\n%s", want, all)
		}
	}
	if s := c.Resolved().Search; s.EmbedTimeoutMS != 1 || s.MaxTerms != 2 {
		t.Errorf("search from an untrusted file: %+v", s)
	}
	// a central value survives the untrusted file's attempt
	cp, root = layeredSetup(t, `{"index":{"auto_embed":false,"auto_summarize":true}}`, `{"index":{"auto_embed":true}}`)
	c, _, _, _ = LoadLayered(cp, root, env(nil))
	if x := c.Resolved().Index; *x.AutoEmbed || !*x.AutoSummarize {
		t.Errorf("central values not kept: %+v", x)
	}
}

func TestTrustedRepoFileKeepsSpendKeys(t *testing.T) {
	cp, root := layeredSetup(t, `{"repos":{"@ROOT@":{"trust_repo_config":true}}}`, `{"index":{"auto_embed":true,"auto_summarize":true}}`)
	c, _, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if x := c.Resolved().Index; !*x.AutoEmbed || !*x.AutoSummarize || len(notes) != 0 {
		t.Errorf("trusted: %+v notes %v", x, notes)
	}
}

func TestEffectiveAndInitShowTheNewKeys(t *testing.T) {
	eff := string(Effective(Config{}, nil, env(nil), "db"))
	for _, want := range []string{`"embed_timeout_ms": 3000`, `"max_terms": 24`, `"auto": "edit"`, `"auto_debounce_ms": 10000`, `"auto_summarize": false`, `"auto_deadline_s": 120`} {
		if !strings.Contains(eff, want) {
			t.Errorf("config output lacks %s:\n%s", want, eff)
		}
	}
	ini := string(Init(nil, nil))
	for _, want := range []string{`"embed_timeout_ms": 3000`, `"auto": "edit"`, "Claude Code plugin"} {
		if !strings.Contains(ini, want) {
			t.Errorf("config init lacks %s", want)
		}
	}
	// the starter file pins neither the built-in embedder nor auto_embed
	var raw struct {
		Embed map[string]any `json:"embed"`
		Index map[string]any `json:"index"`
	}
	if err := json.Unmarshal([]byte(ini), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"enabled", "provider", "model", "base_url"} {
		if _, ok := raw.Embed[k]; ok {
			t.Errorf("config init pins embed.%s", k)
		}
	}
	if _, ok := raw.Index["auto_embed"]; ok {
		t.Error("config init pins index.auto_embed")
	}
}
