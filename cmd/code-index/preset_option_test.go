package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wamra/code-index/internal/config"
)

func writeSettings(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPluginPresetOptionFromSettingsFiles(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "settings.json")
	proj := filepath.Join(dir, "proj.json")
	if got := modPresetOption(user, proj); got != "" {
		t.Errorf("no files: %q", got)
	}
	writeSettings(t, user, `{"pluginConfigs":{"code-index":{"options":{"preset":"lite"}}}}`)
	if got := modPresetOption(user, proj); got != "lite" {
		t.Errorf("user: %q", got)
	}
	// a later file (project, local) wins over the user's
	writeSettings(t, proj, `{"pluginConfigs":{"code-index":{"options":{"preset":"full"}}}}`)
	if got := modPresetOption(user, proj); got != "full" {
		t.Errorf("project: %q", got)
	}
	// another plugin's option and a non-string value are ignored
	writeSettings(t, proj, `{"pluginConfigs":{"other":{"options":{"preset":"full"}},"code-index":{"options":{"preset":3}}}}`)
	if got := modPresetOption(user, proj); got != "lite" {
		t.Errorf("ignored: %q", got)
	}
	writeSettings(t, proj, `not json`)
	if got := modPresetOption(user, proj); got != "lite" {
		t.Errorf("broken file: %q", got)
	}
}

func TestPresetOptionRanksBelowEnvironmentAndConfigKey(t *testing.T) {
	e := setup(t, "")
	writeSettings(t, filepath.Join(claudeDir(), "settings.json"), `{"pluginConfigs":{"code-index":{"options":{"preset":"lite"}}}}`)
	t.Setenv("CODE_INDEX_PRESET", "")
	t.Setenv(config.PluginPresetEnv, "")
	show := func() string {
		var got struct {
			Preset string `json:"_preset"`
		}
		if err := json.Unmarshal([]byte(mustOK(t, "config")), &got); err != nil {
			t.Fatal(err)
		}
		return got.Preset
	}
	// manual terminal run: the saved plugin option
	if got := show(); got != "lite [plugin option]" {
		t.Errorf("saved option: %q", got)
	}
	// the variable Claude Code sets for hook processes beats the saved file
	t.Setenv(config.PluginPresetEnv, "full")
	if got := show(); got != "full [plugin option]" {
		t.Errorf("hook env: %q", got)
	}
	// a preset key in config.json beats both
	patchConfig(t, e, map[string]any{"preset": "standard"})
	if got := show(); got != "standard [config]" {
		t.Errorf("config key: %q", got)
	}
	// CODE_INDEX_PRESET beats everything
	t.Setenv("CODE_INDEX_PRESET", "custom")
	if got := show(); got != "custom [env CODE_INDEX_PRESET]" {
		t.Errorf("env: %q", got)
	}
}

func TestPluginTimeLimitOptionFromSettingsFiles(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "settings.json")
	proj := filepath.Join(dir, "proj.json")
	if got := modTimeLimitOption(user, proj); got != "" {
		t.Errorf("no files: %q", got)
	}
	writeSettings(t, user, `{"pluginConfigs":{"code-index":{"options":{"auto_time_limit_minutes":15}}}}`)
	if got := modTimeLimitOption(user, proj); got != "15" {
		t.Errorf("user: %q", got)
	}
	writeSettings(t, proj, `{"pluginConfigs":{"code-index":{"options":{"auto_time_limit_minutes":2.5}}}}`)
	if got := modTimeLimitOption(user, proj); got != "2.5" {
		t.Errorf("project wins: %q", got)
	}
	// another plugin's option and a non-number are ignored
	writeSettings(t, proj, `{"pluginConfigs":{"other":{"options":{"auto_time_limit_minutes":99}},"code-index":{"options":{"auto_time_limit_minutes":"x"}}}}`)
	if got := modTimeLimitOption(user, proj); got != "15" {
		t.Errorf("ignored: %q", got)
	}
}

func TestEnvWithPluginOptionsFallsBackToTheSavedTimeLimit(t *testing.T) {
	setup(t, "")
	writeSettings(t, filepath.Join(claudeDir(), "settings.json"), `{"pluginConfigs":{"code-index":{"options":{"auto_time_limit_minutes":20}}}}`)
	t.Setenv(config.PluginTimeLimitEnv, "")
	if got := envWithPluginOptions(config.PluginTimeLimitEnv); got != "20" {
		t.Errorf("saved option: %q", got)
	}
	t.Setenv(config.PluginTimeLimitEnv, "7")
	if got := envWithPluginOptions(config.PluginTimeLimitEnv); got != "7" {
		t.Errorf("the variable wins: %q", got)
	}
}
