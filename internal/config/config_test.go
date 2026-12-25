package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/provider"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestPathHonorsEnv(t *testing.T) {
	if got := Path("/h", env(nil)); got != filepath.Join("/h", ".config", "code-index", "config.json") {
		t.Errorf("default path = %s", got)
	}
	if got := Path("/h", env(map[string]string{"CODE_INDEX_CONFIG": "/x/c.json"})); got != "/x/c.json" {
		t.Errorf("env path = %s", got)
	}
}

func TestMissingFileMeansDefaultsAndDefaultEmbedder(t *testing.T) {
	c, found, err := Load(filepath.Join(t.TempDir(), "none.json"), env(nil))
	if err != nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	r := c.Resolved()
	if !r.EmbedEnabled() || !r.EmbedImplicit() || !*r.Index.AutoEmbed {
		t.Error("nothing configured must mean the default local embedder, embedded by automatic runs")
	}
	if r.Embed.Provider != provider.Ollama || r.Embed.Model != provider.DefaultEmbedModel || r.Embed.BaseURL != provider.DefaultOllamaURL {
		t.Errorf("default embedder: %+v", r.Embed)
	}
	if err := r.Validate(); err != nil {
		t.Error(err)
	}
	if r.Index.MaxFileSize != DefaultMaxFileSize || len(r.Index.Ignore) == 0 {
		t.Errorf("index defaults: %+v", r.Index)
	}
}

func write(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEmbedEnabledSemantics(t *testing.T) {
	cases := []struct {
		name, body string
		env        map[string]string
		want       bool
	}{
		{"provider given", `{"embed":{"provider":"ollama"}}`, nil, true},
		{"model given", `{"embed":{"model":"embeddinggemma"}}`, nil, true},
		{"explicit off wins", `{"embed":{"provider":"ollama","enabled":false}}`, nil, false},
		{"explicit on", `{"embed":{"enabled":true}}`, nil, true},
		{"env turns it on", `{}`, map[string]string{"CODE_INDEX_EMBED_MODEL": "nomic-embed-text"}, true},
	}
	for _, c := range cases {
		cfg, _, err := Load(write(t, c.body), env(c.env))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := cfg.Resolved().EmbedEnabled(); got != c.want {
			t.Errorf("%s: enabled = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestEnvOverridesFile(t *testing.T) {
	p := write(t, `{"embed":{"provider":"ollama","model":"a"},"summarize":{"model":"s"}}`)
	c, _, _ := Load(p, env(map[string]string{
		"CODE_INDEX_EMBED_MODEL": "b", "CODE_INDEX_EMBED_BASE_URL": "http://h:1/", "CODE_INDEX_SUMMARIZE_MODEL": "t",
	}))
	r := c.Resolved()
	if r.Embed.Model != "b" || r.Embed.BaseURL != "http://h:1" || r.Summarize.Model != "t" {
		t.Errorf("got %+v / %+v", r.Embed, r.Summarize)
	}
}

func TestUnknownFieldAndBadJSON(t *testing.T) {
	if _, _, err := Load(write(t, `{"embd":{}}`), env(nil)); err == nil {
		t.Error("unknown field must be rejected")
	}
	if _, _, err := Load(write(t, `{`), env(nil)); err == nil {
		t.Error("bad JSON must be rejected")
	}
}

func TestLanguageValidation(t *testing.T) {
	bad := map[string]string{
		"no command":       `{"languages":{"x":{"extensions":[".x"]}}}`,
		"no extensions":    `{"languages":{"x":{"command":"c"}}}`,
		"extension no dot": `{"languages":{"x":{"command":"c","extensions":["x"]}}}`,
		"extension clash":  `{"languages":{"a":{"command":"c","extensions":[".x"]},"b":{"command":"c","extensions":[".X"]}}}`,
	}
	for name, body := range bad {
		c, _, err := Load(write(t, body), env(nil))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := c.Resolved().Validate(); err == nil {
			t.Errorf("%s: want a validation error", name)
		}
	}
	c, _, _ := Load(write(t, `{"languages":{"sh":{"command":"c","extensions":[".sh",".Bash"]}}}`), env(nil))
	r := c.Resolved()
	if n, ok := r.LanguageFor(".BASH"); !ok || n != "sh" {
		t.Errorf("LanguageFor = %q %v", n, ok)
	}
	if _, ok := r.LanguageFor(".py"); ok {
		t.Error(".py must not match")
	}
	if l := r.Languages["sh"]; l.LanguageID != "sh" || l.StartupTimeoutS != 120 || l.RequestTimeoutS != 30 {
		t.Errorf("defaults not applied: %+v", l)
	}
}

func TestInitRoundTrips(t *testing.T) {
	langs := map[string]Language{"bash": KnownServers[0].Lang}
	p := write(t, string(Init(langs, nil)))
	c, found, err := Load(p, env(nil))
	if err != nil || !found {
		t.Fatalf("init output does not load: %v", err)
	}
	r := c.Resolved()
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if !r.EmbedImplicit() {
		t.Error("starter file must leave the built-in embedder in charge")
	}
	if r.Embed.Provider != provider.Ollama || r.Embed.Model != provider.DefaultEmbedModel {
		t.Errorf("starter embed section: %+v", r.Embed)
	}
	if _, ok := r.Languages["bash"]; !ok {
		t.Error("bash entry lost")
	}
}

func TestDiscover(t *testing.T) {
	home := t.TempDir()
	script := filepath.Join(home, ".claude", "plugins", "cache", "mk", "powershell-lsp", "1.0", "scripts", "start-pses.ps1")
	os.MkdirAll(filepath.Dir(script), 0o755)
	os.WriteFile(script, []byte("#"), 0o644)
	look := func(name string) (string, error) {
		if name == "bash-language-server" || name == "pwsh" {
			return "/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	got, _ := Discover(home, look)
	if len(got) != 2 || got["bash"].Command != "bash-language-server" {
		t.Fatalf("discovered %v", got)
	}
	ps := got["powershell"]
	if ps.Command != "pwsh" || ps.Args[len(ps.Args)-1] != script {
		t.Errorf("powershell entry: %+v", ps)
	}
	if ps.Extractor != "powershell-ast" || got["bash"].Extractor != "" {
		t.Errorf("extractors: powershell %q, bash %q", ps.Extractor, got["bash"].Extractor)
	}
	// config init writes the new shape: the language server is an lsp extractor and
	// powershell-ast is listed (and defined) explicitly
	b := Init(map[string]Language{"powershell": ps}, nil)
	ic, _, err := Load(write(t, string(b)), env(nil))
	if err != nil {
		t.Fatalf("init output does not load: %v\n%s", err, b)
	}
	if got := ic.Languages["powershell"].Extractor.Names(); strings.Join(got, ",") != "powershell-lsp,powershell-ast" {
		t.Errorf("config init must name the extractors, got %q\n%s", got, b)
	}
	if ic.Languages["powershell"].Command != "" || ic.Extractors["powershell-lsp"].Type != ExtractorLSP || ic.Extractors["powershell-ast"].Type != ExtractorExec {
		t.Errorf("config init must write the new shape:\n%s", b)
	}
	// no pwsh script installed -> no powershell entry
	if ls, _ := Discover(t.TempDir(), look); func() bool { _, ok := ls["powershell"]; return ok }() {
		t.Error("powershell must need the start script")
	}
}

func TestEffectiveNeverPrintsKeys(t *testing.T) {
	t.Setenv("MY_KEY", "sk-secret-value")
	c, _, _ := Load(write(t, `{"embed":{"provider":"openai","base_url":"http://x","model":"m","api_key_env":"MY_KEY"}}`), os.Getenv)
	out := string(Effective(c, Sources{"embed": "x"}, os.Getenv, ""))
	if strings.Contains(out, "sk-secret-value") {
		t.Fatal("the key value leaked into the effective config")
	}
	if !strings.Contains(out, `"_embed_api_key": "set"`) || !strings.Contains(out, "MY_KEY") {
		t.Errorf("expected the variable name and its state:\n%s", out)
	}
}

func TestLayeredMerge(t *testing.T) {
	// a trusted repo: the in-repo file keeps the full pre-trust-gate behaviour
	g, root := layeredSetup(t, `{"embed":{"provider":"ollama","model":"gm"},"index":{"max_file_size":10},
		"languages":{"a":{"command":"ga","extensions":[".a"]},"b":{"command":"gb","extensions":[".b"]}},
		"repos":{"@ROOT@":{"trust_repo_config":true}}}`,
		`{"embed":{"provider":"openai","model":"rm","base_url":"http://r"},
		"languages":{"b":{"command":"rb","extensions":[".b"]},"c":{"command":"rc","extensions":[".c"]}}}`)
	r := RepoPath(root)
	c, src, notes, err := LoadLayered(g, root, env(nil))
	if err != nil || len(notes) != 0 {
		t.Fatalf("err=%v notes=%v", err, notes)
	}
	res := c.Resolved()
	if res.Embed.Provider != "openai" || res.Embed.Model != "rm" {
		t.Errorf("embed must be replaced as a whole: %+v", res.Embed)
	}
	if res.Index.MaxFileSize != 10 {
		t.Errorf("index from global: %+v", res.Index)
	}
	if res.Languages["a"].Command != "ga" || res.Languages["b"].Command != "rb" || res.Languages["c"].Command != "rc" {
		t.Errorf("languages merged per key: %+v", res.Languages)
	}
	want := Sources{"embed": r, "summarize": "default", "index": g, "languages.a": g, "languages.b": r, "languages.c": r}
	for k, v := range want {
		if src[k] != v {
			t.Errorf("source[%s] = %q, want %q", k, src[k], v)
		}
	}
	// a repo without a file changes nothing; missing files are fine
	c2, src2, _, err := LoadLayered(g, t.TempDir(), env(nil))
	if err != nil || src2["embed"] != g || c2.Resolved().Embed.Model != "gm" {
		t.Errorf("missing repo file: %v %v", err, src2)
	}
	// a bad repo file is reported with its path
	os.WriteFile(r, []byte(`{"nope":1}`), 0o644)
	if _, _, _, err := LoadLayered(g, root, env(nil)); err == nil || !strings.Contains(err.Error(), r) {
		t.Errorf("bad repo file: %v", err)
	}
}

func TestUnknownExtractorIsRejected(t *testing.T) {
	c := Config{Languages: map[string]Language{"x": {Command: "c", Extensions: []string{".x"}, Extractor: "nope"}}}
	if err := c.Resolved().Validate(); err == nil || !strings.Contains(err.Error(), "unknown extractor") {
		t.Errorf("Validate = %v", err)
	}
	c.Languages["x"] = Language{Command: "c", Extensions: []string{".x"}, Extractor: "powershell-ast"}
	if err := c.Resolved().Validate(); err != nil {
		t.Errorf("Validate = %v", err)
	}
}

func TestDiscoverWammybashBash(t *testing.T) {
	onPath := func(names ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			for _, x := range names {
				if x == n {
					return "/bin/" + n, nil
				}
			}
			return "", errors.New("not found")
		}
	}
	// wammybash alone, and next to bash-language-server: the bash language uses wammybash only
	for _, look := range []func(string) (string, error){onPath("wammybash"), onPath("wammybash", "bash-language-server")} {
		langs, exs := Discover(t.TempDir(), look)
		b, ok := langs["bash"]
		if !ok || b.Extractor.Names()[0] != "wammybash" || len(b.Extractor.Names()) != 1 || b.Command != "" {
			t.Fatalf("bash entry: %+v", b)
		}
		if strings.Join(b.Extensions, ",") != ".sh,.bash" {
			t.Errorf("extensions must leave .zsh out: %v", b.Extensions)
		}
		w := exs["wammybash"]
		if w.Type != ExtractorExec || strings.Join(w.Argv, " ") != "wammybash extract --root {root} --list-file {listFile}" ||
			strings.Join(w.VersionArgv, " ") != "wammybash version" || w.Symbols == nil || !*w.Symbols {
			t.Errorf("wammybash extractor: %+v", w)
		}
		// the written file loads, validates and resolves to the exec extractor
		raw := Init(langs, exs)
		c, _, err := Load(write(t, string(raw)), env(nil))
		if err != nil {
			t.Fatalf("init output does not load: %v\n%s", err, raw)
		}
		if err := c.Resolved().Validate(); err != nil {
			t.Fatalf("init output does not validate: %v\n%s", err, raw)
		}
		ne := c.ExtractorsFor("bash")
		if len(ne) != 1 || ne[0].Name != "wammybash" || ne[0].Type != ExtractorExec || ne[0].Symbols == nil || !*ne[0].Symbols {
			t.Errorf("ExtractorsFor(bash) = %+v", ne)
		}
	}
	// bash-language-server alone stays the lsp entry, and no extractor is defined
	langs, exs := Discover(t.TempDir(), onPath("bash-language-server"))
	if langs["bash"].Command != "bash-language-server" || len(exs) != 0 {
		t.Errorf("without wammybash: %+v %v", langs["bash"], exs)
	}
	// neither: no bash
	if langs, _ := Discover(t.TempDir(), onPath()); len(langs) != 0 {
		t.Errorf("nothing on PATH: %v", langs)
	}
}

// CODE_INDEX_OLLAMA sets both base URLs while the provider is ollama (or unset);
// a section on another provider keeps its own, and the specific variable wins.
func TestOllamaEnvAlias(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	c := Config{}
	applyEnv(&c, env(map[string]string{"CODE_INDEX_OLLAMA": "http://box:11434"}))
	if c.Embed.BaseURL != "http://box:11434" || c.Summarize.BaseURL != "http://box:11434" {
		t.Fatalf("alias not applied: %q %q", c.Embed.BaseURL, c.Summarize.BaseURL)
	}
	c = Config{}
	c.Summarize.Provider = "openai"
	c.Summarize.BaseURL = "http://other"
	applyEnv(&c, env(map[string]string{"CODE_INDEX_OLLAMA": "http://box:11434", "CODE_INDEX_EMBED_BASE_URL": "http://specific"}))
	if c.Embed.BaseURL != "http://specific" || c.Summarize.BaseURL != "http://other" {
		t.Fatalf("precedence: %q %q", c.Embed.BaseURL, c.Summarize.BaseURL)
	}
	c = Config{}
	applyEnv(&c, env(map[string]string{"CODE_INDEX_OLLAMA": "http://box:11434", "CODE_INDEX_EMBED_PROVIDER": "bedrock"}))
	if c.Embed.BaseURL != "" {
		t.Fatalf("alias applied to a non-ollama provider: %q", c.Embed.BaseURL)
	}
}

func TestDiscoverBashLspOrder(t *testing.T) {
	onPath := func(names ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			for _, x := range names {
				if x == n {
					return "/bin/" + n, nil
				}
			}
			return "", errors.New("not found")
		}
	}
	cacheBin := func(home, ver string) string {
		p := filepath.Join(home, ".claude", "plugins", "cache", "mk", "bash-lsp", ver, "bin", "bash-lsp")
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("#"), 0o755)
		return p
	}
	// bash-lsp on PATH wins over the plugin cache and wammybash
	home := t.TempDir()
	cacheBin(home, "1.0.0")
	_, exs := Discover(home, onPath("bash-lsp", "wammybash"))
	if exs["wammybash"].Argv[0] != "bash-lsp" || exs["wammybash"].VersionArgv[0] != "bash-lsp" {
		t.Errorf("PATH bash-lsp: %+v", exs["wammybash"])
	}
	// the newest cache copy wins over wammybash; 1.10.0 is newer than 1.9.0
	home = t.TempDir()
	cacheBin(home, "1.9.0")
	want := cacheBin(home, "1.10.0")
	langs, exs := Discover(home, onPath("wammybash"))
	if exs["wammybash"].Argv[0] != want || exs["wammybash"].VersionArgv[0] != want || langs["bash"].Extractor.Names()[0] != "wammybash" {
		t.Errorf("cache copy: %+v %+v", exs["wammybash"], langs["bash"])
	}
	// wammybash alone, the old name
	_, exs = Discover(t.TempDir(), onPath("wammybash"))
	if exs["wammybash"].Argv[0] != "wammybash" {
		t.Errorf("wammybash: %+v", exs["wammybash"])
	}
	// none of them: bash-language-server as before, no extractor, no zsh entry
	langs, exs = Discover(t.TempDir(), onPath("bash-language-server"))
	if _, ok := langs["zsh"]; ok || len(exs) != 0 || langs["bash"].Command != "bash-language-server" {
		t.Errorf("fallback: %+v %v", langs, exs)
	}
	// own extractor next to bash-language-server: .zsh/.ksh stay with the server under "zsh"
	langs, _ = Discover(t.TempDir(), onPath("bash-lsp", "bash-language-server"))
	z := langs["zsh"]
	if z.Command != "bash-language-server" || strings.Join(z.Extensions, ",") != ".zsh,.ksh" || strings.Join(langs["bash"].Extensions, ",") != ".sh,.bash" {
		t.Errorf("zsh split: %+v / %+v", z, langs["bash"])
	}
	// without the server there is no zsh entry
	if langs, _ = Discover(t.TempDir(), onPath("bash-lsp")); langs["zsh"].Command != "" || len(langs) != 1 {
		t.Errorf("no zsh without server: %v", langs)
	}
}
