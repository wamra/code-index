package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/hooks"
)

const modPluginName = "code-index"

// isModPluginKey reports whether an enabledPlugins or pluginConfigs key is the
// plugin under its current name or the legacy one (code-index-search).
func isModPluginKey(k string) bool { return k == modPluginName || hooks.IsPluginKey(k) }

// pluginSettingsFiles lists the settings files that can enable a plugin: the
// given user settings.json plus the project and local settings of the working
// directory.
func pluginSettingsFiles(user string) []string {
	files := []string{user}
	if wd, err := os.Getwd(); err == nil {
		files = append(files, filepath.Join(wd, ".claude", "settings.json"), filepath.Join(wd, ".claude", "settings.local.json"))
	}
	return files
}

// modAutoState reads Claude Code settings files (user, project, local) and says
// whether the code-index plugin is enabled in any of them and whether its
// automatic runs are on (userConfig auto_index, default true; off when any file
// turns it off). It reads only.
func modAutoState(paths ...string) (enabled, auto bool) {
	auto = true
	for _, p := range paths {
		on, a := modAutoStateFile(p)
		enabled = enabled || on
		auto = auto && a
	}
	return enabled, enabled && auto
}

// modAutoStateFile is modAutoState for one file; auto is false only when the
// file turns the option off.
func modAutoStateFile(path string) (enabled, auto bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, true
	}
	var s struct {
		EnabledPlugins map[string]bool `json:"enabledPlugins"`
		PluginConfigs  map[string]struct {
			Options map[string]any `json:"options"`
		} `json:"pluginConfigs"`
	}
	if json.Unmarshal(b, &s) != nil {
		return false, true
	}
	for k, on := range s.EnabledPlugins {
		if on && isModPluginKey(k) {
			enabled = true
		}
	}
	auto = true
	for k, c := range s.PluginConfigs {
		if isModPluginKey(k) {
			if v, ok := c.Options["auto_index"].(bool); ok && !v {
				auto = false
			}
		}
	}
	return enabled, auto
}

// modPresetOption is the capacity preset the user saved as the plugin option
// "preset" in Claude Code's settings files (user, project, local; a later file
// wins), or "" when none sets one. It reads only. Terminal runs have no
// CLAUDE_PLUGIN_OPTION_PRESET, so envWithPluginOptions falls back to this.
func modPresetOption(paths ...string) string {
	v, _ := modPluginOption[string]("preset", paths...)
	return v
}

// modTimeLimitOption is the plugin option "auto_time_limit_minutes" saved in
// the same settings files, as text ("10", "2.5"), or "" when none sets a number.
func modTimeLimitOption(paths ...string) string {
	if f, ok := modPluginOption[float64]("auto_time_limit_minutes", paths...); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return ""
}

// modWarmupOption is the plugin option "model_warmup" saved in the same settings
// files, or "" when none sets one.
func modWarmupOption(paths ...string) string {
	v, _ := modPluginOption[string]("model_warmup", paths...)
	return v
}

// modWarmupTimeoutOption is the plugin option "model_warmup_timeout_seconds" saved
// in the same settings files, as text, or "" when none sets a number.
func modWarmupTimeoutOption(paths ...string) string {
	if f, ok := modPluginOption[float64]("model_warmup_timeout_seconds", paths...); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return ""
}

// modPluginOption is the value of one plugin option in the settings files at
// paths (a later file wins) that has type T, and whether any does; an option of
// another type is skipped. A string option must not be empty.
func modPluginOption[T any](name string, paths ...string) (found T, ok bool) {
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var s struct {
			PluginConfigs map[string]struct {
				Options map[string]any `json:"options"`
			} `json:"pluginConfigs"`
		}
		if json.Unmarshal(b, &s) != nil {
			continue
		}
		for k, c := range s.PluginConfigs {
			if v, isT := c.Options[name].(T); isT && isModPluginKey(k) && any(v) != any("") {
				found, ok = v, true
			}
		}
	}
	return found, ok
}

// envWithPluginOptions is os.Getenv plus the plugin option that has no
// variable in a terminal: CLAUDE_PLUGIN_OPTION_PRESET and
// CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES, CLAUDE_PLUGIN_OPTION_MODEL_WARMUP and
// CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS fall back to the saved options. The variable Claude Code sets for hook processes wins when it exists.
func envWithPluginOptions(key string) string {
	v := os.Getenv(key)
	if v == "" && key == config.PluginPresetEnv {
		return modPresetOption(pluginSettingsFiles(filepath.Join(claudeDir(), "settings.json"))...)
	}
	if v == "" && key == config.PluginTimeLimitEnv {
		return modTimeLimitOption(pluginSettingsFiles(filepath.Join(claudeDir(), "settings.json"))...)
	}
	if v == "" && key == config.PluginWarmupEnv {
		return modWarmupOption(pluginSettingsFiles(filepath.Join(claudeDir(), "settings.json"))...)
	}
	if v == "" && key == config.PluginWarmupTimeoutEnv {
		return modWarmupTimeoutOption(pluginSettingsFiles(filepath.Join(claudeDir(), "settings.json"))...)
	}
	return v
}

// enabledModPlugins lists the enabled code-index plugin ids (current and legacy name) in the Claude
// Code settings.json at path, sorted.
func enabledModPlugins(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var s struct {
		EnabledPlugins map[string]bool `json:"enabledPlugins"`
	}
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	var ids []string
	for k, on := range s.EnabledPlugins {
		if on && hooks.IsPluginKey(k) {
			ids = append(ids, k)
		}
	}
	sort.Strings(ids)
	return ids
}

// oldInstallChecks is the read-only safety net for installs that older versions
// made outside the plugin lifecycle: the plugin under the old name or as a local
// copy, the standalone skill, and command hooks in settings.json. It only reads and
// prints the commands to move to the plugin; doctor never writes to the Claude
// settings folder.
func oldInstallChecks(settings string, add func(level, name, format string, a ...any)) {
	ids := enabledModPlugins(settings)
	for _, id := range ids {
		if hooks.IsOldPluginKey(id) {
			add("WARN", "old plugin", "%s", hooks.LegacyPluginMessage(id))
		}
	}
	if len(ids) > 1 {
		add("WARN", "duplicate plugin", "%s are all enabled: every tool is registered twice and each edit starts two automatic runs; keep one (%s)", strings.Join(ids, ", "), hooks.PluginID)
	}
	skill := filepath.Join(claudeDir(), "skills", "code-search", "SKILL.md")
	if _, err := os.Stat(skill); err == nil && len(ids) > 0 {
		add("WARN", "duplicate skill", "%s exists and the plugin %s carries the same skill, so code-search is listed twice; delete the file by hand", skill, ids[0])
	}
	if events := hooks.Active(settings); len(events) > 0 {
		add("WARN", "old hooks", "%s", hooks.HooksMessage(settings, events))
	}
}

// claudeDir is Claude Code's settings folder: $CLAUDE_CONFIG_DIR, else ~/.claude.
func claudeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".claude")
}

// autoChecks reports how the index keeps itself current: index.auto, which of
// the plugin or old command hooks trigger it, and (with dbPath) the last automatic run.
func autoChecks(cfg config.Config, dbPath string, add func(level, name, format string, a ...any)) {
	settings := filepath.Join(claudeDir(), "settings.json")
	oldInstallChecks(settings, add)
	events := hooks.Active(settings)
	modOn, modAuto := modAutoState(pluginSettingsFiles(settings)...)
	x := cfg.Index
	spend := ""
	if *x.AutoEmbed {
		spend += ", embeds"
	}
	if *x.AutoSummarize {
		spend += ", summarizes"
	}
	if !*x.AutoCreate {
		spend += ", does not create a missing index (index.auto_create is false)"
	}
	mode := "index.auto " + x.Auto + spend
	switch {
	case x.Auto == config.AutoOff:
		add("ok", "auto-index", "%s: nothing refreshes the index by itself (only a manual `code-index index`)", mode)
	case len(events) > 0 && modAuto:
		add("WARN", "auto-index", "%s; BOTH the plugin's automatic runs and old command hooks (%s in %s) are active: harmless (lock and debounce) but wasteful; delete the hook entries by hand", mode, strings.Join(events, ", "), settings)
	case len(events) > 0:
		add("ok", "auto-index", "%s; triggered by old command hooks (%s in %s)", mode, strings.Join(events, ", "), settings)
	case modAuto:
		add("ok", "auto-index", "%s; provided by the %s plugin (its option auto_index is on)", mode, modPluginName)
	case modOn:
		add("WARN", "auto-index", "%s; the %s plugin is installed but its option auto_index is off: nothing triggers the runs", mode, modPluginName)
	default:
		add("WARN", "auto-index", "%s, but nothing triggers it: install the plugin with `claude plugin marketplace add wamra/wammy-plugins` and `claude plugin install %s`", mode, hooks.PluginID)
	}
	if dbPath == "" {
		return
	}
	if st, ok := readAutoState(dbPath); ok {
		last := time.UnixMilli(max(st.StartedMS, st.FinishedMS))
		add("ok", "auto-index run", "last automatic run %s ago: %s; %s", time.Since(last).Round(time.Second), st.Outcome, st.Summary)
	} else {
		add("ok", "auto-index run", "no automatic run recorded yet")
	}
}
