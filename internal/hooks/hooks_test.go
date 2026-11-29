package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const existing = `{
    "model":   "opus",
    "permissions": { "allow": ["Bash(ls)"] },
    "hooks": {
        "Stop": [ { "hooks": [ { "type": "command", "command": "other-tool stop" } ] } ],
        "PostToolUse": [
            { "matcher": "Bash", "hooks": [ { "type": "command", "command": "audit.sh" } ] }
        ]
    },
    "env": {"A": "1"}
}
`

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.json")
	if body != "" {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func parse(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, b)
	}
	return m
}

func TestFreshFile(t *testing.T) {
	for _, body := range []string{"", "  \n", "{}", "{}\n", "{\n}\n"} {
		p := write(t, body)
		out, changed, err := Render(p, "/opt/bin/code-index")
		if err != nil || !changed {
			t.Fatalf("%q: %v %v", body, changed, err)
		}
		m := parse(t, out)
		h := m["hooks"].(map[string]any)
		for _, s := range Specs {
			g := h[s.Event].([]any)[0].(map[string]any)
			hk := g["hooks"].([]any)[0].(map[string]any)
			if g["matcher"] != s.Matcher || hk["type"] != "command" || hk["async"] != true || hk["timeout"] != float64(Timeout) ||
				hk["command"] != "/opt/bin/code-index index --hook --stdin-hook" {
				t.Errorf("%s: %v", s.Event, g)
			}
		}
	}
}

func TestExistingFileKeepsEveryOtherByte(t *testing.T) {
	p := write(t, existing)
	out, changed, err := Render(p, "/opt/bin/code-index")
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	m := parse(t, out)
	if m["model"] != "opus" || m["env"].(map[string]any)["A"] != "1" {
		t.Errorf("other keys changed: %v", m)
	}
	h := m["hooks"].(map[string]any)
	if len(h["Stop"].([]any)) != 1 || len(h["PostToolUse"].([]any)) != 2 || len(h["SessionStart"].([]any)) != 1 {
		t.Errorf("hooks: %v", h)
	}
	// everything before the first inserted byte and the untouched lines are identical
	got := string(out)
	for _, line := range strings.Split(existing, "\n") {
		if line != "" && !strings.Contains(got, line) && !strings.HasSuffix(line, "]") {
			t.Errorf("line lost or reformatted: %q\n%s", line, got)
		}
	}
	if !strings.HasPrefix(got, existing[:strings.Index(existing, `"Bash"`)]) {
		t.Errorf("the text before the edit changed:\n%s", got)
	}
	if !strings.Contains(got, `"model":   "opus"`) || !strings.Contains(got, `{ "allow": ["Bash(ls)"] }`) {
		t.Errorf("odd spacing was normalized:\n%s", got)
	}
}

func TestRepeatIsANoOp(t *testing.T) {
	p := write(t, existing)
	out, _, err := Render(p, "/opt/bin/code-index")
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(p, out); err != nil {
		t.Fatal(err)
	}
	again, changed, err := Render(p, "/other/path/code-index")
	if err != nil || changed || string(again) != string(out) {
		t.Fatalf("second run: changed=%v err=%v\n%s", changed, err, again)
	}
	if got := Active(p); len(got) != 2 {
		t.Errorf("Active = %v", got)
	}
}

func TestUninstallRemovesOnlyOurs(t *testing.T) {
	p := write(t, existing)
	out, _, _ := Render(p, "/opt/bin/code-index")
	if err := Write(p, out); err != nil {
		t.Fatal(err)
	}
	back, changed, err := RenderUninstall(p)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if string(back) != existing {
		t.Errorf("install then uninstall is not the identity:\n--- got\n%s\n--- want\n%s", back, existing)
	}
	// fresh install then uninstall leaves an empty object, not our keys
	q := write(t, "")
	out, _, _ = Render(q, "/b")
	os.WriteFile(q, out, 0o644)
	back, changed, err = RenderUninstall(q)
	if err != nil || !changed || len(parse(t, back)) != 0 {
		t.Errorf("fresh uninstall: %v %v\n%s", changed, err, back)
	}
	// nothing to remove
	if _, changed, _ := RenderUninstall(write(t, existing)); changed {
		t.Error("uninstall changed a file without our hooks")
	}
	if _, changed, err := RenderUninstall(filepath.Join(t.TempDir(), "none.json")); changed || err != nil {
		t.Errorf("missing file: %v %v", changed, err)
	}
}

func TestUninstallFromMixedGroupsAndOneLineFiles(t *testing.T) {
	// our handler sits beside another one in the same group, in a compact file
	mixed := `{"a":1,"hooks":{"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"x"},{"type":"command","command":"/b/code-index index --hook --stdin-hook"}]},{"hooks":[{"type":"command","command":"y"}]}]},"z":2}`
	p := write(t, mixed)
	back, changed, err := RenderUninstall(p)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	want := `{"a":1,"hooks":{"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"x"}]},{"hooks":[{"type":"command","command":"y"}]}]},"z":2}`
	if string(back) != want {
		t.Errorf("got  %s\nwant %s", back, want)
	}
	// install into a compact file stays compact and valid
	out, _, err := Render(write(t, `{"a":1}`), "/b")
	if err != nil || strings.Contains(string(out), "\n") {
		t.Errorf("compact install: %v %q", err, out)
	}
	parse(t, out)
}

func TestInvalidInputIsRefused(t *testing.T) {
	for name, body := range map[string]string{
		"broken json":      `{"hooks": `,
		"not an object":    `[1,2]`,
		"hooks not object": `{"hooks": []}`,
		"event not array":  `{"hooks": {"SessionStart": {}}}`,
		"trailing text":    `{} x`,
	} {
		p := write(t, body)
		if _, _, err := Render(p, "/b"); err == nil {
			t.Errorf("%s: no error", name)
		}
		if _, _, err := RenderUninstall(p); err == nil && name != "event not array" {
			t.Errorf("%s (uninstall): no error", name)
		}
	}
}

func TestWriteIsAtomicKeepsModeAndBacksUpOnce(t *testing.T) {
	p := write(t, existing)
	os.Chmod(p, 0o640)
	out, _, _ := Render(p, "/b")
	if err := Write(p, out); err != nil {
		t.Fatal(err)
	}
	bak, err := os.ReadFile(p + ".bak-code-index")
	if err != nil || string(bak) != existing {
		t.Fatalf("backup: %v %q", err, bak)
	}
	if err := Write(p, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if bak2, _ := os.ReadFile(p + ".bak-code-index"); string(bak2) != existing {
		t.Error("the backup was overwritten")
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o640 && os.PathSeparator == '/' {
		t.Errorf("mode %v", fi.Mode())
	}
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(p), ".settings-*")); len(m) != 0 {
		t.Errorf("temp files left: %v", m)
	}
}

func TestCommandQuoting(t *testing.T) {
	if got := Command("/a b/code-index"); !strings.HasSuffix(got, " index --hook --stdin-hook") || !strings.Contains(got, "a b") || got[0] == '/' {
		if os.PathSeparator == '/' {
			t.Errorf("quoting: %q", got)
		}
	}
}

func TestOneLineFileWithTrailingNewlineStaysOnOneLine(t *testing.T) {
	out, _, err := Render(write(t, "{\"a\":1}\n"), "/b")
	if err != nil || strings.Count(string(out), "\n") != 1 {
		t.Errorf("%v %q", err, out)
	}
	parse(t, out)
}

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
