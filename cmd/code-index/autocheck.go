package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/hooks"
)

const modPluginName = "code-index-search"

// modAutoState reads the Claude Code settings.json at path and says whether
// the code-index mod is enabled there and whether its automatic runs are on
// (userConfig auto_index, default true). It reads only.
func modAutoState(path string) (enabled, auto bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	var s struct {
		EnabledPlugins map[string]bool `json:"enabledPlugins"`
		PluginConfigs  map[string]struct {
			Options map[string]any `json:"options"`
		} `json:"pluginConfigs"`
	}
	if json.Unmarshal(b, &s) != nil {
		return false, false
	}
	for k, on := range s.EnabledPlugins {
		if on && (k == modPluginName || strings.HasPrefix(k, modPluginName+"@")) {
			enabled = true
		}
	}
	auto = true
	for k, c := range s.PluginConfigs {
		if k == modPluginName || strings.HasPrefix(k, modPluginName+"@") {
			if v, ok := c.Options["auto_index"].(bool); ok && !v {
				auto = false
			}
		}
	}
	return enabled, enabled && auto
}

// enabledModPlugins lists the enabled code-index-search plugin ids in the Claude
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
		if on && strings.HasPrefix(k, modPluginName+"@") {
			ids = append(ids, k)
		}
	}
	sort.Strings(ids)
	return ids
}

// duplicateChecks flags a code-index install that sets itself up twice: two
// copies of the plugin, or the plugin next to the standalone skill. (The
// command hooks next to the plugin are flagged by autoChecks.) `code-index
// setup` converges all of them.
func duplicateChecks(add func(level, name, format string, a ...any)) {
	ids := enabledModPlugins(filepath.Join(claudeDir(), "settings.json"))
	if len(ids) > 1 {
		add("WARN", "duplicate plugin", "%s are all enabled: every tool is registered twice and each edit starts two automatic runs; run `code-index setup` (it keeps %s and removes the local copy)", strings.Join(ids, ", "), publishedPluginID)
	}
	skill := filepath.Join(skillsDir(""), "code-search", "SKILL.md")
	if _, err := os.Stat(skill); err == nil && len(ids) > 0 {
		add("WARN", "duplicate skill", "%s exists and the plugin %s carries the same skill, so code-search is listed twice; run `code-index setup` (it removes the file when it is an unedited copy) or delete it", skill, ids[0])
	}
}

// autoChecks reports how the index keeps itself current: index.auto, which of
// the mod and install-hooks triggers it, and (with dbPath) the last automatic run.
func autoChecks(cfg config.Config, dbPath string, add func(level, name, format string, a ...any)) {
	duplicateChecks(add)
	settings := filepath.Join(claudeDir(), "settings.json")
	events := hooks.Active(settings)
	modOn, modAuto := modAutoState(settings)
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
		add("WARN", "auto-index", "%s; BOTH the mod's automatic runs and install-hooks (%s in %s) are active: harmless (lock and debounce) but wasteful; run `code-index setup` (removes the hooks), or set the mod option auto_index to false", mode, strings.Join(events, ", "), settings)
	case len(events) > 0:
		add("ok", "auto-index", "%s; triggered by install-hooks (%s in %s)", mode, strings.Join(events, ", "), settings)
	case modAuto:
		add("ok", "auto-index", "%s; triggered by the %s mod (option auto_index is on)", mode, modPluginName)
	case modOn:
		add("WARN", "auto-index", "%s; the %s mod is installed but its option auto_index is off, and install-hooks is not installed: nothing triggers the runs", mode, modPluginName)
	default:
		add("WARN", "auto-index", "%s, but nothing triggers it: install the mod (`code-index install-mod`) or run `code-index install-hooks` (settings: %s)", mode, settings)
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
