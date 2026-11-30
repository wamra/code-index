#!/usr/bin/env bash
# Stage the installable plugin tree, with the six binaries inside, into OUT.
# The release workflow force-pushes OUT as the orphan "plugin" branch, which the wammy-plugins
# marketplace (wamra/wammy-plugins) lists as the code-index plugin. The tree carries no marketplace manifest.
# VERSION is stamped into the binaries (`code-index version`). When VERSION is given (CI passes the tag) it must be vX.Y.Z or X.Y.Z, and the built
# plugin.json carries "version": "X.Y.Z" (one leading v stripped); anything else fails. With no VERSION the build is by hand: the binaries get the
# git describe string and plugin.json carries NO "version", so Claude Code names the install by the plugin-branch commit SHA.
# The source plugin.json never carries a version; the tag is the only source.
# Usage: scripts/build-plugin.sh OUT [VERSION]
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:?usage: build-plugin.sh OUT [VERSION]}"
PLUGIN_VERSION=""
if [ -n "${2:-}" ]; then
  PLUGIN_VERSION="${2#v}"
  [[ "$PLUGIN_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "build-plugin: version '$2' is not X.Y.Z (optionally with a leading v)" >&2; exit 1; }
fi
VERSION="${2:-$(git -C "$ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)}"
P="$ROOT/plugins/code-index"
rm -rf "$OUT"; mkdir -p "$OUT/.claude-plugin" "$OUT/hooks" "$OUT/bin" "$OUT/skills/code-search" "$OUT/agents"
for t in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  os="${t%/*}"; arch="${t#*/}"; ext=""; [ "$os" = windows ] && ext=".exe"
  ( cd "$ROOT" && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$OUT/bin/code-index-$os-$arch$ext" ./cmd/code-index )
done
cp "$ROOT/scripts/plugin-launcher.sh" "$OUT/bin/code-index"
node - "$P/.claude-plugin/plugin.json" "$OUT/.claude-plugin/plugin.json" "$PLUGIN_VERSION" <<'JS'
const fs = require('fs'), [src, dst, version] = process.argv.slice(2)
const plugin = JSON.parse(fs.readFileSync(src, 'utf8'))
delete plugin.version
if (version) plugin.version = version
fs.writeFileSync(dst, JSON.stringify(plugin, null, 2) + '\n')
JS
cp "$P/hooks/hooks.json" "$P/hooks/register.ts" "$OUT/hooks/"
cp "$P/skills/code-search/SKILL.md" "$OUT/skills/code-search/"
cp "$P/agents/"*.md "$OUT/agents/"
cp "$ROOT/LICENSE" "$ROOT/README.md" "$OUT/"
chmod +x "$OUT"/bin/*
