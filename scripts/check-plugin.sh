#!/usr/bin/env bash
# Gate for a staged plugin tree (scripts/build-plugin.sh OUT): CI runs it before publishing, so a
# bad build never replaces the good plugin branch. Needs no claude CLI (node for the JSON checks).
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
for f in LICENSE README.md; do [ -s "$OUT/$f" ] || fail "missing or empty $f"; done
for f in .claude-plugin/plugin.json hooks/hooks.json hooks/register.ts skills/code-search/SKILL.md agents/code-navigator.md; do [ -f "$OUT/$f" ] || fail "missing $f"; done
# the skill and the agent need a name and a description in their frontmatter; the agent also its tool list
for f in skills/code-search/SKILL.md agents/code-navigator.md; do
  [ "$(sed -n 1p "$OUT/$f")" = "---" ] || fail "$f has no frontmatter"
  head="$(sed -n '2,/^---$/p' "$OUT/$f")"
  for k in name description; do printf '%s\n' "$head" | grep -q "^$k: ." || fail "$f frontmatter has no $k"; done
done
sed -n '2,/^---$/p' "$OUT/agents/code-navigator.md" | grep -q "^tools: ." || fail "agents/code-navigator.md has no tools list"
[ "$(wc -l < "$OUT/skills/code-search/SKILL.md")" -le 120 ] || fail "SKILL.md is longer than 120 lines"
# With a tag, plugin.json carries its version X.Y.Z (no v); without one it carries none.
# The description says the binaries are bundled and does not tell the user to put anything on PATH.
node - "$OUT" "$WANT" <<'JS' || fail "manifest check failed"
const fs = require('fs'), [out, want] = process.argv.slice(2)
const plugin = JSON.parse(fs.readFileSync(`${out}/.claude-plugin/plugin.json`, 'utf8'))
if (want) {
  const exp = want.replace(/^v/, '')
  if (!/^[0-9]+\.[0-9]+\.[0-9]+$/.test(exp)) throw new Error(`expected version ${JSON.stringify(want)} is not X.Y.Z`)
  if (plugin.version !== exp) throw new Error(`plugin.json version is ${JSON.stringify(plugin.version)}, not ${JSON.stringify(exp)}`)
} else if ('version' in plugin) throw new Error('plugin.json pins a version in an untagged build')
if (plugin.name !== 'code-index') throw new Error(`plugin name is ${JSON.stringify(plugin.name)}, not "code-index"`)
const d = plugin.description || ''
if (!d.includes('bundled')) throw new Error('plugin.json description does not say the binaries are bundled')
if (d.includes('on PATH')) throw new Error('plugin.json description mentions "on PATH"')
const preset = (plugin.userConfig || {}).preset
if (!preset || preset.type !== 'string' || preset.default !== 'auto' || JSON.stringify(preset.options) !== JSON.stringify(['auto', 'lite', 'standard', 'full', 'custom'])) throw new Error('plugin.json has no preset dropdown option (auto, lite, standard, full, custom; default auto)')
JS
[ ! -e "$OUT/.claude-plugin/marketplace.json" ] || fail "the tree carries a marketplace.json (the marketplace is wamra/wammy-plugins)"
name="$(sed -n 's/^ *"name": *"\([^"]*\)".*/\1/p' "$OUT/.claude-plugin/plugin.json" | head -1)"
[ -n "$name" ] || fail "plugin.json has no name"
grep -q "\"binary\"" "$OUT/.claude-plugin/plugin.json" || fail "plugin.json has no binary option"
for tool in search show callers callees impact path status reindex; do
  grep -q "mcp__${name}__${tool}" "$OUT/hooks/register.ts" || fail "register.ts does not match a tool named mcp__${name}__${tool}"
done
# the system-prompt guidance hook and the option that switches it off
grep -q "'prompt.compose'" "$OUT/hooks/register.ts" || fail "register.ts does not register a prompt.compose hook"
grep -q "index', '--hook', '--probe'" "$OUT/hooks/register.ts" || fail "register.ts does not probe the binary for the guidance"
grep -q "\"guidance\"" "$OUT/.claude-plugin/plugin.json" || fail "plugin.json has no guidance option"
mod="$(sed -n 's/.*"modules": *\[ *"\.\/\([^"]*\)".*/\1/p' "$OUT/hooks/hooks.json")"
[ -n "$mod" ] && [ -f "$OUT/hooks/$mod" ] || fail "hooks.json modules do not resolve"
# With no bundled binary and nothing on PATH the launcher must say so and exit 127, not loop or hang.
iso="$(mktemp -d)"; cp "$OUT/bin/code-index" "$iso/"; code=0
msg="$(PATH="$iso:/usr/bin:/bin" "$iso/code-index" version 2>&1 >/dev/null)" || code=$?
rm -rf "$iso"
[ "$code" = 127 ] || fail "launcher without a binary exited $code, not 127"
case "$msg" in *"no usable binary"*) ;; *) fail "launcher without a binary printed '$msg', not a message with 'no usable binary'" ;; esac
got="$("$OUT/bin/code-index" version)" || fail "launcher could not run the bundled binary"
case "$got" in "code-index "?*) ;; *) fail "unexpected version output '$got'" ;; esac
[ -z "$WANT" ] || case "$got" in *"$WANT"*) ;; *) fail "version '$got' does not contain '$WANT'" ;; esac
echo "check-plugin: ok ($got)"
