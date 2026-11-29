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
for f in LICENSE README.md THIRD_PARTY_NOTICES.md; do [ -s "$OUT/$f" ] || fail "missing or empty $f"; done
# the notices must list the Go modules, not hide a gap
grep -q "github.com/tetratelabs/wazero" "$OUT/THIRD_PARTY_NOTICES.md" || fail "THIRD_PARTY_NOTICES.md does not list the Go modules; run scripts/gen-notices.sh"
for f in .claude-plugin/plugin.json hooks/hooks.json hooks/register.ts skills/code-search/SKILL.md agents/code-navigator.md; do [ -f "$OUT/$f" ] || fail "missing $f"; done
# the skill and the agent need a name and a description in their frontmatter; the agent also its tool list
for f in skills/code-search/SKILL.md agents/code-navigator.md; do
  [ "$(sed -n 1p "$OUT/$f")" = "---" ] || fail "$f has no frontmatter"
  head="$(sed -n '2,/^---$/p' "$OUT/$f")"
  for k in name description; do printf '%s\n' "$head" | grep -q "^$k: ." || fail "$f frontmatter has no $k"; done
done
sed -n '2,/^---$/p' "$OUT/agents/code-navigator.md" | grep -q "^tools: ." || fail "agents/code-navigator.md has no tools list"
[ "$(wc -l < "$OUT/skills/code-search/SKILL.md")" -le 120 ] || fail "SKILL.md is longer than 120 lines"
# The tree is its own marketplace (entry source "./") and pins no version anywhere, so the
# plugin branch commit is the version and every rebuild is an update. Its marketplace name
# must differ from "code-index", the one `code-index install-mod` registers.
node - "$OUT" <<'JS' || fail "manifest check failed"
const fs = require('fs'), out = process.argv[2]
const read = (f) => JSON.parse(fs.readFileSync(`${out}/${f}`, 'utf8'))
const plugin = read('.claude-plugin/plugin.json'), mkt = read('.claude-plugin/marketplace.json')
if ('version' in plugin) throw new Error('plugin.json pins a version')
if ('version' in mkt || (mkt.metadata && 'version' in mkt.metadata)) throw new Error('marketplace.json pins a version')
if (mkt.name === 'code-index') throw new Error('marketplace name collides with the install-mod marketplace')
if (!Array.isArray(mkt.plugins) || mkt.plugins.length !== 1) throw new Error('marketplace.json must list exactly one plugin')
const e = mkt.plugins[0]
if (e.source !== './') throw new Error(`marketplace entry source is ${JSON.stringify(e.source)}, not "./"`)
if ('version' in e) throw new Error('marketplace entry pins a version')
if (e.name !== plugin.name) throw new Error(`entry name ${e.name} differs from plugin name ${plugin.name}`)
JS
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
# With no bundled binary and nothing on PATH the launcher must exit 127, not loop or hang.
iso="$(mktemp -d)"; cp "$OUT/bin/code-index" "$iso/"; code=0
( PATH="$iso:/usr/bin:/bin" "$iso/code-index" version >/dev/null 2>&1 ) || code=$?
rm -rf "$iso"
[ "$code" = 127 ] || fail "launcher without a binary exited $code, not 127"
got="$("$OUT/bin/code-index" version)" || fail "launcher could not run the bundled binary"
case "$got" in "code-index "?*) ;; *) fail "unexpected version output '$got'" ;; esac
[ -z "$WANT" ] || case "$got" in *"$WANT"*) ;; *) fail "version '$got' does not contain '$WANT'" ;; esac
echo "check-plugin: ok ($got)"
