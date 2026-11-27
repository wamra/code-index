// Package codeindex embeds the Claude Code mod (the marketplace and the
// code-index-search plugin) that `code-index install-mod` writes to disk.
package codeindex

import "embed"

// MarketplaceName is the name in .claude-plugin/marketplace.json.
const MarketplaceName = "code-index"

// PluginName is the plugin the marketplace lists.
const PluginName = "code-index-search"

// PublishedMarketplaceName is the marketplace the GitHub plugin branch publishes
// (scripts/plugin-marketplace.json): the same plugin with the binaries bundled.
const PublishedMarketplaceName = "code-index-plugin"

// Mod holds the runtime files of the mod, at their repository paths: the
// marketplace and the plugin manifest, hooks and hooks module, the skill and the
// agent. Tests, the tsconfig and the generated .claude-plugin/types are not part
// of it.
//
//go:embed .claude-plugin/marketplace.json
//go:embed plugins/code-index-search/.claude-plugin/plugin.json
//go:embed plugins/code-index-search/hooks/hooks.json
//go:embed plugins/code-index-search/hooks/register.ts
//go:embed plugins/code-index-search/README.md
//go:embed plugins/code-index-search/skills/code-search/SKILL.md
//go:embed plugins/code-index-search/agents/code-navigator.md
var Mod embed.FS

// SkillPath is the code-search skill inside Mod and inside the plugin: the one
// source that `install-skill`, `install-mod`, scripts/build-plugin.sh and the
// release archive all read.
const SkillPath = "plugins/code-index-search/skills/code-search/SKILL.md"
