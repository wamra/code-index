package config

import (
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/provider"
)

// TestEmbedModes pins which settings leave the built-in local embedder in
// charge (implicit), which choose one (explicit) and which switch it off, and
// what auto_embed defaults to in each.
func TestEmbedModes(t *testing.T) {
	cases := []struct {
		name, body    string
		env           map[string]string
		on, implicit  bool
		autoEmbed     bool
		wantBaseURL   string
		wantProviders string
	}{
		{"nothing set", `{}`, nil, true, true, true, provider.DefaultOllamaURL, provider.Ollama},
		{"only summaries", `{"embed":{"summaries":false}}`, nil, true, true, true, provider.DefaultOllamaURL, provider.Ollama},
		{"local base url", `{"embed":{"base_url":"http://127.0.0.1:9999/"}}`, nil, true, true, true, "http://127.0.0.1:9999", provider.Ollama},
		{"CODE_INDEX_OLLAMA", `{}`, map[string]string{"CODE_INDEX_OLLAMA": "http://localhost:8123"}, true, true, true, "http://localhost:8123", provider.Ollama},
		{"remote base url stays off the default", `{"embed":{"base_url":"https://embed.example.com"}}`, nil, false, false, false, "https://embed.example.com", provider.Ollama},
		{"enabled false", `{"embed":{"enabled":false}}`, nil, false, false, false, provider.DefaultOllamaURL, provider.Ollama},
		{"enabled true", `{"embed":{"enabled":true}}`, nil, true, false, false, provider.DefaultOllamaURL, provider.Ollama},
		{"model given", `{"embed":{"model":"nomic-embed-text"}}`, nil, true, false, false, provider.DefaultOllamaURL, provider.Ollama},
		{"hosted provider", `{"embed":{"provider":"openai","model":"text-embedding-3-small"}}`, nil, true, false, false, provider.DefaultOpenAIURL, provider.OpenAI},
		{"env off", `{}`, map[string]string{"CODE_INDEX_EMBED": "off"}, false, false, false, provider.DefaultOllamaURL, provider.Ollama},
		{"env off beats a provider", `{"embed":{"provider":"ollama","enabled":true}}`, map[string]string{"CODE_INDEX_EMBED": "FALSE"}, false, false, false, provider.DefaultOllamaURL, provider.Ollama},
		{"env on", `{"embed":{"enabled":false}}`, map[string]string{"CODE_INDEX_EMBED": "on"}, true, false, false, provider.DefaultOllamaURL, provider.Ollama},
		{"env model", `{}`, map[string]string{"CODE_INDEX_EMBED_MODEL": "m"}, true, false, false, provider.DefaultOllamaURL, provider.Ollama},
	}
	for _, c := range cases {
		cfg, _, err := Load(write(t, c.body), env(c.env))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		r := cfg.Resolved()
		if err := r.Validate(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if r.EmbedEnabled() != c.on || r.EmbedImplicit() != c.implicit || *r.Index.AutoEmbed != c.autoEmbed {
			t.Errorf("%s: enabled=%v implicit=%v auto_embed=%v, want %v %v %v", c.name, r.EmbedEnabled(), r.EmbedImplicit(), *r.Index.AutoEmbed, c.on, c.implicit, c.autoEmbed)
		}
		if r.Embed.BaseURL != c.wantBaseURL || r.Embed.Provider != c.wantProviders {
			t.Errorf("%s: provider %s at %s", c.name, r.Embed.Provider, r.Embed.BaseURL)
		}
		if r.EmbedImplicit() && (r.Embed.Model != provider.DefaultEmbedModel || provider.Hosted(r.Embed.Provider, r.Embed.BaseURL)) {
			t.Errorf("%s: the default must be the local default model, got %s", c.name, r.Embed.Model)
		}
		if r.Resolved().EmbedImplicit() != r.EmbedImplicit() {
			t.Errorf("%s: Resolved is not idempotent", c.name)
		}
	}
}

// TestExplicitAutoEmbedWins: an auto_embed value in the config beats the default
// in both directions.
func TestExplicitAutoEmbedWins(t *testing.T) {
	for _, c := range []struct {
		body string
		want bool
	}{
		{`{"index":{"auto_embed":false}}`, false},
		{`{"embed":{"model":"m"},"index":{"auto_embed":true}}`, true},
		{`{"embed":{"model":"m"}}`, false},
	} {
		cfg, _, err := Load(write(t, c.body), env(nil))
		if err != nil {
			t.Fatal(err)
		}
		if got := *cfg.Resolved().Index.AutoEmbed; got != c.want {
			t.Errorf("%s: auto_embed = %v, want %v", c.body, got, c.want)
		}
	}
}

// TestUntrustedRepoFileCannotChangeTheEmbedder: a repo's own file loses its
// embed section and auto_embed, so it can neither pick a hosted provider nor
// switch the default off or on.
func TestUntrustedRepoFileCannotChangeTheEmbedder(t *testing.T) {
	repo := `{"embed":{"provider":"openai","model":"text-embedding-3-small","enabled":true},"index":{"auto_embed":false}}`
	cp, root := layeredSetup(t, `{}`, repo)
	c, _, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	r := c.Resolved()
	if !r.EmbedImplicit() || r.Embed.Provider != provider.Ollama || r.Embed.Model != provider.DefaultEmbedModel || provider.Hosted(r.Embed.Provider, r.Embed.BaseURL) {
		t.Errorf("an untrusted file changed the embedder: %+v", r.Embed)
	}
	if !*r.Index.AutoEmbed {
		t.Error("an untrusted file switched the default auto_embed off")
	}
	if all := strings.Join(notes, "\n"); !strings.Contains(all, "embed") || !strings.Contains(all, "auto_embed") {
		t.Errorf("the repo file's embed and auto_embed were dropped without a note: %v", notes)
	}
}

// TestTrustedEntriesCanSwitchTheDefaultOff: the central file and a repos entry
// may set embed.enabled false.
func TestTrustedEntriesCanSwitchTheDefaultOff(t *testing.T) {
	root := t.TempDir()
	cp, root := layeredAt(t, root, `{"repos":{"@ROOT@":{"embed":{"enabled":false}}}}`, "")
	c, _, _, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if r := c.Resolved(); r.EmbedEnabled() || *r.Index.AutoEmbed {
		t.Errorf("repos entry embed.enabled false: enabled=%v auto_embed=%v", r.EmbedEnabled(), *r.Index.AutoEmbed)
	}
}
