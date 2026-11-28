package config

import (
	"strings"
	"testing"
)

// embed.summaries defaults to true, can be switched off in the central file or
// in a repos entry, and an untrusted repo file cannot set it: the whole embed
// section of such a file is ignored.
func TestEmbedSummariesSwitch(t *testing.T) {
	cp, root := layeredSetup(t, `{"embed":{"provider":"ollama","model":"m"}}`, "")
	c, _, _, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if r := c.Resolved(); !r.EmbedSummaries() || r.Embed.Summaries == nil || !*r.Embed.Summaries {
		t.Errorf("default must be on: %+v", r.Embed.Summaries)
	}
	if !(Config{}).EmbedSummaries() {
		t.Error("an unresolved config counts as on")
	}

	cp, root = layeredSetup(t, `{"embed":{"provider":"ollama","model":"m","summaries":false}}`, "")
	c, _, _, err = LoadLayered(cp, root, env(nil))
	if err != nil || c.Resolved().EmbedSummaries() {
		t.Errorf("central false: err=%v summaries=%v", err, c.Resolved().EmbedSummaries())
	}

	// a repos entry of the central file may set it for its repo only
	root = t.TempDir()
	cp, _ = layeredAt(t, root, `{"embed":{"provider":"ollama","model":"m"},"repos":{"@ROOT@":{"embed":{"provider":"ollama","model":"m","summaries":false}}}}`, "")
	c, _, _, err = LoadLayered(cp, root, env(nil))
	if err != nil || c.Resolved().EmbedSummaries() {
		t.Errorf("repos entry false: err=%v summaries=%v", err, c.Resolved().EmbedSummaries())
	}
	c, _, _, err = LoadLayered(cp, t.TempDir(), env(nil))
	if err != nil || !c.Resolved().EmbedSummaries() {
		t.Errorf("another repo keeps the default: err=%v", err)
	}

	// an untrusted repo file cannot change it (its embed section is dropped)
	cp, root = layeredSetup(t, `{"embed":{"provider":"ollama","model":"m"}}`, `{"embed":{"summaries":false}}`)
	c, src, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil || !c.Resolved().EmbedSummaries() || src["embed"] != cp || !strings.Contains(joined(notes), "ignored embed") {
		t.Errorf("untrusted repo file: err=%v summaries=%v src=%v notes=%v", err, c.Resolved().EmbedSummaries(), src["embed"], notes)
	}
	// a trusted repo's own file may
	cp, root = layeredSetup(t, `{"embed":{"provider":"ollama","model":"m"},"repos":{"@ROOT@":{"trust_repo_config":true}}}`, `{"embed":{"provider":"ollama","model":"m","summaries":false}}`)
	c, _, _, err = LoadLayered(cp, root, env(nil))
	if err != nil || c.Resolved().EmbedSummaries() {
		t.Errorf("trusted repo file: err=%v summaries=%v", err, c.Resolved().EmbedSummaries())
	}
}

func TestEffectiveAndInitShowSummaries(t *testing.T) {
	r := Config{}.Resolved()
	if got := string(Effective(r, Sources{}, func(string) string { return "" }, "db")); !strings.Contains(got, `"summaries": true`) {
		t.Errorf("effective config lacks embed.summaries:\n%s", got)
	}
	if got := string(Init(nil, nil)); !strings.Contains(got, `"summaries": true`) {
		t.Errorf("config init lacks embed.summaries:\n%s", got)
	}
}
