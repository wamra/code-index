#!/usr/bin/env bash
# Install or upgrade code-index (macOS or Linux), from a release archive or a checkout.
# The script only obtains the binary (the prebuilt one next to it, --binary FILE, or a build
# with Go) and swaps it into --bin-dir (default ~/.local/bin) atomically. Everything else is
# decided by `code-index setup`, so a re-run converges instead of installing things twice:
# one plugin copy (an installed GitHub plugin is kept and not duplicated), one code-search
# skill (the standalone file goes when the plugin carries it and it is an unedited copy of ours),
# one trigger for the automatic runs (our settings.json command hooks go when the plugin
# runs them), and no config file unless --write-config (languages are discovered). It
# says what it changed ("upgraded X → Y", "already at Y"), warns about another code-index
# earlier on PATH, and a second run right after the first prints "setup: no changes".
#
# Release archive: run ./install.sh from the extracted directory; Go is not needed.
# Source checkout: scripts/install.sh builds with Go (GOTOOLCHAIN is left to the environment).
#
# Nothing under ~/.claude (the plugin, the skill, the trigger in settings.json) is touched
# unless you agree: pass --yes, or answer the prompt in an interactive terminal. Without
# either, only the binary is installed and the ~/.claude steps are skipped.
#
# Usage: install.sh [--binary FILE] [--bin-dir DIR] [--yes] [--no-skill] [--no-mod] [--write-config] [--dry-run]
#   --dry-run prints the plan (the same lines) and changes nothing; it never asks.
set -euo pipefail

BIN_DIR="${HOME}/.local/bin"
BINARY=""
DRY=0
YES=0
SETUP_FLAGS=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --binary) [ "$#" -ge 2 ] || { echo "--binary needs a file" >&2; exit 2; }; BINARY="$2"; shift 2 ;;
    --bin-dir) [ "$#" -ge 2 ] || { echo "--bin-dir needs a directory" >&2; exit 2; }; BIN_DIR="$2"; shift 2 ;;
    --yes|-y) YES=1; shift ;;
    --no-skill|--no-mod|--write-config) SETUP_FLAGS+=("$1"); shift ;;
    --dry-run) DRY=1; SETUP_FLAGS+=("$1"); shift ;;
    -h|--help) sed -n '2,21p' "$0"; exit 0 ;;
    *) echo "unknown flag: $1" >&2; exit 2 ;;
  esac
done

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Archive layout: the script and the binary share a directory. Source layout: the script is in
# scripts/ and the repository root is its parent.
if [ -z "$BINARY" ] && [ -f "$HERE/code-index" ]; then BINARY="$HERE/code-index"; fi
ROOT="$(cd "$HERE/.." && pwd)"
TARGET="$BIN_DIR/code-index"

TMP=""
# shellcheck disable=SC2329  # runs from the EXIT trap
cleanup() {
  if [ -n "$TMP" ]; then rm -f "$TMP/code-index"; rmdir "$TMP" 2>/dev/null || true; fi
}
trap cleanup EXIT

# SRC is the new binary: the one given or shipped, or a fresh build in a temp directory.
if [ -n "$BINARY" ]; then
  [ -f "$BINARY" ] || { echo "binary not found: $BINARY" >&2; exit 1; }
  SRC="$BINARY"
else
  command -v go >/dev/null 2>&1 || { echo "Go is required to build from source (or use a release archive): https://go.dev/dl/" >&2; exit 1; }
  TMP="$(mktemp -d)"
  SRC="$TMP/code-index"
  echo "== building code-index"
  ( cd "$ROOT" && CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=$(git -C "$ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)" -o "$SRC" ./cmd/code-index )
fi

# What is installed now (its version, and whether it is byte-identical to the new one).
OLD_VERSION=""
IDENTICAL=0
if [ -f "$TARGET" ]; then
  if [ -x "$TARGET" ]; then OLD_VERSION="$("$TARGET" version 2>/dev/null | awk 'NR==1 { print $2 }')" || OLD_VERSION=""; fi
  if cmp -s "$SRC" "$TARGET"; then IDENTICAL=1; fi
fi

RUNNER="$SRC"
if [ "$DRY" = 0 ]; then
  mkdir -p "$BIN_DIR"
  if [ "$IDENTICAL" = 0 ]; then
    cp "$SRC" "$TARGET.new"
    chmod 0755 "$TARGET.new"
    mv -f "$TARGET.new" "$TARGET"
  fi
  RUNNER="$TARGET"
fi

PREV_FLAGS=("--previous-version=$OLD_VERSION")
if [ "$IDENTICAL" = 1 ]; then PREV_FLAGS+=(--previous-identical); fi

# ~/.claude is only changed with consent.
if [ "$DRY" = 0 ] && [ "$YES" = 0 ]; then
  ASK=1
  for f in "${SETUP_FLAGS[@]+"${SETUP_FLAGS[@]}"}"; do [ "$f" = --no-skill ] && NS=1; [ "$f" = --no-mod ] && NM=1; done
  if [ "${NS:-0}" = 1 ] && [ "${NM:-0}" = 1 ]; then ASK=0; fi
  OK=0
  if [ "$ASK" = 1 ] && [ -t 0 ] && [ -t 1 ]; then
    printf "Let setup change ~/.claude (the code-index-search plugin, the code-search skill, the automatic-index trigger)? [y/N] "
    read -r reply || reply=""
    case "$reply" in y|Y|yes|YES) OK=1 ;; esac
  fi
  if [ "$ASK" = 1 ] && [ "$OK" = 0 ]; then
    echo "skipped: the ~/.claude steps (not confirmed; pass --yes to do them, or run code-index setup later)"
    SETUP_FLAGS+=(--no-skill --no-mod)
  fi
fi
echo "== setup"
RC=0
"$RUNNER" setup --binary "$TARGET" "${PREV_FLAGS[@]}" ${SETUP_FLAGS[@]+"${SETUP_FLAGS[@]}"} || RC=$?

if [ "$DRY" = 0 ]; then
  echo "== health check (configuration, language servers, embedder, duplicates)"
  "$TARGET" doctor --no-index || true
  echo
  echo "Next: cd <repo> && code-index index    (index a repo; embeddings: code-index index --embed)"
fi
exit "$RC"
