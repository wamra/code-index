#!/usr/bin/env bash
# Install code-index (macOS or Linux), from a release archive or a checkout.
# Puts the binary in ~/.local/bin, writes a starter config when none exists,
# installs the code-search skill and the code-index-search mod (model tools and
# /code in Claude Code), then checks the setup.
#
# Release archive: run ./install.sh from the extracted directory; the prebuilt
# binary next to it is installed and Go is not needed.
# Source checkout: scripts/install.sh builds the binary with Go.
# The mod is carried inside the binary: `code-index install-mod` writes it to
# ${XDG_DATA_HOME:-~/.local/share}/code-index/marketplace and registers it with
# claude, so neither the checkout nor the extracted archive is needed afterwards.
#
# Usage: install.sh [--binary FILE] [--bin-dir DIR] [--no-skill] [--no-mod]
set -euo pipefail

BIN_DIR="${HOME}/.local/bin"
BINARY=""
SKILL=1
MOD=1
while [ "$#" -gt 0 ]; do
  case "$1" in
    --binary) BINARY="$2"; shift 2 ;;
    --bin-dir) BIN_DIR="$2"; shift 2 ;;
    --no-skill) SKILL=0; shift ;;
    --no-mod) MOD=0; shift ;;
    -h|--help) sed -n '2,13p' "$0"; exit 0 ;;
    *) echo "unknown flag: $1" >&2; exit 2 ;;
  esac
done

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Archive layout: the script and the binary share a directory. Source layout: the script is in
# scripts/ and the repository root is its parent.
if [ -z "$BINARY" ] && [ -f "$HERE/code-index" ]; then BINARY="$HERE/code-index"; fi
ROOT="$(cd "$HERE/.." && pwd)"

mkdir -p "$BIN_DIR"
if [ -n "$BINARY" ]; then
  [ -f "$BINARY" ] || { echo "binary not found: $BINARY" >&2; exit 1; }
  echo "== installing the prebuilt binary"
  cp "$BINARY" "$BIN_DIR/code-index.new"
  chmod 0755 "$BIN_DIR/code-index.new"
else
  command -v go >/dev/null 2>&1 || { echo "Go is required to build from source (or use a release archive): https://go.dev/dl/" >&2; exit 1; }
  echo "== building code-index"
  ( cd "$ROOT" && CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=$(git -C "$ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)" -o "$BIN_DIR/code-index.new" ./cmd/code-index )
fi
mv -f "$BIN_DIR/code-index.new" "$BIN_DIR/code-index"
echo "installed $BIN_DIR/code-index ($("$BIN_DIR/code-index" version))"

case ":$PATH:" in *":$BIN_DIR:"*) ;; *) echo "NOTE: $BIN_DIR is not on PATH; add it to your shell profile." ;; esac

CONFIG="${CODE_INDEX_CONFIG:-${HOME}/.config/code-index/config.json}"
if [ ! -f "$CONFIG" ]; then
  echo "== writing a starter config"
  "$BIN_DIR/code-index" config init
fi

if [ "$SKILL" = 1 ]; then
  echo "== installing the code-search skill"
  "$BIN_DIR/code-index" install-skill
fi
if [ "$MOD" = 1 ]; then
  echo "== installing the code-index-search mod"
  # Writes the marketplace, registers it and installs the plugin with this binary; it is
  # repeatable. It exits non-zero when claude is not on PATH (the files are still written and
  # the commands to run are printed).
  "$BIN_DIR/code-index" install-mod --binary "$BIN_DIR/code-index" || echo "NOTE: the code-index-search mod is not installed; fix the cause above and run: code-index install-mod"
fi
echo "== health check (configuration, language servers, embedder)"
"$BIN_DIR/code-index" doctor --no-index || true
echo
echo "Next: cd <repo> && code-index index    (index a repo; embeddings: code-index index --embed)"
