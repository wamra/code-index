#!/usr/bin/env bash
# Gate for a staged plugin tree (scripts/build-plugin.sh OUT): CI runs it before publishing, so a
# bad build never replaces the good plugin branch. Needs no claude CLI.
# Usage: scripts/check-plugin.sh OUT [EXPECTED_VERSION_TEXT]
set -euo pipefail
OUT="${1:?usage: check-plugin.sh OUT [EXPECTED_VERSION_TEXT]}"; WANT="${2:-}"
fail() { echo "check-plugin: $*" >&2; exit 1; }
for t in darwin-amd64 darwin-arm64 linux-amd64 linux-arm64 windows-amd64.exe windows-arm64.exe; do
  f="$OUT/bin/code-index-$t"; [ -f "$f" ] || fail "missing $f"
  [ "$(wc -c < "$f")" -gt 5000000 ] || fail "$f is smaller than 5 MB"
done
[ -f "$OUT/bin/code-index" ] || fail "missing the launcher"
[ -z "$(find "$OUT/bin" -type f ! -perm -u+x)" ] || fail "a file in bin/ is not executable"
for f in .claude-plugin/plugin.json hooks/hooks.json hooks/register.ts; do [ -f "$OUT/$f" ] || fail "missing $f"; done
name="$(sed -n 's/^ *"name": *"\([^"]*\)".*/\1/p' "$OUT/.claude-plugin/plugin.json" | head -1)"
[ -n "$name" ] || fail "plugin.json has no name"
grep -q "\"binary\"" "$OUT/.claude-plugin/plugin.json" || fail "plugin.json has no binary option"
for tool in search show callers callees impact; do
  grep -q "mcp__${name}__${tool}" "$OUT/hooks/register.ts" || fail "register.ts does not match a tool named mcp__${name}__${tool}"
done
mod="$(sed -n 's/.*"modules": *\[ *"\.\/\([^"]*\)".*/\1/p' "$OUT/hooks/hooks.json")"
[ -n "$mod" ] && [ -f "$OUT/hooks/$mod" ] || fail "hooks.json modules do not resolve"
# With no bundled binary and nothing on PATH the launcher must exit 127, not loop or hang.
iso="$(mktemp -d)"; cp "$OUT/bin/code-index" "$iso/"; code=0
( PATH="$iso:/usr/bin:/bin" "$iso/code-index" version >/dev/null 2>&1 ) || code=$?
rm -rf "$iso"
[ "$code" = 127 ] || fail "launcher without a binary exited $code, not 127"
got="$("$OUT/bin/code-index" version)" || fail "launcher could not run the bundled binary"
[ -z "$WANT" ] || case "$got" in *"$WANT"*) ;; *) fail "version '$got' does not contain '$WANT'" ;; esac
echo "check-plugin: ok ($got)"
