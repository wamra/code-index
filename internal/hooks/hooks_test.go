package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginEnabled(t *testing.T) {
	dir := t.TempDir()
	w := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	on := w("on.json", `{"enabledPlugins":{"code-index@wammy-plugins":true,"other@x":false}}`)
	off := w("off.json", `{"enabledPlugins":{"code-index@wammy-plugins":false,"code-index-search@code-index-plugin":false}}`)
	other := w("other.json", `{"enabledPlugins":{"code-index-searcher@x":true,"code-indexer@x":true}}`)
	odd := w("odd.json", `{"enabledPlugins":{"code-index@x":"yes"}}`)
	bad := w("bad.json", `{`)
	none := w("none.json", `{}`)
	missing := filepath.Join(dir, "missing.json")
	if !PluginEnabled(none, on) || !PluginEnabled(missing, bad, on) {
		t.Fatal("enabled plugin not found")
	}
	if PluginEnabled(off, other, odd, bad, none, missing) || PluginEnabled() {
		t.Fatal("a disabled or different plugin counted as enabled")
	}
	legacy := w("legacy.json", `{"enabledPlugins":{"code-index-search@code-index-plugin":true}}`)
	if !PluginEnabled(legacy) {
		t.Fatal("legacy code-index-search plugin not found")
	}
	if !IsPluginKey("code-index@x") || !IsPluginKey("code-index-search@x") || IsPluginKey("code-indexer@x") {
		t.Fatal("IsPluginKey")
	}
	if IsLegacyPluginKey("code-index@x") || !IsLegacyPluginKey("code-index-search@x") {
		t.Fatal("IsLegacyPluginKey")
	}
	msg := LegacyPluginMessage("code-index-search@wammy-plugins")
	for _, w := range []string{"old plugin name", "claude plugin uninstall code-index-search@wammy-plugins", "claude plugin install code-index@wammy-plugins"} {
		if !strings.Contains(msg, w) {
			t.Fatalf("legacy message %q lacks %q", msg, w)
		}
	}
}

func TestActiveFindsOldCommandHooksReadOnly(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "settings.json")
	body := `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"/b/code-index index --hook --stdin-hook"}]}],"PostToolUse":[{"hooks":[{"type":"command","command":"other-tool"}]}],"Stop":[{"hooks":[{"type":"command","command":"x index --hook --stdin-hook"}]}]}}`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got := Active(p)
	if len(got) != 1 || got[0] != "SessionStart" {
		t.Fatalf("Active = %v", got)
	}
	if b, _ := os.ReadFile(p); string(b) != body {
		t.Fatal("Active changed the file")
	}
	if Active(filepath.Join(dir, "missing.json")) != nil {
		t.Fatal("missing file")
	}
	os.WriteFile(p, []byte("{"), 0o644)
	if Active(p) != nil {
		t.Fatal("invalid JSON")
	}
	msg := HooksMessage(p, []string{"SessionStart"})
	if !strings.Contains(msg, "by hand") || !strings.Contains(msg, "claude plugin install code-index@wammy-plugins") {
		t.Fatalf("hooks message: %q", msg)
	}
}

func TestOldPluginKeys(t *testing.T) {
	for id, want := range map[string]bool{"code-index-search@x": true, "code-index@code-index": true, "code-index@wammy-plugins": false, "other@code-index": false} {
		if IsOldPluginKey(id) != want {
			t.Errorf("IsOldPluginKey(%q) != %v", id, want)
		}
	}
	if m := LegacyPluginMessage("code-index@code-index"); !strings.Contains(m, "old local copy") || !strings.Contains(m, "claude plugin uninstall code-index@code-index") {
		t.Errorf("local copy message: %q", m)
	}
}
