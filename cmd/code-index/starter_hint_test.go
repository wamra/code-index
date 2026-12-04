package main

import (
	"strings"
	"testing"
)

// oldPins is the embed and index content the `config init` of v2.0.0 wrote.
func oldPins(t *testing.T, e env, embedOverride map[string]any, autoEmbed any) {
	t.Helper()
	embed := map[string]any{"enabled": false, "summaries": true, "provider": "ollama", "base_url": "http://localhost:11434", "model": "embeddinggemma", "dims": 768, "api_key_env": ""}
	for k, v := range embedOverride {
		embed[k] = v
	}
	patchConfig(t, e, map[string]any{"embed": embed, "index": map[string]any{"auto_embed": autoEmbed, "auto_debounce_ms": 1}})
}

func hintCount(out string) int { return strings.Count(out, "older `code-index config init`") }

func TestOldStarterHintInDoctorAndStats(t *testing.T) {
	e := setup(t, "")
	defaultOn(t, closedURL(t)) // the real Ollama is never asked
	mustOK(t, "index", e.root, "--quiet")

	shows := func(want int, why string) {
		t.Helper()
		for _, c := range [][]string{{"stats"}, {"stats", "--brief"}, {"doctor"}, {"doctor", "--no-index"}} {
			code, out, errw := cli(t, c...)
			if code != 0 {
				t.Fatalf("%s: %v exit %d\n%s%s", why, c, code, out, errw)
			}
			if n := hintCount(out); n != want {
				t.Errorf("%s: %v printed the hint %d time(s), want %d:\n%s", why, c, n, want, out)
			}
			if want == 1 && !strings.Contains(out, "code-index config upgrade") {
				t.Errorf("%s: %v hint lacks the command:\n%s", why, c, out)
			}
		}
	}

	shows(0, "no starter")

	oldPins(t, e, nil, false)
	shows(1, "old starter")
	if out := mustOK(t, "stats"); !strings.Contains(out, "semantic:    off (embed.enabled is false or CODE_INDEX_EMBED is off)") {
		t.Errorf("the semantic line changed:\n%s", out)
	}
	if out := mustOK(t, "doctor"); !strings.Contains(out, "ok    config hint") {
		t.Errorf("doctor line is not ok-level:\n%s", out)
	}

	// auto_embed unset matches too
	oldPins(t, e, nil, nil)
	shows(1, "auto_embed unset")

	// the environment decides: no hint, because the file is not why embeddings are off (or on)
	t.Setenv("CODE_INDEX_EMBED", "off")
	shows(0, "CODE_INDEX_EMBED=off")
	t.Setenv("CODE_INDEX_EMBED", "on")
	shows(0, "CODE_INDEX_EMBED=on")
	t.Setenv("CODE_INDEX_EMBED", "")

	// not the old starter: edited, enabled, or auto_embed chosen
	oldPins(t, e, map[string]any{"provider": "openai"}, false)
	shows(0, "edited provider")
	oldPins(t, e, map[string]any{"enabled": true}, false)
	shows(0, "enabled true")
	oldPins(t, e, nil, true)
	shows(0, "auto_embed true")
	patchConfig(t, e, map[string]any{"embed": map[string]any{}, "index": map[string]any{"auto_debounce_ms": 1}})
	shows(0, "new-style file")

	// only the central file counts: the same pins in a repo's own file say nothing
	writeRepoFile(t, e.root, map[string]any{"embed": map[string]any{"enabled": false, "provider": "ollama", "model": "embeddinggemma"}, "index": map[string]any{"auto_embed": false}})
	shows(0, "repo-level file")
}
