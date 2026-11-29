#!/usr/bin/env bash
# Stage the installable plugin tree, with the six binaries inside, into OUT.
# The release workflow force-pushes OUT as the orphan "plugin" branch. The tree is both the marketplace
# ("code-index-plugin", one entry with source "./") and the plugin, so
# `claude plugin marketplace add <owner>/<repo>#plugin` installs the build with its binaries. main carries no
# marketplace manifest, so it cannot be installed without them.
# VERSION is stamped into the binaries (`code-index version`). The built plugin.json and the
# marketplace entry carry NO "version": Claude Code then uses the commit SHA of the plugin
# branch as the plugin version, so every new build reaches `claude plugin update`.
# Usage: scripts/build-plugin.sh OUT [VERSION]
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:?usage: build-plugin.sh OUT [VERSION]}"
VERSION="${2:-$(git -C "$ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)}"
P="$ROOT/plugins/code-index-search"
rm -rf "$OUT"; mkdir -p "$OUT/.claude-plugin" "$OUT/hooks" "$OUT/bin" "$OUT/skills/code-search" "$OUT/agents"
for t in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  os="${t%/*}"; arch="${t#*/}"; ext=""; [ "$os" = windows ] && ext=".exe"
  ( cd "$ROOT" && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$OUT/bin/code-index-$os-$arch$ext" ./cmd/code-index )
done
cp "$ROOT/scripts/plugin-launcher.sh" "$OUT/bin/code-index"
node - "$P/.claude-plugin/plugin.json" "$OUT/.claude-plugin/plugin.json" <<'JS'
const fs = require('fs'), [src, dst] = process.argv.slice(2)
const plugin = JSON.parse(fs.readFileSync(src, 'utf8'))
delete plugin.version
fs.writeFileSync(dst, JSON.stringify(plugin, null, 2) + '\n')
JS
cp "$ROOT/scripts/plugin-marketplace.json" "$OUT/.claude-plugin/marketplace.json"
cp "$P/hooks/hooks.json" "$P/hooks/register.ts" "$OUT/hooks/"
cp "$P/skills/code-search/SKILL.md" "$OUT/skills/code-search/"
cp "$P/agents/"*.md "$OUT/agents/"
cp "$ROOT/LICENSE" "$ROOT/THIRD_PARTY_NOTICES.md" "$ROOT/README.md" "$OUT/"
chmod +x "$OUT"/bin/*
