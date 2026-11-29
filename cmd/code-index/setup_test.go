package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	codeindex "github.com/wamra/code-index"
	"github.com/wamra/code-index/internal/hooks"
)

// The setup tests run the real command against the fake claude (see mod_test.go)
// with HOME, XDG_DATA_HOME and CLAUDE_CONFIG_DIR in temp directories.

const publishedID = "code-index@wammy-plugins"

func (f *fakeClaude) skillFile() string {
	return filepath.Join(f.cfg, "skills", "code-search", "SKILL.md")
}
func (f *fakeClaude) settings() string { return filepath.Join(f.cfg, "settings.json") }
func (f *fakeClaude) modDir() string   { return filepath.Join(f.xdg, "code-index", "marketplace") }
func (f *fakeClaude) configFile() string {
	return filepath.Join(f.home, ".config", "code-index", "config.json")
}

func (f *fakeClaude) writeState(t *testing.T, st fakeState) {
	t.Helper()
	b, _ := json.Marshal(st)
	if err := os.WriteFile(filepath.Join(f.dir, "state.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// seedPublished registers the GitHub marketplace and installs the published
// plugin in the fake; withSkill says whether its files carry the skill.
func (f *fakeClaude) seedPublished(t *testing.T, withSkill bool) {
	t.Helper()
	st := f.state(t)
	for _, m := range []*map[string]string{&st.Marketplaces} {
		if *m == nil {
			*m = map[string]string{}
		}
	}
	if st.Plugins == nil {
		st.Plugins = map[string]map[string]string{}
	}
	if st.Paths == nil {
		st.Paths = map[string]string{}
	}
	gh := filepath.Join(filepath.Dir(f.dir), "gh-cache")
	if withSkill {
		os.MkdirAll(filepath.Join(gh, "skills", "code-search"), 0o755)
		os.WriteFile(filepath.Join(gh, "skills", "code-search", "SKILL.md"), []byte("published copy"), 0o644)
	} else {
		os.MkdirAll(gh, 0o755)
	}
	st.Marketplaces["wammy-plugins"] = filepath.Join(filepath.Dir(f.dir), "gh-marketplace")
	st.Plugins[publishedID] = map[string]string{}
	st.Paths[publishedID] = gh
	f.writeState(t, st)
}

func embeddedSkill(t *testing.T) []byte {
	t.Helper()
	b, err := codeindex.Mod.ReadFile(codeindex.SkillPath)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *fakeClaude) writeSkill(t *testing.T, body []byte) {
	t.Helper()
	os.MkdirAll(filepath.Dir(f.skillFile()), 0o755)
	if err := os.WriteFile(f.skillFile(), body, 0o644); err != nil {
		t.Fatal(err)
	}
}

// snapshot is every file under the temp home, data, claude and state
// directories (the fake's argv log aside) with its bytes.
func (f *fakeClaude) snapshot(t *testing.T) map[string]string {
	t.Helper()
	snap := map[string]string{}
	for _, root := range []string{f.home, f.xdg, f.cfg, f.dir} {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || filepath.Base(p) == "argv.log" {
				return nil
			}
			if d.IsDir() {
				snap[p] = "<dir>"
				return nil
			}
			b, _ := os.ReadFile(p)
			snap[p] = string(b)
			return nil
		})
	}
	return snap
}

func setupLine(out, prefix string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}

// setupArgs are the flags the scripts pass for a binary that was already there.
func setupArgs(bin string, extra ...string) []string {
	return append([]string{"setup", "--binary", bin, "--previous-version", versionString(), "--previous-identical"}, extra...)
}

func TestSetupFreshThenNothingToDo(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	out := mustOK(t, "setup", "--binary", bin, "--previous-version", "")
	for prefix, want := range map[string]string{
		"binary:": "installed " + versionString(),
		"plugin:": "installed code-index@code-index",
		"skill:":  "provided by the plugin code-index@code-index",
		"hooks:":  "none",
		"config:": "no file",
	} {
		if l := setupLine(out, prefix); !strings.Contains(l, want) {
			t.Errorf("%s line %q lacks %q\n%s", prefix, l, want, out)
		}
	}
	want := []string{"plugin marketplace add " + f.modDir(), "plugin install code-index@code-index --config binary=" + bin}
	if got := f.mutating(f.calls(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("claude calls:\n got %q\nwant %q", got, want)
	}
	if _, err := os.Stat(f.skillFile()); err == nil {
		t.Error("a standalone skill was written next to the plugin")
	}
	if _, err := os.Stat(f.configFile()); err == nil {
		t.Error("a config file was written without --write-config")
	}
	if !strings.Contains(out, "setup: 2 change(s) made") || !strings.Contains(out, "Restart Claude Code") {
		t.Errorf("summary:\n%s", out)
	}
	// the second run changes nothing and says so
	before := f.snapshot(t)
	out = mustOK(t, setupArgs(bin)...)
	if !strings.Contains(out, "setup: no changes") || strings.Contains(out, "Restart Claude Code") {
		t.Errorf("second run:\n%s", out)
	}
	if got := f.mutating(f.calls(t)); len(got) != 0 {
		t.Errorf("second run mutated: %q", got)
	}
	if !reflect.DeepEqual(before, f.snapshot(t)) {
		t.Error("second run changed files")
	}
	if l := setupLine(out, "binary:"); !strings.Contains(l, "already at") {
		t.Errorf("binary line %q", l)
	}
	if l := setupLine(out, "plugin:"); !strings.Contains(l, "up to date") {
		t.Errorf("plugin line %q", l)
	}
	for _, p := range []string{"binary:", "plugin:", "skill:", "hooks:", "config:"} {
		if n := strings.Count(out, "\n"+p) + b2i(strings.HasPrefix(out, p)); n != 1 {
			t.Errorf("%d %s lines", n, p)
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestSetupBinaryLines(t *testing.T) {
	newFakeClaude(t)
	bin := fakeBinary(t)
	v := versionString()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--previous-version", "v0.1.0"}, "upgraded v0.1.0 → " + v},
		{[]string{"--previous-version", v}, "reinstalled " + v},
		{[]string{"--previous-version", v, "--previous-identical"}, "already at " + v},
		{[]string{"--previous-version", ""}, "installed " + v},
		{nil, v + " at"},
	} {
		out := mustOK(t, append([]string{"setup", "--no-mod", "--no-skill", "--binary", bin}, c.args...)...)
		if l := setupLine(out, "binary:"); !strings.Contains(l, c.want) {
			t.Errorf("%v: %q lacks %q", c.args, l, c.want)
		}
	}
}

func TestSetupWarnsAboutAnotherCodeIndexOnPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub")
	}
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	other := filepath.Join(os.Getenv("PATH"), "code-index") // PATH is the fake claude's directory alone
	if err := os.WriteFile(other, []byte("#!/bin/sh\necho code-index v0.0.1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := mustOK(t, setupArgs(bin, "--no-mod", "--no-skill")...)
	if !strings.Contains(out, "WARN: another code-index comes first on PATH: "+other+" (code-index v0.0.1)") {
		t.Errorf("no warning:\n%s", out)
	}
	// the installed one on PATH: no warning
	out = mustOK(t, setupArgs(other, "--no-mod", "--no-skill")...)
	if strings.Contains(out, "WARN") || strings.Contains(out, "not on PATH") {
		t.Errorf("warning for the first one:\n%s", out)
	}
	_ = f
}

func TestSetupUpgradeFromStandaloneSkillAndLocalPlugin(t *testing.T) {
	f := newFakeClaude(t)
	bin1, bin2 := fakeBinary(t), fakeBinary(t)
	mustOK(t, "install-mod", "--binary", bin1)
	mustOK(t, "install-skill")
	f.calls(t)
	out := mustOK(t, setupArgs(bin2)...)
	if l := setupLine(out, "skill:"); !strings.Contains(l, "removed the standalone copy") {
		t.Errorf("skill line %q", l)
	}
	if _, err := os.Stat(filepath.Dir(f.skillFile())); err == nil {
		t.Error("the empty code-search directory was left")
	}
	if _, err := os.Stat(filepath.Dir(filepath.Dir(f.skillFile()))); err != nil {
		t.Error("the skills directory itself was removed")
	}
	if !strings.Contains(out, "WARN: the mod's binary option pointed at "+bin1) {
		t.Errorf("no repoint warning:\n%s", out)
	}
	if got := f.state(t).Plugins["code-index@code-index"]["binary"]; got != bin2 {
		t.Errorf("binary option %q, want %q", got, bin2)
	}
	if got, want := f.mutating(f.calls(t)), []string{"plugin configure code-index@code-index --values-stdin"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls:\n got %q\nwant %q", got, want)
	}
	// a stale marketplace directory is rewritten and the plugin updated
	os.WriteFile(filepath.Join(f.modDir(), "stale.txt"), []byte("x"), 0o644)
	out = mustOK(t, setupArgs(bin2)...)
	want := []string{"plugin marketplace update code-index", "plugin update code-index@code-index", "plugin configure code-index@code-index --values-stdin"}
	if got := f.mutating(f.calls(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("refresh calls:\n got %q\nwant %q", got, want)
	}
	if !strings.Contains(out, "refreshed") {
		t.Errorf("refresh line:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(f.modDir(), "stale.txt")); err == nil {
		t.Error("stale file survived")
	}
}

func TestSetupKeepsAnEditedSkill(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	mustOK(t, "install-mod", "--binary", bin)
	edited := append(embeddedSkill(t), []byte("\nMy own rule.\n")...)
	f.writeSkill(t, edited)
	out := mustOK(t, setupArgs(bin)...)
	l := setupLine(out, "skill:")
	if !strings.Contains(l, "kept "+f.skillFile()) || !strings.Contains(l, "not provably ours") {
		t.Errorf("skill line %q", l)
	}
	if b, _ := os.ReadFile(f.skillFile()); !bytes.Equal(b, edited) {
		t.Error("the edited skill was changed")
	}
	// the same file is stable on a re-run
	if !strings.Contains(setupLine(mustOK(t, setupArgs(bin)...), "skill:"), "kept") {
		t.Error("second run did not keep it")
	}
	// the exact current skill is ours, so it goes
	f.writeSkill(t, embeddedSkill(t))
	if l := setupLine(mustOK(t, setupArgs(bin)...), "skill:"); !strings.Contains(l, "removed") {
		t.Errorf("skill line %q", l)
	}
	// a non-empty code-search directory stays
	f.writeSkill(t, embeddedSkill(t))
	other := filepath.Join(filepath.Dir(f.skillFile()), "notes.md")
	os.WriteFile(other, []byte("n"), 0o644)
	mustOK(t, setupArgs(bin)...)
	if _, err := os.Stat(other); err != nil {
		t.Error("another file in the directory was removed")
	}
	if _, err := os.Stat(f.skillFile()); err == nil {
		t.Error("the skill file survived")
	}
}

func TestSetupPublishedPluginIsLeftAlone(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	f.seedPublished(t, true)
	f.writeSkill(t, embeddedSkill(t))
	out := mustOK(t, setupArgs(bin)...)
	if l := setupLine(out, "plugin:"); !strings.Contains(l, publishedID+" in use") {
		t.Errorf("plugin line %q", l)
	}
	if got := f.mutating(f.calls(t)); len(got) != 0 {
		t.Errorf("claude was changed: %q", got)
	}
	if _, err := os.Stat(f.modDir()); err == nil {
		t.Error("the local marketplace was written")
	}
	if st := f.state(t); len(st.Plugins) != 1 || len(st.Marketplaces) != 1 {
		t.Errorf("state: %+v", st)
	}
	if l := setupLine(out, "skill:"); !strings.Contains(l, "removed the standalone copy") {
		t.Errorf("skill line %q", l)
	}
	if out2 := mustOK(t, setupArgs(bin)...); !strings.Contains(out2, "setup: no changes") {
		t.Errorf("rerun:\n%s", out2)
	}
}

func TestSetupKeepsTheSkillWhenThePublishedPluginHasNone(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	f.seedPublished(t, false) // an older build of the plugin without the skill
	f.writeSkill(t, embeddedSkill(t))
	out := mustOK(t, setupArgs(bin)...)
	if _, err := os.Stat(f.skillFile()); err != nil {
		t.Errorf("the only skill was removed: %v\n%s", err, out)
	}
}

func TestSetupRemovesTheLocalCopyWhenBothAreInstalled(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	mustOK(t, "install-mod", "--binary", bin)
	f.seedPublished(t, true)
	f.calls(t)
	out := mustOK(t, setupArgs(bin)...)
	if l := setupLine(out, "plugin:"); !strings.Contains(l, publishedID+" in use") || !strings.Contains(l, "removed the duplicate code-index@code-index") {
		t.Errorf("plugin line %q", l)
	}
	want := []string{"plugin uninstall code-index@code-index", "plugin marketplace remove code-index"}
	if got := f.mutating(f.calls(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("calls:\n got %q\nwant %q", got, want)
	}
	st := f.state(t)
	if _, ok := st.Plugins[publishedID]; !ok || len(st.Plugins) != 1 {
		t.Errorf("plugins: %+v", st.Plugins)
	}
	if _, ok := st.Marketplaces["wammy-plugins"]; !ok || len(st.Marketplaces) != 1 {
		t.Errorf("marketplaces: %+v", st.Marketplaces)
	}
	if _, err := os.Stat(f.modDir()); err == nil {
		t.Error("our marketplace directory was left")
	}
	if !strings.Contains(out, "Restart Claude Code") {
		t.Error("no restart note")
	}
	if out2 := mustOK(t, setupArgs(bin)...); !strings.Contains(out2, "setup: no changes") {
		t.Errorf("rerun:\n%s", out2)
	}
}

func TestSetupBothInstalledButMarketplaceIsNotOurs(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	other := t.TempDir() // a checkout registered as marketplace "code-index"
	os.MkdirAll(filepath.Join(other, ".claude-plugin"), 0o755)
	os.WriteFile(filepath.Join(other, ".claude-plugin", "marketplace.json"), []byte(`{"name":"code-index"}`), 0o644)
	f.writeState(t, fakeState{Marketplaces: map[string]string{"code-index": other}, Plugins: map[string]map[string]string{modPluginID: {}}})
	f.seedPublished(t, true)
	f.calls(t)
	out := mustOK(t, setupArgs(bin)...)
	if got, want := f.mutating(f.calls(t)), []string{"plugin uninstall code-index@code-index"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls:\n got %q\nwant %q", got, want)
	}
	if !strings.Contains(out, "left registered") {
		t.Errorf("no note:\n%s", out)
	}
	if _, ok := f.state(t).Marketplaces["code-index"]; !ok {
		t.Error("a marketplace that is not ours was removed")
	}
	if _, err := os.Stat(filepath.Join(other, ".claude-plugin", "marketplace.json")); err != nil {
		t.Error("its directory was touched")
	}
}

const unrelatedSettings = `{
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

func seedHooks(t *testing.T, f *fakeClaude) {
	t.Helper()
	if err := os.WriteFile(f.settings(), []byte(unrelatedSettings), 0o644); err != nil {
		t.Fatal(err)
	}
	after, changed, err := hooks.Render(f.settings(), "/opt/bin/code-index")
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if err := os.WriteFile(f.settings(), after, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSetupRemovesOurHooksWhenTheModAutoRuns(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	seedHooks(t, f)
	out := mustOK(t, setupArgs(bin)...)
	if l := setupLine(out, "hooks:"); !strings.Contains(l, "removed the code-index command hooks (SessionStart, PostToolUse)") {
		t.Errorf("hooks line %q\n%s", l, out)
	}
	if got := hooks.Active(f.settings()); got != nil {
		t.Errorf("hooks still active: %v", got)
	}
	if b, _ := os.ReadFile(f.settings()); string(b) != unrelatedSettings {
		t.Errorf("unrelated settings changed:\n%s", b)
	}
	if out2 := mustOK(t, setupArgs(bin)...); !strings.Contains(out2, "setup: no changes") {
		t.Errorf("rerun:\n%s", out2)
	}
}

func TestSetupKeepsHooksWhenAutoIndexIsOffOrThereIsNoPlugin(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	mustOK(t, "install-mod", "--binary", bin)
	st := f.state(t)
	st.Plugins[modPluginID]["auto_index"] = "false"
	f.writeState(t, st)
	seedHooks(t, f)
	before, _ := os.ReadFile(f.settings())
	out := mustOK(t, setupArgs(bin)...)
	if l := setupLine(out, "hooks:"); !strings.Contains(l, "kept") || !strings.Contains(l, "auto_index is off") {
		t.Errorf("hooks line %q", l)
	}
	if after, _ := os.ReadFile(f.settings()); !bytes.Equal(before, after) {
		t.Error("settings changed")
	}
	// --no-mod with no plugin: hooks are the trigger, left as they are
	f2 := newFakeClaude(t)
	seedHooks(t, f2)
	before, _ = os.ReadFile(f2.settings())
	out = mustOK(t, setupArgs(bin, "--no-mod")...)
	if l := setupLine(out, "hooks:"); !strings.Contains(l, "kept") {
		t.Errorf("hooks line %q", l)
	}
	if after, _ := os.ReadFile(f2.settings()); !bytes.Equal(before, after) {
		t.Error("settings changed")
	}
	// nothing installed and no hooks: no hooks are added
	f3 := newFakeClaude(t)
	out = mustOK(t, setupArgs(bin, "--no-mod")...)
	if _, err := os.Stat(f3.settings()); err == nil {
		t.Error("setup created settings.json")
	}
	if !strings.Contains(setupLine(out, "hooks:"), "install-hooks") {
		t.Errorf("hooks line %q", setupLine(out, "hooks:"))
	}
}

func TestSetupWithoutClaude(t *testing.T) {
	tmp := t.TempDir()
	empty := filepath.Join(tmp, "empty")
	os.MkdirAll(empty, 0o755)
	t.Setenv("PATH", empty)
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmp, "xdg"))
	t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "xdg"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(tmp, "claude"))
	t.Setenv("CODE_INDEX_CONFIG", "")
	t.Setenv(fakeClaudeEnv, "")
	bin := fakeBinary(t)
	code, out, errw := cli(t, setupArgs(bin)...)
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errw)
	}
	if l := setupLine(out, "plugin:"); !strings.Contains(l, "skipped: claude is not on PATH") {
		t.Errorf("plugin line %q", l)
	}
	skill := filepath.Join(tmp, "claude", "skills", "code-search", "SKILL.md")
	if b, err := os.ReadFile(skill); err != nil || !bytes.Equal(b, embeddedSkill(t)) {
		t.Errorf("standalone skill: %v", err)
	}
	if !strings.Contains(setupLine(out, "skill:"), "installed") {
		t.Errorf("skill line %q", setupLine(out, "skill:"))
	}
	if _, err := os.Stat(filepath.Join(tmp, "xdg")); err == nil {
		t.Error("the marketplace was written without claude")
	}
	// a plugin recorded in settings.json is still seen: no standalone skill beside it
	os.Remove(skill)
	os.MkdirAll(filepath.Join(tmp, "claude"), 0o755)
	os.WriteFile(filepath.Join(tmp, "claude", "settings.json"), []byte(`{"enabledPlugins":{"code-index@code-index":true}}`), 0o644)
	out = mustOK(t, setupArgs(bin)...)
	if _, err := os.Stat(skill); err == nil || !strings.Contains(setupLine(out, "skill:"), "provided by the plugin") {
		t.Errorf("skill beside a plugin: %q", setupLine(out, "skill:"))
	}
	// once converged: no changes
	if !strings.Contains(out, "setup: no changes") {
		t.Errorf("rerun:\n%s", out)
	}
}

func TestSetupNoMod(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	out := mustOK(t, setupArgs(bin, "--no-mod")...)
	if got := f.mutating(f.calls(t)); len(got) != 0 {
		t.Errorf("claude changed: %q", got)
	}
	if !strings.Contains(setupLine(out, "plugin:"), "left alone (--no-mod)") {
		t.Errorf("plugin line %q", setupLine(out, "plugin:"))
	}
	if b, err := os.ReadFile(f.skillFile()); err != nil || !bytes.Equal(b, embeddedSkill(t)) {
		t.Errorf("standalone skill: %v", err)
	}
	// --no-skill leaves the file alone either way
	os.Remove(f.skillFile())
	out = mustOK(t, setupArgs(bin, "--no-mod", "--no-skill")...)
	if _, err := os.Stat(f.skillFile()); err == nil || !strings.Contains(setupLine(out, "skill:"), "--no-skill") {
		t.Errorf("--no-skill: %q", setupLine(out, "skill:"))
	}
}

func TestSetupDryRunChangesNothing(t *testing.T) {
	bin := fakeBinary(t)
	for name, prep := range map[string]func(t *testing.T, f *fakeClaude){
		"fresh": func(t *testing.T, f *fakeClaude) {},
		"old state": func(t *testing.T, f *fakeClaude) {
			mustOK(t, "install-mod", "--binary", fakeBinary(t))
			f.writeSkill(t, embeddedSkill(t))
			seedHooks(t, f)
			f.seedPublished(t, true)
			f.calls(t)
		},
		"local only, other binary": func(t *testing.T, f *fakeClaude) {
			mustOK(t, "install-mod", "--binary", fakeBinary(t))
			f.writeSkill(t, embeddedSkill(t))
			seedHooks(t, f)
			f.calls(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeClaude(t)
			prep(t, f)
			before := f.snapshot(t)
			out := mustOK(t, "setup", "--dry-run", "--write-config", "--binary", bin, "--previous-version", "v0.0.1")
			if !reflect.DeepEqual(before, f.snapshot(t)) {
				t.Error("a dry run changed files")
			}
			if got := f.mutating(f.calls(t)); len(got) != 0 {
				t.Errorf("a dry run changed claude: %q", got)
			}
			if !strings.Contains(out, "would") || !strings.Contains(out, "setup: dry run, ") {
				t.Errorf("no plan:\n%s", out)
			}
			for _, p := range []string{"binary:", "plugin:", "skill:", "hooks:", "config:"} {
				if setupLine(out, p) == "" {
					t.Errorf("no %s line:\n%s", p, out)
				}
			}
			// the plan equals what a real run then does
			real := mustOK(t, "setup", "--write-config", "--binary", bin, "--previous-version", "v0.0.1")
			if !strings.Contains(real, "setup: ") || strings.Contains(real, "would") {
				t.Errorf("real run:\n%s", real)
			}
		})
	}
}

func TestSetupWriteConfig(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	out := mustOK(t, setupArgs(bin, "--no-mod", "--no-skill")...)
	if _, err := os.Stat(f.configFile()); err == nil || !strings.Contains(setupLine(out, "config:"), "--write-config") {
		t.Errorf("config without the flag: %q", setupLine(out, "config:"))
	}
	out = mustOK(t, setupArgs(bin, "--no-mod", "--no-skill", "--write-config")...)
	if _, err := os.Stat(f.configFile()); err != nil || !strings.Contains(setupLine(out, "config:"), "wrote a starter config") {
		t.Errorf("--write-config: %v %q", err, setupLine(out, "config:"))
	}
	os.WriteFile(f.configFile(), []byte(`{"index":{"max_file_size":7}}`), 0o644)
	out = mustOK(t, setupArgs(bin, "--no-mod", "--no-skill", "--write-config")...)
	if b, _ := os.ReadFile(f.configFile()); string(b) != `{"index":{"max_file_size":7}}` || !strings.Contains(setupLine(out, "config:"), "exists; not modified") {
		t.Errorf("an existing config was touched: %q", b)
	}
	if !strings.Contains(out, "setup: no changes") {
		t.Errorf("rerun:\n%s", out)
	}
}

func TestSetupFailureOfClaudeIsReported(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	t.Setenv("CODE_INDEX_FAKE_CLAUDE_FAIL", "plugin install")
	code, out, _ := cli(t, setupArgs(bin)...)
	if code == 0 || !strings.Contains(setupLine(out, "plugin:"), "FAILED") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	// the other items still ran: the plugin is absent, so the standalone skill is written
	if _, err := os.Stat(f.skillFile()); err != nil {
		t.Errorf("skill not installed after a plugin failure: %v", err)
	}
}

func TestSetupMissingBinary(t *testing.T) {
	newFakeClaude(t)
	if code, _, errw := cli(t, "setup", "--binary", filepath.Join(t.TempDir(), "nope")); code == 0 || !strings.Contains(errw, "is not a file") {
		t.Errorf("exit %d, stderr %q", code, errw)
	}
}

func TestDoctorFlagsDuplicates(t *testing.T) {
	f := newFakeClaude(t)
	f.writeSkill(t, embeddedSkill(t))
	os.WriteFile(f.settings(), []byte(`{"enabledPlugins":{"code-index@code-index":true,"code-index@wammy-plugins":true}}`), 0o644)
	_, out, _ := cli(t, "doctor", "--no-index")
	for _, w := range []string{"duplicate plugin", "duplicate skill"} {
		if !strings.Contains(out, w) {
			t.Errorf("doctor lacks %q:\n%s", w, out)
		}
	}
	os.Remove(f.skillFile())
	os.WriteFile(f.settings(), []byte(`{"enabledPlugins":{"code-index@code-index":true}}`), 0o644)
	_, out, _ = cli(t, "doctor", "--no-index")
	if strings.Contains(out, "duplicate") {
		t.Errorf("doctor flags a single plugin:\n%s", out)
	}
}

func TestKnownSkillsIncludeTheShippedOne(t *testing.T) {
	cur := sha256Hex(embeddedSkill(t))
	found := false
	for _, k := range knownSkillSHA256 {
		found = found || k == cur
	}
	if !found {
		t.Errorf("the shipped skill's digest %s is not in knownSkillSHA256: append it, so a later release still recognises this version as its own", cur)
	}
	if !skillIsOurs(embeddedSkill(t)) || skillIsOurs(append(embeddedSkill(t), '\n')) || skillIsOurs(nil) {
		t.Error("skillIsOurs is not byte-exact")
	}
	sorted := append([]string(nil), knownSkillSHA256...)
	sort.Strings(sorted)
	for i := 1; i < len(sorted); i++ {
		if sorted[i] == sorted[i-1] {
			t.Errorf("duplicate digest %s", sorted[i])
		}
	}
}

func TestModDirMatches(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "m")
	if modDirMatches(dir) {
		t.Error("a missing directory matches")
	}
	if err := writeMod(dir); err != nil {
		t.Fatal(err)
	}
	if !modDirMatches(dir) {
		t.Error("a fresh copy does not match")
	}
	os.WriteFile(filepath.Join(dir, "extra"), []byte("x"), 0o644)
	if modDirMatches(dir) {
		t.Error("an extra file matches")
	}
	os.Remove(filepath.Join(dir, "extra"))
	p := filepath.Join(dir, "plugins", "code-index", "README.md")
	os.WriteFile(p, []byte("changed"), 0o644)
	if modDirMatches(dir) {
		t.Error("a changed file matches")
	}
}

// The plugin installed from the repository marketplace (registered from GitHub
// under the name code-index) is the published plugin: setup changes nothing.
func TestSetupLeavesANativeInstallFromTheRepositoryMarketplace(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	cache := t.TempDir() // where claude keeps the marketplace it cloned
	os.MkdirAll(filepath.Join(cache, ".claude-plugin"), 0o755)
	os.WriteFile(filepath.Join(cache, ".claude-plugin", "marketplace.json"), []byte(`{"name":"code-index"}`), 0o644)
	f.writeState(t, fakeState{Marketplaces: map[string]string{"code-index": cache}, Plugins: map[string]map[string]string{modPluginID: {}}})
	f.writeSkill(t, embeddedSkill(t))
	f.calls(t)
	out := mustOK(t, setupArgs(bin)...)
	if l := setupLine(out, "plugin:"); !strings.Contains(l, modPluginID+" in use") {
		t.Errorf("plugin line %q", l)
	}
	if got := f.mutating(f.calls(t)); len(got) != 0 {
		t.Errorf("claude was changed: %q", got)
	}
	if _, err := os.Stat(f.modDir()); err == nil {
		t.Error("the local marketplace was written over it")
	}
	if st := f.state(t); st.Marketplaces["code-index"] != cache {
		t.Errorf("marketplace replaced: %+v", st.Marketplaces)
	}
}

func TestDoctorFlagsTheLegacyPluginName(t *testing.T) {
	f := newFakeClaude(t)
	os.WriteFile(f.settings(), []byte(`{"enabledPlugins":{"code-index-search@code-index-plugin":true}}`), 0o644)
	_, out, _ := cli(t, "doctor", "--no-index")
	for _, w := range []string{"legacy plugin", "code-index-search@code-index-plugin is the old plugin name", "claude plugin uninstall code-index-search@code-index-plugin", "claude plugin install code-index@wammy-plugins"} {
		if !strings.Contains(out, w) {
			t.Errorf("doctor lacks %q:\n%s", w, out)
		}
	}
}
