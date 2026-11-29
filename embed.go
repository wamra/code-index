// Package codeindex embeds the Claude Code mod (a local marketplace and the
// code-index plugin) that `code-index install-mod` writes to disk.
package codeindex

import (
	"embed"
	"encoding/json"
	"io/fs"
)

// MarketplaceName is the name in the local .claude-plugin/marketplace.json
// that `install-mod` generates.
const MarketplaceName = "code-index"

// PluginName is the plugin the marketplace lists.
const PluginName = "code-index"

// PublishedMarketplaceName is the public marketplace (wamra/wammy-plugins) that
// lists the plugin build with the binaries bundled.
const PublishedMarketplaceName = "wammy-plugins"

// Mod holds the runtime files of the mod, at their repository paths: the
// plugin manifest, hooks and hooks module, the skill and the
// agent. Tests, the tsconfig and the generated .claude-plugin/types are not part
// of it.
//
//go:embed plugins/code-index/.claude-plugin/plugin.json
//go:embed plugins/code-index/hooks/hooks.json
//go:embed plugins/code-index/hooks/register.ts
//go:embed plugins/code-index/README.md
//go:embed plugins/code-index/skills/code-search/SKILL.md
//go:embed plugins/code-index/agents/code-navigator.md
var Mod embed.FS

// MarketplacePath is where `install-mod` writes its marketplace manifest. The
// repository carries no marketplace (the published one is wamra/wammy-plugins),
// so this one is generated.
const MarketplacePath = ".claude-plugin/marketplace.json"

// LocalPluginSource is the plugin source in that manifest: the plugin folder
// written beside it.
const LocalPluginSource = "./plugins/" + PluginName

// ModFiles lists what `install-mod` writes (slash paths): the generated
// marketplace manifest and every file of Mod.
func ModFiles() []string {
	files := []string{MarketplacePath}
	fs.WalkDir(Mod, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	return files
}

// ModFile reads one of ModFiles: the generated marketplace manifest, or the
// embedded file.
func ModFile(p string) ([]byte, error) {
	if p != MarketplacePath {
		return Mod.ReadFile(p)
	}
	m := map[string]any{
		"name":     MarketplaceName,
		"owner":    map[string]any{"name": "wamra"},
		"metadata": map[string]any{"description": "Local copy of the code-index plugin, written by `code-index install-mod`"},
		"plugins": []any{map[string]any{
			"name":        PluginName,
			"source":      LocalPluginSource,
			"description": "Search, show, chunks, summarize, callers, callees, impact, path, map, status and reindex tools for the model over a repo's code index, automatic first index and refresh, a /code command, the code-search skill and the code-navigator agent.",
		}},
	}
	out, err := json.MarshalIndent(m, "", "  ")
	return append(out, '\n'), err
}

// SkillPath is the code-search skill inside Mod and inside the plugin: the one
// source that `install-skill`, `install-mod`, scripts/build-plugin.sh and the
// release archive all read.
const SkillPath = "plugins/code-index/skills/code-search/SKILL.md"
