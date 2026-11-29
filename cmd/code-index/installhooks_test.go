package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const otherSettings = `{
  "theme": "dark",
  "hooks": {
    "PostToolUse": [
      { "matcher": "Bash", "hooks": [ { "type": "command", "command": "audit.sh" } ] }
    ]
  }
}
`

func settingsFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.json")
	if body != "" {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func readFileT(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallHooksFreshPreservingRepeatDryRunUninstall(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "code-index")
	// a fresh (missing) file
	fresh := settingsFile(t, "")
	out := mustOK(t, "install-hooks", "--settings", fresh, "--binary", bin)
	if !strings.Contains(out, "installed the code-index hooks") || !strings.Contains(out, "OR the mod") {
		t.Errorf("output: %s", out)
	}
	var m struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
				Async   bool   `json:"async"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(readFileT(t, fresh)), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Hooks) != 2 {
		t.Fatalf("events: %v", m.Hooks)
	}
	ss, pt := m.Hooks["SessionStart"][0], m.Hooks["PostToolUse"][0]
	if ss.Matcher != "startup|resume|clear" || pt.Matcher != "Edit|Write|MultiEdit|NotebookEdit" {
		t.Errorf("matchers: %q %q", ss.Matcher, pt.Matcher)
	}
	h := pt.Hooks[0]
	if h.Type != "command" || !h.Async || h.Timeout != 180 || !strings.HasSuffix(h.Command, " index --hook --stdin-hook") || !strings.Contains(h.Command, "code-index") {
		t.Errorf("handler: %+v", h)
	}

	// an existing file with unrelated hooks: nothing else changes
	p := settingsFile(t, otherSettings)
	mustOK(t, "install-hooks", "--settings", p, "--binary", bin)
	got := readFileT(t, p)
	if !strings.HasPrefix(got, "{\n  \"theme\": \"dark\",\n  \"hooks\": {\n    \"PostToolUse\": [\n      { \"matcher\": \"Bash\", \"hooks\": [ { \"type\": \"command\", \"command\": \"audit.sh\" } ] }") {
		t.Errorf("existing text changed:\n%s", got)
	}
	if !strings.Contains(got, "audit.sh") || strings.Count(got, "index --hook --stdin-hook") != 2 {
		t.Errorf("result:\n%s", got)
	}

	// a repeat run is a no-op: same bytes, the file is not even rewritten
	before := readFileT(t, p)
	fi1, _ := os.Stat(p)
	out = mustOK(t, "install-hooks", "--settings", p, "--binary", bin)
	fi2, _ := os.Stat(p)
	if readFileT(t, p) != before || !strings.Contains(out, "already installed") || !fi1.ModTime().Equal(fi2.ModTime()) {
		t.Errorf("repeat run: %s", out)
	}

	// dry run: prints a diff, writes nothing
	q := settingsFile(t, otherSettings)
	out = mustOK(t, "install-hooks", "--settings", q, "--binary", bin, "--dry-run")
	if readFileT(t, q) != otherSettings || exists(q+".bak-code-index") {
		t.Error("--dry-run wrote")
	}
	if !strings.Contains(out, "dry run") || !strings.Contains(out, "+    \"SessionStart\": [") || !strings.Contains(out, "index --hook --stdin-hook") {
		t.Errorf("dry-run output:\n%s", out)
	}
	if out := mustOK(t, "install-hooks", "--settings", settingsFile(t, ""), "--binary", bin, "--dry-run"); !strings.Contains(out, "+") {
		t.Errorf("dry-run on a missing file: %s", out)
	}

	// uninstall removes only ours and restores the original text
	out = mustOK(t, "install-hooks", "--settings", p, "--uninstall")
	if readFileT(t, p) != otherSettings || !strings.Contains(out, "removed") {
		t.Errorf("uninstall:\n%s\n%s", out, readFileT(t, p))
	}
	if out := mustOK(t, "install-hooks", "--settings", p, "--uninstall"); !strings.Contains(out, "no code-index hooks to remove") {
		t.Errorf("second uninstall: %s", out)
	}
	if out := mustOK(t, "install-hooks", "--settings", p, "--uninstall", "--dry-run"); !strings.Contains(out, "no code-index hooks to remove") {
		t.Errorf("dry uninstall: %s", out)
	}
}

func TestInstallHooksRefusesInvalidJSONUntouched(t *testing.T) {
	for _, body := range []string{`{"hooks": `, `[]`, `{"hooks": {"SessionStart": 3}}`} {
		p := settingsFile(t, body)
		code, _, errw := cli(t, "install-hooks", "--settings", p, "--binary", "/b/code-index")
		if code != 1 || !strings.Contains(errw, "was not changed") {
			t.Errorf("%q: code %d %q", body, code, errw)
		}
		if readFileT(t, p) != body || exists(p+".bak-code-index") {
			t.Errorf("%q: the file was touched", body)
		}
		if code, _, _ := cli(t, "install-hooks", "--settings", p, "--uninstall"); code == 0 && body != `{"hooks": {"SessionStart": 3}}` {
			t.Errorf("%q: uninstall accepted it", body)
		}
	}
}

func TestInstallHooksDefaultsToTheClaudeConfigDir(t *testing.T) {
	e := setupOpts(t, "", "")
	_ = e
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	mustOK(t, "install-hooks", "--binary", "/b/code-index")
	if !strings.Contains(readFileT(t, filepath.Join(dir, "settings.json")), "index --hook --stdin-hook") {
		t.Error("the default settings file was not written")
	}
}

func TestDoctorReportsWhichAutomationIsActive(t *testing.T) {
	e := setupOpts(t, "", "")
	mustOK(t, "index", e.root, "--quiet")
	settings := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json")
	doctor := func() string { _, out, _ := cli(t, "doctor"); return out }
	line := func(out string) string {
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "auto-index ") && !strings.Contains(l, "auto-index run") {
				return l
			}
		}
		return ""
	}
	if l := line(doctor()); !strings.HasPrefix(l, "WARN") || !strings.Contains(l, "nothing triggers it") || !strings.Contains(l, "index.auto edit") {
		t.Errorf("neither: %q", l)
	}
	mustOK(t, "install-hooks", "--binary", "/b/code-index")
	if l := line(doctor()); !strings.HasPrefix(l, "ok") || !strings.Contains(l, "triggered by install-hooks (SessionStart, PostToolUse") {
		t.Errorf("hooks: %q", l)
	}
	// the mod enabled as well: both
	b, _ := os.ReadFile(settings)
	var m map[string]any
	json.Unmarshal(b, &m)
	m["enabledPlugins"] = map[string]any{"code-index@code-index": true}
	b, _ = json.Marshal(m)
	os.WriteFile(settings, b, 0o644)
	if l := line(doctor()); !strings.HasPrefix(l, "WARN") || !strings.Contains(l, "BOTH") {
		t.Errorf("both: %q", l)
	}
	// the mod's option off: hooks only
	m["pluginConfigs"] = map[string]any{"code-index@code-index": map[string]any{"options": map[string]any{"auto_index": false}}}
	b, _ = json.Marshal(m)
	os.WriteFile(settings, b, 0o644)
	if l := line(doctor()); !strings.HasPrefix(l, "ok") || !strings.Contains(l, "install-hooks") || strings.Contains(l, "BOTH") {
		t.Errorf("mod option off: %q", l)
	}
	// mod only
	mustOK(t, "install-hooks", "--uninstall")
	b, _ = os.ReadFile(settings)
	m = nil
	json.Unmarshal(b, &m)
	delete(m, "pluginConfigs")
	b, _ = json.Marshal(m)
	os.WriteFile(settings, b, 0o644)
	if l := line(doctor()); !strings.HasPrefix(l, "ok") || !strings.Contains(l, "provided by the code-index plugin") {
		t.Errorf("mod only: %q", l)
	}
	// auto off
	patchConfig(t, e, map[string]any{"index": map[string]any{"auto": "off"}})
	if l := line(doctor()); !strings.Contains(l, "index.auto off: nothing refreshes") {
		t.Errorf("auto off: %q", l)
	}
	if out := doctor(); !strings.Contains(out, "auto-index run") {
		t.Errorf("no run line:\n%s", out)
	}
}

// With the plugin enabled (it starts the index runs itself) install-hooks refuses to
// add a second trigger; --force writes it anyway and doctor then warns about both.
// A plugin whose auto_index option is off is not a second trigger.
func TestInstallHooksRefusesWhenThePluginIsEnabled(t *testing.T) {
	e := setupOpts(t, "", "")
	mustOK(t, "index", e.root, "--quiet")
	settings := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json")
	on := `{"enabledPlugins":{"code-index@wammy-plugins":true}}` + "\n"
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(on), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errw := cli(t, "install-hooks", "--binary", "/b/code-index")
	if code == 0 || !strings.Contains(errw, "plugin is enabled") || !strings.Contains(errw, "--force") {
		t.Fatalf("want a refusal, got %d %q %q", code, out, errw)
	}
	if got := readFileT(t, settings); got != on {
		t.Fatalf("settings changed despite the refusal: %s", got)
	}
	// a dry run is refused too: it would print a plan that must not be applied
	if code, _, _ := cli(t, "install-hooks", "--binary", "/b/code-index", "--dry-run"); code == 0 {
		t.Error("--dry-run was not refused")
	}
	// doctor with the plugin only
	_, doc, _ := cli(t, "doctor")
	if !strings.Contains(doc, "provided by the code-index plugin") {
		t.Errorf("doctor, plugin only:\n%s", doc)
	}
	// uninstall is never refused
	mustOK(t, "install-hooks", "--uninstall")
	mustOK(t, "install-hooks", "--binary", "/b/code-index", "--force")
	if !strings.Contains(readFileT(t, settings), "index --hook --stdin-hook") {
		t.Fatal("--force did not write the hooks")
	}
	_, doc, _ = cli(t, "doctor")
	if !strings.Contains(doc, "BOTH") {
		t.Errorf("doctor did not warn about both:\n%s", doc)
	}
	// the plugin's own runs turned off: the hooks are the only trigger, no --force needed
	mustOK(t, "install-hooks", "--uninstall")
	off := `{"enabledPlugins":{"code-index@wammy-plugins":true},"pluginConfigs":{"code-index@wammy-plugins":{"options":{"auto_index":false}}}}` + "\n"
	os.WriteFile(settings, []byte(off), 0o644)
	mustOK(t, "install-hooks", "--binary", "/b/code-index")
}

// The plugin can be enabled in the project or local settings of the working directory.
func TestPluginDetectionReadsUserProjectAndLocalSettings(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "user.json")
	os.WriteFile(user, []byte(`{}`), 0o644)
	t.Chdir(dir)
	files := pluginSettingsFiles(user)
	if len(files) != 3 || files[0] != user || filepath.Base(files[1]) != "settings.json" || filepath.Base(files[2]) != "settings.local.json" {
		t.Fatalf("files: %v", files)
	}
	if on, _ := modAutoState(files...); on {
		t.Fatal("enabled with no settings")
	}
	os.MkdirAll(filepath.Join(dir, ".claude"), 0o755)
	os.WriteFile(files[2], []byte(`{"enabledPlugins":{"code-index@x":true}}`), 0o644)
	if on, auto := modAutoState(files...); !on || !auto {
		t.Fatalf("local settings not read: %v %v", on, auto)
	}
	os.WriteFile(files[1], []byte(`{"pluginConfigs":{"code-index@x":{"options":{"auto_index":false}}}}`), 0o644)
	if on, auto := modAutoState(files...); !on || auto {
		t.Fatalf("auto_index off in project settings not read: %v %v", on, auto)
	}
}

// An install under the old plugin name (code-index-search, v0.7.0) still counts as
// the plugin: install-hooks refuses, doctor sees it as the trigger and says it is the
// old name, with the two commands that move to the new one.
func TestLegacyPluginNameIsDetected(t *testing.T) {
	e := setupOpts(t, "", "")
	mustOK(t, "index", e.root, "--quiet")
	settings := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := `{"enabledPlugins":{"code-index-search@wammy-plugins":true}}` + "\n"
	if err := os.WriteFile(settings, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errw := cli(t, "install-hooks", "--binary", "/b/code-index")
	if code == 0 || !strings.Contains(errw, "plugin is enabled") {
		t.Fatalf("want a refusal for the legacy name, got %d %q", code, errw)
	}
	if got := readFileT(t, settings); got != legacy {
		t.Fatalf("settings changed despite the refusal: %s", got)
	}
	_, doc, _ := cli(t, "doctor")
	for _, w := range []string{
		"provided by the code-index plugin",
		"code-index-search@wammy-plugins is the old plugin name",
		"claude plugin uninstall code-index-search@wammy-plugins",
		"claude plugin install code-index@wammy-plugins",
	} {
		if !strings.Contains(doc, w) {
			t.Errorf("doctor lacks %q:\n%s", w, doc)
		}
	}
	// the new name alone: no legacy warning
	os.WriteFile(settings, []byte(`{"enabledPlugins":{"code-index@wammy-plugins":true}}`+"\n"), 0o644)
	_, doc, _ = cli(t, "doctor")
	if strings.Contains(doc, "old plugin name") {
		t.Errorf("doctor warns about the legacy name for the current one:\n%s", doc)
	}
}
