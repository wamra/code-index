package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func oldInstallDoctor(t *testing.T, settings string) (string, string) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	cfg := filepath.Join(tmp, "claude")
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if settings != "" {
		if err := os.WriteFile(filepath.Join(cfg, "settings.json"), []byte(settings), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := listTree(t, tmp)
	_, out, _ := cli(t, "doctor", "--no-index")
	if after := listTree(t, filepath.Join(tmp, "claude")); after != filterTree(before, "claude") {
		t.Errorf("doctor wrote under the Claude settings folder:\nbefore %s\nafter  %s", filterTree(before, "claude"), after)
	}
	return out, cfg
}

func listTree(t *testing.T, root string) string {
	t.Helper()
	var names []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			info, _ := d.Info()
			names = append(names, rel+":"+info.ModTime().String()+":"+fmt.Sprint(info.Size()))
		}
		return nil
	})
	sort.Strings(names)
	return strings.Join(names, "|")
}

// filterTree keeps the entries of a listing of the home that sit under sub, with sub stripped.
func filterTree(listing, sub string) string {
	var out []string
	for _, e := range strings.Split(listing, "|") {
		if strings.HasPrefix(e, sub+string(filepath.Separator)) {
			out = append(out, strings.TrimPrefix(e, sub+string(filepath.Separator)))
		}
	}
	return strings.Join(out, "|")
}

func TestDoctorMovesOldInstallsToThePlugin(t *testing.T) {
	cases := []struct {
		name, settings string
		want           []string
	}{
		{"legacy name", `{"enabledPlugins":{"code-index-search@wammy-plugins":true}}`, []string{
			"code-index-search@wammy-plugins is the old plugin name",
			"claude plugin uninstall code-index-search@wammy-plugins",
			"claude plugin install code-index@wammy-plugins"}},
		{"old local copy", `{"enabledPlugins":{"code-index@code-index":true}}`, []string{
			"old local copy", "claude plugin uninstall code-index@code-index", "claude plugin install code-index@wammy-plugins"}},
		{"command hooks", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"/b/code-index index --hook --stdin-hook"}]}]}}`, []string{
			"old code-index command hooks", "delete those entries by hand", "claude plugin install code-index@wammy-plugins"}},
	}
	for _, c := range cases {
		out, _ := oldInstallDoctor(t, c.settings)
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: doctor lacks %q:\n%s", c.name, w, out)
			}
		}
	}
	out, _ := oldInstallDoctor(t, `{"enabledPlugins":{"code-index@wammy-plugins":true}}`)
	for _, w := range []string{"old plugin", "old hooks", "duplicate"} {
		if strings.Contains(out, w) {
			t.Errorf("doctor warns %q about the current plugin:\n%s", w, out)
		}
	}
	if !strings.Contains(out, "provided by the code-index plugin") {
		t.Errorf("plugin not seen as the trigger:\n%s", out)
	}
}

func TestDoctorFlagsTwoPluginCopiesAndTheStandaloneSkill(t *testing.T) {
	out, cfg := oldInstallDoctor(t, `{"enabledPlugins":{"code-index@code-index":true,"code-index@wammy-plugins":true}}`)
	if !strings.Contains(out, "duplicate plugin") {
		t.Errorf("no duplicate plugin warning:\n%s", out)
	}
	skill := filepath.Join(cfg, "skills", "code-search", "SKILL.md")
	os.MkdirAll(filepath.Dir(skill), 0o755)
	os.WriteFile(skill, []byte("x"), 0o644)
	_, doc, _ := cli(t, "doctor", "--no-index")
	if !strings.Contains(doc, "duplicate skill") || !strings.Contains(doc, "delete the file by hand") {
		t.Errorf("no duplicate skill warning:\n%s", doc)
	}
}
