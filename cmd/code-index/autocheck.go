package main

import (
	"encoding/json"
	"os"
	"path/filepath"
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

// autoChecks reports how the index keeps itself current: index.auto, which of
// the mod and install-hooks triggers it, and (with dbPath) the last automatic run.
func autoChecks(cfg config.Config, dbPath string, add func(level, name, format string, a ...any)) {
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
	mode := "index.auto " + x.Auto + spend
	switch {
	case x.Auto == config.AutoOff:
		add("ok", "auto-index", "%s: nothing refreshes the index by itself (only a manual `code-index index`)", mode)
	case len(events) > 0 && modAuto:
		add("WARN", "auto-index", "%s; BOTH the mod's automatic runs and install-hooks (%s in %s) are active: harmless (lock and debounce) but wasteful; run `code-index install-hooks --uninstall` or set the mod option auto_index to false", mode, strings.Join(events, ", "), settings)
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
