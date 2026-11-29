// Package hooks reads Claude Code settings.json files, read-only, to find what
// an older code-index install left behind: command hooks that run `index
// --hook --stdin-hook`, and plugin ids under an old name or an old local copy.
// Nothing here writes: the plugin is installed and removed only through
// `claude plugin install` and `claude plugin uninstall`.
package hooks

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Marker identifies the old code-index command hook in a hook entry.
const Marker = "index --hook --stdin-hook"

// Events are the hook events the old command hooks were installed into.
var Events = []string{"SessionStart", "PostToolUse"}

// PluginID is the plugin to install: the code-index entry of the wammy-plugins marketplace.
const PluginID = "code-index@wammy-plugins"

// PluginPrefix starts the key of the code-index plugin in enabledPlugins
// ("code-index@<marketplace>").
const PluginPrefix = "code-index@"

// LegacyPluginPrefix starts the key the plugin had in v0.7.0, when it was named
// code-index-search. Such an install still runs the automatic index runs, so
// every check treats it like the current name.
const LegacyPluginPrefix = "code-index-search@"

// LocalPluginID is the id of the copy an older `install-mod` wrote from a local
// marketplace named code-index.
const LocalPluginID = "code-index@code-index"

// IsPluginKey reports whether an enabledPlugins key names the code-index plugin
// under its current or its legacy name.
func IsPluginKey(k string) bool {
	return strings.HasPrefix(k, PluginPrefix) || IsLegacyPluginKey(k)
}

// IsLegacyPluginKey reports whether an enabledPlugins key uses the old plugin name.
func IsLegacyPluginKey(k string) bool { return strings.HasPrefix(k, LegacyPluginPrefix) }

// IsOldPluginKey reports whether id is a plugin to move away from: the old name
// or the old local copy.
func IsOldPluginKey(id string) bool { return IsLegacyPluginKey(id) || id == LocalPluginID }

// LegacyPluginMessage says that id is an old install and prints the two
// commands that move to the plugin from the wammy-plugins marketplace.
func LegacyPluginMessage(id string) string {
	what := "the old plugin name (now code-index)"
	if id == LocalPluginID {
		what = "the old local copy written by install-mod"
	}
	return fmt.Sprintf("%s is %s; move with `claude plugin uninstall %s` then `claude plugin install %s`", id, what, id, PluginID)
}

// HooksMessage says that settings.json carries the old command hooks and what
// to do: delete the entries by hand, the plugin runs the index itself.
func HooksMessage(path string, events []string) string {
	return fmt.Sprintf("%s has old code-index command hooks (%s; commands containing %q): delete those entries by hand and install the plugin with `claude plugin install %s`", path, strings.Join(events, ", "), Marker, PluginID)
}

// Active reports which events carry an old code-index command hook in the
// settings file at path (nil when none, or the file is missing or unreadable).
func Active(path string) []string {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var root struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if json.Unmarshal(src, &root) != nil {
		return nil
	}
	var out []string
	for _, ev := range Events {
		for _, g := range root.Hooks[ev] {
			found := false
			for _, h := range g.Hooks {
				if strings.Contains(h.Command, Marker) {
					found = true
				}
			}
			if found {
				out = append(out, ev)
				break
			}
		}
	}
	return out
}

// PluginEnabled reports whether any of the settings files enables the code-index
// plugin under its current or legacy name. Files that are missing or not valid
// JSON count as not enabling it.
func PluginEnabled(settingsPaths ...string) bool {
	for _, sp := range settingsPaths {
		b, err := os.ReadFile(sp)
		if err != nil {
			continue
		}
		var root struct {
			Enabled map[string]any `json:"enabledPlugins"`
		}
		if json.Unmarshal(b, &root) != nil {
			continue
		}
		for k, v := range root.Enabled {
			if on, _ := v.(bool); on && IsPluginKey(k) {
				return true
			}
		}
	}
	return false
}
