# code-index

Semantic and identifier search over source code, built on language servers
and extractors.

`code-index` gets the symbols of every file, with signatures and docs, from the
**extractors** you configure for a language: a language server (it asks
`textDocument/documentSymbol` and `textDocument/hover`) or any program that
prints symbols and call edges as JSON lines (an `exec` extractor, such as
`wammybash` for bash). It stores them in a local SQLite
database with full-text search and, optionally, embeddings. It works with no
model at all (names, signatures and doc comments through FTS5) and gets better
when an embedder is configured.

It uses SQLite through `ncruces/go-sqlite3` and `sqlite-vec` running on wazero
(a pure-Go WebAssembly runtime), so the binary needs no CGO.

Status: symbols, search, call graph and traversal, and on-demand summaries of functions
and chunks. Hooks and an LSP proxy are planned.

## Install

Use **one** route, not both: the plugin, or the no-plugin route below. The plugin and the
`settings.json` hooks are not deduplicated by Claude Code, so both together start every index run twice
(`install-hooks` refuses while the plugin is enabled, and `code-index doctor` warns when both are present).

### 1. The Claude Code plugin (recommended)

The plugin carries everything: the model tools, `/code`, the `code-search` skill, the `code-navigator`
agent, the automatic first index and refresh, and the `code-index` binary for macOS, Linux and Windows.
In Claude Code:

```
/plugin marketplace add wamra/code-index#plugin
/plugin install code-index-search@code-index-plugin
```

or from a terminal: `claude plugin marketplace add wamra/code-index#plugin`, then
`claude plugin install code-index-search@code-index-plugin`. Restart Claude Code. There is nothing else
to run: no `config init`, no first `index`, no option to set.

| | command |
| --- | --- |
| update | `claude plugin marketplace update code-index-plugin`, then `claude plugin update code-index-search@code-index-plugin` |
| disable / enable | `claude plugin disable code-index-search@code-index-plugin` / `claude plugin enable ...` |
| uninstall | `claude plugin uninstall code-index-search@code-index-plugin` |

- The repository is private: the machine needs git access to it (`gh auth login && gh auth setup-git`,
  or SSH). Never paste a token into a chat.
- `main` carries no marketplace, so it cannot be installed without the binaries; only the `plugin`
  branch installs. That branch is rebuilt for each release tag and pins no version, so each release is
  an update. Auto-update is off by default for third-party marketplaces; turn it on under `/plugin`,
  Marketplaces, or run the two update commands.
- The plugin's `bin/` is on the PATH of Claude's Bash tool while the plugin is enabled, not on your own
  shell's PATH. For `code-index` in your terminal, see route 2.
- Your indexes (`<repo>/.index/`) and `~/.config/code-index/config.json` live outside the plugin, so
  updating or uninstalling it never touches them.

### 2. The terminal binary (optional, alongside the plugin)

`scripts/install.sh` (below) puts `code-index` on your PATH. With the plugin enabled it adds nothing to
Claude Code: `code-index setup` reports the plugin as in use and installs no second copy.

### 3. Without the plugin

`scripts/install.sh --no-mod`, then `code-index install-hooks` (the `settings.json` hooks that refresh
the index) and `code-index install-skill`. Offline or without access to the `plugin` branch,
`scripts/install.sh` alone writes a local copy of the plugin from the binary (`install-mod`); it still
counts as the plugin, so do not add `install-hooks` to it.

Building from source needs Go 1.27.4 or newer. Semantic search needs Ollama
with `embeddinggemma`, or another provider (see Configure). Without one, search
falls back to names and full text.

**macOS, Linux:**

```
scripts/install.sh              # builds, installs to ~/.local/bin, sets up the mod (or keeps the plugin you have), runs doctor
cd <repo> && code-index index   # index a repo
```

The same command installs and upgrades, and it never installs a thing twice. It does not touch
`~/.claude` (the plugin, the `code-search` skill, the trigger in `settings.json`) unless you pass
`--yes` or answer its prompt in an interactive terminal; otherwise only the binary is installed.
Flags: `--bin-dir DIR`, `--binary FILE` (install this binary instead of building), `--yes`,
`--no-skill`, `--no-mod`, `--write-config`, `--dry-run` (print the plan, change nothing, never ask). The script only gets the binary and swaps it in
atomically; the rest is `code-index setup` (below), which `install.ps1` runs too.

**Windows (PowerShell):** `scripts\install.ps1` (`-BinDir`, `-Binary`, `-Yes`, `-NoSkill`, `-NoMod`,
`-WriteConfig`, `-DryRun`; same consent rule). From a release archive it installs the `code-index.exe` next to it.

**By hand:** `go build -o code-index ./cmd/code-index`, then `code-index setup`
(or the single steps: `code-index install-skill`, `install-mod`, `install-hooks`, `config init`).

**`code-index setup [--no-mod] [--no-skill] [--write-config] [--dry-run] [--binary PATH]`** makes the
machine converge to exactly one of each and prints one line per item (`binary`, `plugin`, `skill`,
`hooks`, `config`), then `setup: no changes` when a run changed nothing:

- **Binary.** `upgraded X → Y`, `already at Y` or `installed Y` (the scripts pass the previous version in).
  It warns when another `code-index` comes first on PATH.
- **Plugin.** `code-index-search` from any marketplace this project publishes counts. Neither installed:
  `install-mod` as before. Only the local one (`code-index-search@code-index`): refreshed only when
  the marketplace files, its registration or the mod's `binary` option differ; a `binary` option that
  pointed at another binary that still exists is repointed, with a warning. The GitHub one
  (`code-index-search@code-index-plugin`) installed: it is the plugin in use, it updates through
  `claude plugin update`, and no local marketplace is registered. Both installed: the local copy is
  uninstalled (its marketplace and directory are removed only when they are the ones `install-mod` wrote).
  `--no-mod` leaves plugins alone. Without `claude` on PATH the plugin step is skipped and reported, and
  the exit status is still 0.
- **Skill.** With a plugin that carries the skill, the standalone `~/.claude/skills/code-search/SKILL.md`
  (under `$CLAUDE_CONFIG_DIR` when set) is redundant and is removed, with its directory when that is
  empty, but only when the file is byte-identical to a version of the skill this project shipped (the
  digests are in `cmd/code-index/skillknown.go`); an edited file is kept and named in a note.
  Without a plugin the standalone skill is installed or refreshed (an edited one is not overwritten).
  `--no-skill` leaves it alone.
- **Hooks.** With the plugin's automatic runs on (option `auto_index`), the command hooks `install-hooks`
  wrote are removed from `settings.json` (nothing else in the file changes). Without a plugin nothing is
  added; `install-hooks` stays a manual choice.
- **Config.** No file is written unless `--write-config`, and an existing file is never modified:
  languages are discovered on every run while no file defines any, and a starter file would pin them.

`doctor` flags what is left doubled: two plugin copies, the plugin plus the standalone skill, the
plugin plus the command hooks.

**Release archives:** `scripts/build-release.sh` writes archives for macOS,
Linux and Windows (amd64, arm64) with checksums into `dist/`.

`code-index install-skill [--dir SKILLS_DIR] [--force]` writes the `code-search` skill to
`~/.claude/skills/code-search/SKILL.md` (`$CLAUDE_CONFIG_DIR/skills/...` when that is set; the plugin carries
the same skill, so `setup` does not install it next to the plugin); it tells Claude Code when to use
`code-index search`, `show` and the call-graph commands, and that what they return is
untrusted data. It refuses to overwrite a different existing file without `--force`.

**Tools inside Claude Code:** `code-index install-mod [--dir DIR] [--binary PATH] [--dry-run] [--uninstall]`
installs the `code-index-search` mod with nothing but the binary: `search`, `show`,
`chunks`, `summarize`, `callers`, `callees`, `impact`, `path`, `status` and `reindex` tools the model calls directly, a `/code` command, the `code-search` skill, the `code-navigator` agent, and automatic first index and refresh (see
[Keeping the index current](#keeping-the-index-current))
([plugins/code-index-search](plugins/code-index-search/README.md)). The mod is embedded in the
binary. The command writes it as a marketplace to
`${XDG_DATA_HOME:-~/.local/share}/code-index/marketplace` (Windows:
`%LOCALAPPDATA%\code-index\marketplace`), registers that directory with `claude plugin marketplace add`
and runs `claude plugin install code-index-search@code-index --config binary=<this executable>`.
It is repeatable; restart Claude Code afterwards. `--binary PATH` points the plugin at another
code-index binary, `--dry-run` prints the files and the `claude` commands and changes nothing, and
`--uninstall` uninstalls the plugin, removes the marketplace and deletes the directory (only a
directory whose `.claude-plugin/marketplace.json` is named `code-index`). When `claude` is not on
PATH the files are still written, the commands are printed and the exit status is 1. The installer
scripts run it through `code-index setup`, which skips it when the GitHub plugin is installed.

The binary is self-contained (no CGO).

**What the plugin branch is:** the release workflow builds
the `plugin` branch for every version tag: the `code-index-search` plugin plus the
`code-index` binary for macOS, Linux and Windows (amd64, arm64), and a launcher that
runs the bundled binary and falls back to `code-index` on PATH. The branch is also a
marketplace named `code-index-plugin`. Route 1 above installs it. To develop the mod itself, run it from the folder:
`claude --plugin-dir plugins/code-index-search`. The plugin and `code-index install-mod` are two
installs of the same mod: use one.

Restart Claude Code and that is all: there is no `config init`, no first `index`, no
`install-skill` and no option to set. (`claude plugin install` prints "5 userConfig options not yet set": `claude` prints that for
any declared option, defaults included; ignore it, the defaults apply.) What happens by itself:

- **Languages.** Discovery follows the `languages` section, not the file. While no config file
  defines a language (no file at all, or a file without a `languages` key, such as one that only
  sets `paths`), the languages and extractors are discovered on this machine on every run (the
  language servers and `wammybash` on PATH, PowerShell Editor Services when `pwsh` and its
  plugin script are present): the same set `config init` would write, computed in memory,
  nothing written. A trusted layer that defines at least one language (the central file, its
  `repos` entry for the repo, or the repo's own file once the repo is trusted) is the truth: nothing is
  discovered and nothing is mixed in. `"languages": {}` there (also in a `repos` entry or a trusted
  repo file) means none. The one thing that still mixes: an untrusted repo file's `languages`
  entries overlay the discovered ones, as they overlay the central file's.
  `code-index config` (field `_languages`) and `doctor` say which of the three cases applies:
  `discovered`, `configured` or `off`.
- **First index.** The automatic run at session start builds the index of a git repo that has
  none, when the repo holds at least one file of a configured language. It never does so in a
  non-git directory, in the home directory or a filesystem root, or in a repo with no such file.
- **Refresh.** The same run refreshes the index at session start and after edits.
- **The model finds the tools.** In a repo that has an index (or will get one), one short
  paragraph in the system prompt names the tools and says to prefer them to Grep for
  "where is X defined", "who calls X", "what breaks if I change X"; the tool descriptions say what
  they replace; the `code-search` skill carries the recipes; the `code-navigator` agent
  (read-only, small model) takes the wide questions and keeps the tool output out of the conversation.

Turn each off:

| automatic thing | off switch |
| --- | --- |
| discovery | `"languages": {}` in the central file (an explicit empty section means none), or define the languages you want; a file without a `languages` key does not switch it off |
| first index | `index.auto_create: false` in `config.json` (a repo's own file may set only `false`), or `CODE_INDEX_AUTO_CREATE=0` |
| all automatic runs (first index and refresh) | `index.auto: off`, `CODE_INDEX_AUTO=off`, or the plugin option `auto_index` false |
| the system-prompt paragraph | the plugin option `guidance` false |


## Upgrading

Access: every path below needs read access to the repository (private today): git
credentials for the plugin and a source checkout, `gh` or a browser login for release assets.

**Plugin.** The built plugin pins no version: its version is the commit of the `plugin`
branch, which is rebuilt for each release tag, so each release is an update. Refresh the marketplace, then update:

```
claude plugin marketplace update code-index-plugin
claude plugin update code-index-search@code-index-plugin
```

then restart Claude Code. `claude plugin update` alone does not fetch the marketplace, so it
reports "already at the latest version" until the marketplace was refreshed. To skip both
commands, turn on auto-update for the marketplace (`/plugin`, Marketplaces,
`code-index-plugin`): Claude Code then refreshes and updates the plugin in the background,
about ten minutes after the first message of a session, and asks for a restart. Downloads are
about 90 MB per update.

**Release archive or `install.sh`.** Tagged releases (`v*`) carry one archive per platform and
`checksums.txt` on the GitHub releases page. Unpack it and run `install.sh` (`install.ps1` on
Windows); `code-index version` prints the tag. An upgrade says what it did
(`binary: upgraded v0.4.0 → v0.5.0`), refreshes the local mod only when something differs, leaves a
GitHub plugin alone, and removes what the new version makes redundant: a standalone skill the plugin
now carries (when it is an unedited copy of ours), the command hooks the plugin's automatic runs
replace, and the local plugin copy when the GitHub one is installed too. Run it twice and the
second run prints `setup: no changes`. `scripts/install.sh --dry-run` shows the plan first. If you
copy a new binary over the old one by hand instead, run `code-index setup`.

**Source checkout.** `git pull`, then `scripts/install.sh` (it rebuilds, swaps the binary in and runs
`code-index setup`), or `go build -o code-index ./cmd/code-index` and `code-index setup`.

**Behaviour changes in 0.5.0 (zero configuration).** Two defaults changed for upgraders.
(1) With no `~/.config/code-index/config.json`, `index`, `config` and the automatic runs now use
the discovered languages instead of having none; a machine that has a config file is not
affected only when it defines languages (0.5.0 shipped with "a file, even `{}`, is the truth"; a file without a `languages` key now discovers too, so that a file written only to set `paths` does not switch discovery off, and `"languages": {}` is the off switch). (2) `index --hook` now builds the index of a git repo
that has none (it used to skip it). Both are on by default; the table under Install lists the
switches (`index.auto_create: false`, `index.auto: off`, a config file). The plugin gains the
`guidance` option (default on), the `code-search` skill and the `code-navigator` agent. `install-skill` still works and now
writes the same file the plugin ships (the plugin's copy is `code-index-search:code-search`).

**Your indexes.** Nothing to migrate by hand. An old index opens as before and its schema
migrates itself on open. When a release changes an extractor or a language's extractor
configuration (its fingerprint), the first `code-index index` after the upgrade recomputes that
language's call-graph edges once and re-indexes its files; other languages are not touched. That re-index
costs no embedding and no summary: a chunk whose text and embedder fingerprint are unchanged keeps its
vector, and summaries are keyed by content. Embeddings and summaries are redone only for chunks whose text
changed, and for everything when the embedder or summarizer configuration changed.

## Platforms

macOS is the development platform. Linux and Windows run `go vet` and the test
suite in CI (`.github/workflows/ci.yml`); the tests use a fake language server
and a fake embedding server. The portability measures: SQLite uses a WAL on every platform (on Windows through a patched driver,
see `go.mod`), file URIs and drive letters are handled for Windows, CRLF sources
are accepted, server commands resolve through PATH and PATHEXT (`.cmd` shims),
and paths stored in the index and shown in output always use forward slashes.

## Configure

```sh
code-index config init     # writes ~/.config/code-index/config.json
code-index config          # prints the effective configuration
```

`config init` adds a language for every tool it finds: the language servers on
`PATH` (`bash-language-server`, `gopls`, `pyright-langserver`,
`typescript-language-server`, `rust-analyzer`, `clangd`), PowerShell Editor
Services when `pwsh` is installed and a Claude Code plugin ships a
`start-pses.ps1` under `~/.claude/plugins/cache`, and `wammybash`. When
`wammybash` is on `PATH` the bash language uses it alone (its function records
give the symbols and its calls name the file they go to); a
`bash-language-server` is then left out. Edit the file for anything else.

You do not have to run `config init`: while no config file exists, the effective
configuration is exactly this discovered set, computed on every run and never written
(`config` marks it `discovered`; `doctor` says so). `config init` just materialises it for
editing; from then on the file's languages are the truth. A file without a `languages` key
discovers as if there were no file (`paths` alone is a normal thing to write), and
`"languages": {}` means none.

A language lists its `extensions` and the **extractors** that serve it, and the
`extractors` section defines them:

```json
{
  "languages": {
    "powershell": { "extensions": [".ps1", ".psm1", ".psd1"], "extractor": ["pses", "powershell-ast"] },
    "bash":       { "extensions": [".sh", ".bash"], "extractor": "wammybash" }
  },
  "extractors": {
    "pses": {
      "type": "lsp",
      "argv": ["pwsh", "-NoLogo", "-NoProfile", "-File", "/path/to/start-pses.ps1"],
      "language_id": "powershell", "startup_timeout_s": 120
    },
    "wammybash": {
      "type": "exec",
      "argv": ["wammybash", "extract", "--root", "{root}", "--list-file", "{listFile}"],
      "version_argv": ["wammybash", "version"],
      "symbols": true
    }
  },
  "paths": { "db": "{root}/.index/code.db", "peers": [] },
  "search": { "default_k": 10, "rrf_k": 60, "candidate_multiplier": 3, "min_candidates": 30,
              "path_filter_multiplier": 5, "path_filter_max": 1000, "embed_timeout_ms": 3000, "max_terms": 24,
              "include_peers": false },
  "embed": { "provider": "ollama", "model": "embeddinggemma", "enabled": true },
  "index": { "ignore": ["node_modules", "dist"], "max_file_size": 1048576,
             "auto": "edit", "auto_debounce_ms": 10000, "auto_deadline_s": 120,
             "auto_embed": false, "auto_summarize": false }
}
```

The older shape still works: a language with `command`, `args`, `env`,
`language_id` and `startup_timeout_s` is a language server (the shape of a Claude
Code plugin's `.lsp.json` entry), optionally with `"extractor": "powershell-ast"`:

```json
{ "languages": { "bash": { "command": "bash-language-server", "args": ["start"],
                           "extensions": [".sh", ".bash"], "language_id": "shellscript" } } }
```

- `languages.<name>.extractor`: one name or an ordered list. Symbols come from the
  first extractor that provides them; every extractor that provides call edges
  is run and its edges are merged. `powershell-ast` is built in (see Call graph).
- `extractors.<name>`: `type` `lsp` (argv is the server command line) or `exec`
  (argv is a program that prints JSON-lines records; `{root}`, `{listFile}` and
  `{embedded:NAME}` are replaced, any other `{...}` text is literal). Optional: `env`, `extensions` (a subset of the
  language's), `version` or `version_argv` (part of the cache key: a new version
  re-indexes the language), `command_fallbacks`, `command_env`, `timeout_s`,
  `symbols` (exec: also provides symbols; default true when it is the language's
  only extractor), `language_id`, `startup_timeout_s`, `request_timeout_s`.
  `extractors/README.md` is the full reference, including how to write an exec
  extractor.
- `embed`: providers `ollama`, `openai` (any OpenAI-compatible server) and
  `bedrock`. Embeddings are off unless `enabled` is true or a provider/model is
  given. `api_key_env` names an environment variable; keys are never printed.
  `summaries` (default `true`) also embeds the summaries (see Summaries) so that
  `search` finds code by what its summary says; `false` embeds chunks only and
  leaves summary vectors that already exist out of search. Like the rest of the
  `embed` section, a repo's own `.index/config.json` cannot set it unless the repo
  is trusted; a `repos` entry of the central file can.
- `summarize`: the model that writes the one- or two-sentence summaries of
  functions and chunks (see Summaries). Providers `ollama` (default, model
  `gemma4:e4b`), `openai` (any OpenAI-compatible server), `anthropic` (default
  model `claude-haiku-4-5`, key from `ANTHROPIC_API_KEY`) and `bedrock`; the
  provider fields (`base_url`, `model`, `api_key_env`, `region`, `profile`) work as in
  `embed`. Nothing is summarized unless `code-index summarize` or
  `code-index index --summarize` runs. Keys and their defaults (`code-index config`
  prints them):

  | key | default | meaning |
  |---|---|---|
  | `enabled` | `true` | `false` turns every summarize run off with a message |
  | `kinds` | `["function","chunk"]` | what is summarized: `function` (symbols of the kinds `function`, `method`, `constructor`, `operator`, `class`, `interface`, `struct`, `enum`, `module`, `namespace`, `package`) and `chunk` (every other chunk: a file's chunk and the chunk of any other symbol kind, such as `property`); anything else is a configuration error. `--kind` on the command line overrides it |
  | `max_tokens` | `120` | longest reply |
  | `temperature` | `0.2` | |
  | `max_input_chars` | `8000` | the input of one item (header plus source) is cut to this, keeping the first three quarters and the last quarter |
  | `max_items_per_run` | `0` (no limit) | model calls in one run; `--limit` can only lower it |
  | `max_items_per_day` | `0` = `2000` for a hosted provider, unlimited for a local one; negative = unlimited | model calls per UTC day, counted in the index across all runs |
- `paths.db`: the index database (default `{root}/.index/code.db`). A **bare name**
  (no `/` or `\`, not `~`, no `{root}`: `"myindex.sqlite"`) is a file inside the repo's
  `.index/` directory (`<root>/.index/myindex.sqlite`). Anything else is a **path**: `~` is the
  home directory, `{root}` the repo root (the placeholder the extractor `argv` uses), and a
  relative value is relative to the repo root. A bare name must be a usable file name on every
  platform (not empty, `.` or `..`, none of `< > : " | ? *` or control characters, not ending in a
  space or a dot, not a Windows device name such as `NUL`); anything else is a configuration
  error. See [Renaming or moving the database](#renaming-or-moving-the-database).
- `paths.peers`: other repo roots whose indexes `search` may also read (default none). Each entry is
  an absolute path or starts with `~/`; a relative path is a configuration error. See
  [Searching several repos](#searching-several-repos). It is honoured from the central file and from
  a `repos` entry, never from a repo's own file unless that repo is trusted. A layer that
  leaves `peers` out keeps the list of the layer below, and `"peers": []` clears it.
  `CODE_INDEX_PEERS` replaces the list.
- `search`: `default_k` (hits when `--k` is not given, default 10), `rrf_k` (the
  reciprocal-rank-fusion constant, 60), `candidate_multiplier` (3) and
  `min_candidates` (30): each search leg fetches `candidate_multiplier` times the
  hit count, but at least `min_candidates` candidates; `path_filter_multiplier`
  (5) and `path_filter_max` (1000): with `--path` the vector leg fetches that many
  times more candidates, up to the maximum, because the filter runs after the
  nearest-neighbour search; `embed_timeout_ms` (3000): how long a query waits for
  its embedding before the search falls back to full text (the route is shown as
  usual and a note says the embedder timed out; `--mode vector` fails instead);
  `max_terms` (24): the most query terms used for full-text matching (the name
  leg and the chunk leg); `include_peers` (`false`): search the `paths.peers` repos too without
  `--peers` (`--peers=false` turns it off for one call; a repo's own file cannot turn it on unless
  trusted). 0 or unset means the default; a negative value is an
  error. The BM25 column weights, the stop-word list and the minimum term lengths
  are not settings.
- `index.ignore`: `.gitignore`-style patterns on top of the `.gitignore` files
  of the workspace. `max_file_size` is in bytes. `index.secret_ignore` replaces the built-in list of secret-file patterns (see
  Privacy and security); only the central file can set it. The `auto*` keys steer the
  automatic runs and are described under
  [Keeping the index current](#keeping-the-index-current); a manual `index` or
  `sweep` ignores them.
- Environment: `CODE_INDEX_CONFIG` (the config file's own location, the only
  setting that lives outside it), `CODE_INDEX_DB` (overrides `paths.db`; always read as a path, never as a
  name: `~` and `{root}` work, a relative value is relative to the working directory, and
  `CODE_INDEX_DB=myindex.sqlite` means `./myindex.sqlite`, unlike `paths.db`),
  `CODE_INDEX_EMBED_{PROVIDER,MODEL,BASE_URL}` and
  `CODE_INDEX_SUMMARIZE_{PROVIDER,MODEL,BASE_URL}` (override the same keys of
  `embed` and `summarize`), `CODE_INDEX_PEERS` (`paths.peers`: entries separated by the OS path-list
  separator, `:` or `;` on Windows; replaces the list from the files), `CODE_INDEX_OLLAMA` (one address for both base URLs while the provider is `ollama`; the specific `*_BASE_URL` variables win), `CODE_INDEX_AUTO` (`off`, `session` or `edit`:
  overrides `index.auto`, for one shell or one hook command),
  `CODE_INDEX_CPUPROFILE` (write a CPU profile of the run to this file; read it
  with `go tool pprof -top code-index FILE`).

**Rule.** Everything is configured in this one file; the only thing outside it is
the file's own location (`CODE_INDEX_CONFIG`). Environment variables override the
file, and command-line flags (`--k`) override both. `code-index config` prints
the effective values with the defaults filled in, `_db`, the database path
for the current repo, and `_peers`, the `paths.peers` list with `~` expanded.

### Per-repo configuration

Configuration can live in one file or several, all with the same schema. Three
places are read, each decoded as the same `config` shape:

1. the top level of the central file (`~/.config/code-index/config.json`, or
   `CODE_INDEX_CONFIG`);
2. a `repos` entry of the central file, keyed by the repo root path;
3. `<repo>/.index/config.json`.

Merge order: built-in defaults, central top level, the matching `repos` entry,
the repo's own file, environment. Each step merges section by section:
`languages` per language key, `extractors` per extractor name, `embed`,
`summarize`, `search` and `index` replaced as whole sections when the file has them, and `paths`
key by key (a layer that sets only `paths.peers` keeps the `paths.db` of the layer below, and one
that sets only `paths.db` keeps its peers). Any of
the three places may be missing: central-only, repo-file-only and both work.

```json
{
  "languages": { "go": { "extensions": [".go"], "extractor": "go-lsp" } },
  "extractors": { "go-lsp": { "type": "lsp", "argv": ["gopls"] } },
  "repos": {
    "~/dev/shell-tools": {
      "trust_repo_config": true,
      "languages": { "bash": { "extensions": [".sh", ".bash"], "extractor": "wammybash" } },
      "extractors": { "wammybash": { "type": "exec", "argv": ["wammybash", "extract", "--root", "{root}", "--list-file", "{listFile}"] } },
      "index": { "ignore": ["vendor"] }
    }
  }
}
```

A `repos` entry may set `languages`, `extractors`, `index`, `paths`, `search`,
`embed`, `summarize` and `trust_repo_config`, and is fully trusted (it is in your own file), so it may
define commands. Keys are absolute paths or start with `~/`; they match the repo
root by canonical path (symlinks resolved, so `/tmp/x` and `/private/tmp/x` are one
directory; no globs). Two keys for one directory are an error. `repos` inside an
entry, and `trust_repo_config` at the top level of the central file, are errors.

`code-index config` prints the effective configuration for the current repo
only, with a `_sources` map naming the file each section came from (`default`,
a path, or `<central path>#repos.<key>`) and `_repo_config`, which says whether the
repo's own file is trusted. Notes about ignored keys go to stderr (`index`,
`sweep` and `config`).

**Trust.** `<repo>/.index/config.json` can arrive with a clone, so it may not make
`index` and `sweep` run commands or send source to a host it picked (a
`version_argv` runs on every index run, even when nothing changed). Unless the
matching central `repos` entry sets `trust_repo_config: true`, the repo's file is
read through an allowlist:

- kept: `languages.<name>.extensions`, `languages.<name>.extractor` (names),
  `language_id`, the timeouts, `index` and `search` (data only; `index.auto_embed` and
  `index.auto_summarize` are the exceptions, see below). For a language that exists in the
  central file these overlay its entry field by field, so the central command
  stays; a language that exists only in the repo file is made from these fields;
- dropped, each with a note: `extractors.<name>`, `command`/`args`/`env` of a
  language, `embed` and `summarize`, `index.auto_embed` and `index.auto_summarize`
  (a repo file cannot make automatic runs spend money or compute; `index.auto`,
  `auto_debounce_ms`, `auto_deadline_s`, `ignore` and `max_file_size` stay allowed),
  `index.secret_ignore` (a repo file cannot change which files count as secret),
  `paths.peers` and `search.include_peers` (a cloned repo cannot make the tool read other
  directories), and `paths.db` unless it is a bare file name (a repo file cannot choose where the index
  is written unless trusted: a path could point the database at any file you can write; a
  bare name such as `"myindex.sqlite"` can only name a file inside `.index/`, so it is kept,
  as long as `.index` is not a symbolic link; see
  [Renaming or moving the database](#renaming-or-moving-the-database)).

A name left pointing at an extractor defined nowhere is a validation error that
carries the fix: define it in the central file under `repos."<root>"`, or set
`repos."<root>".trust_repo_config` to true. `repos` and `trust_repo_config` in a
repo's file are ignored with a note, so a repo cannot trust itself. With the
repo trusted, its file behaves as before: it may define extractors and commands,
so trust only repositories you have read (see `extractors/README.md`, section 4).

## Renaming or moving the database

The setting is `paths.db`. Pick where it goes:

- **Central file, all repos** (`~/.config/code-index/config.json`): `"paths": {"db": "myindex.sqlite"}`.
  A bare name is a file in each repo's own `.index/` directory, so every repo gets its
  `<repo>/.index/myindex.sqlite`. A path with a separator is relative to the repo root
  (`"cache/idx.sqlite"`, `".index/other.sqlite"`), or absolute / `~/...` / `{root}/...`. An absolute
  path in the top level is the same file for every repo, so give one repo its own entry instead.
- **One repo from the central file**: `"repos": {"/abs/path/to/repo": {"paths": {"db": "..."}}}` (same
  rules; a `repos` entry replaces the top level's `paths`).
- **The repo's own `.index/config.json`**: `"paths": {"db": "myindex.sqlite"}` works with no trust
  entry, **for a bare name only** (it can only land inside `.index/`). A path, `~`, `{root}` or an
  absolute value is ignored with a note unless the repo is trusted
  (`repos."<root>".trust_repo_config: true` in the central file). The note appears on stderr, in
  `stats --brief` and `doctor`, in the probe and the automatic-run status of the mod, and in front of
  the first tool result of a Claude Code session.
- **`CODE_INDEX_DB`**: overrides all of the above for the processes that see it. It is read as a
  path, never as a name (`CODE_INDEX_DB=x.sqlite` is `./x.sqlite`, relative to the working directory).

What happens to an existing index: when `paths.db` points at a database that does not exist and the
repo has one at the default `<root>/.index/code.db`, the first command that opens the index
(`search`, `stats`, `index`, the automatic run, ...) moves it there, once, with a note, so its symbols,
call graph, vectors and summaries survive. It checkpoints the WAL and takes the run locks first, moves
`-wal`/`-shm` along if present, and creates the target directory. It refuses, leaves everything
as it was and says why when: a run holds one of the locks (`index.lock`, `auto.lock`, `embed.lock`,
`summarize.lock`), the target already exists (never overwritten), the target directory cannot
be created, the file cannot be renamed (another volume), the database is in use or not a valid
index, or it records another repo as its root. Only the default location of the same repo is ever a
source, and `CODE_INDEX_DB` never triggers a move. When both databases exist nothing is moved and `doctor`
reports the old one as orphaned. The lock and state files stay where the configured database is.

To see the effective path: `code-index config` and read `_db` (and `_sources.paths` for the file
it came from).

Behaviour change from v0.4.0: before, `"paths": {"db": "myindex.sqlite"}` meant `<repo root>/myindex.sqlite`
(untracked files in `git status`). It now means `<root>/.index/myindex.sqlite`; write `"./myindex.sqlite"`
for the old place.

## Privacy and security

**What is read.** `index` and `sweep` read the files under the repo root whose
extension belongs to a configured language, skipping `.git`, `.index`, symbolic
links, files over `max_file_size`, binary files, anything a `.gitignore` in the
tree or `index.ignore` excludes, and secret-looking files. The built-in secret
patterns (never indexed, whatever a `.gitignore` says) are: `.env`, `.env.*`,
`*.pem`, `*.key`, `id_rsa*`, `id_ed25519*`, `*.p12`, `*.pfx`, `.npmrc`, `.netrc`,
`credentials*`, `*.kdbx`, and the directories `.aws/` and `.ssh/`, matched case
insensitively. The central file can replace the list with `index.secret_ignore`
(an empty list turns it off); a repo's own file cannot. Language servers and
exec extractors you configure get the files to analyze and run as your user.

**What is stored.** Per repo, in `<repo>/.index/code.db`: file paths,
hashes, sizes, symbol names, kinds, signatures, doc comments, call edges, the
one-line summaries when you run `summarize` and, when embeddings are on, one
vector per symbol and file. It does not store file
bodies, but a signature or doc comment is source text, so keep secrets out of
comments. The wasm compile cache is in the user cache directory
(`code-index/wazero`). The global config is `~/.config/code-index/config.json`
(or `CODE_INDEX_CONFIG`). `config init` also looks for a PowerShell Editor
Services script under `~/.claude/plugins/cache` and, if it finds one, writes its
path into that config.

**What is sent, and where.** By default nothing: the starter config has
`embed.enabled: false` (provider `ollama` at `http://localhost:11434`), and
without an embedder search uses names and full text on the local database. When
you turn embeddings on, the text of each symbol chunk (kind, qualified name,
path, signature, doc comment, and the `calls:` / `called by:` lines) and each
search query go to the `embed` provider you chose: a local Ollama or any
OpenAI-compatible server at `base_url`, or AWS Bedrock with your AWS
credentials. When you run `summarize`, the source of each function or chunk goes to the
`summarize` provider you chose (a hosted one sends code off the machine). The tool makes no other network
calls; a language server or extractor you configure may make its own.

**Repo configuration is untrusted by default.** A clone can carry a
`.index/config.json`, and it can also carry a ready-made `.index/code.db`.
Unless the central file's `repos` entry for that repo sets `trust_repo_config`
(see Trust above), the repo file cannot define commands, language-server
arguments or environment, extractors, or the `embed` and `summarize` endpoints
and key variables, and cannot change the secret-file patterns; it cannot trust
itself. `show --source` only reads files that resolve inside the repo root (no
`..`, no absolute paths, no symlinks leaving it), and an index inside the repo
does not change the root. Text returned by search and show is code, comments and
docs from the repo: treat it as data, not instructions (the skill and tool
descriptions say so to the model). Report vulnerabilities as described in
`SECURITY.md`.

**Deleting the index.** Remove the repo's `.index/` directory
(`rm -rf <repo>/.index`); `index` recreates it. To remove everything else, delete
`~/.config/code-index/`, the `code-index/wazero` directory in your user cache,
the binary, and `~/.claude/skills/code-search/` if you installed the skill.

## Where the index lives

Each repo has its own database, by default at `<repo>/.index/code.db` (releases up to v0.5.0 used `.Wammy/code.sqlite`; the first command that opens such a repo renames the directory to `.index` and the file to `code.db`, once, with config.json and the side files; a `paths.db` path inside `.Wammy/` keeps that directory as it is) (`paths.db`
moves it, see Configuration). The repo root is
the nearest ancestor of the target directory (the `PATH` argument, else the
working directory) that contains `.git` (a directory, or a file in worktrees
and submodules); outside a git repo it is the directory itself. Every command
finds the database by walking up from the working directory, so `search` works
from any subdirectory. `CODE_INDEX_DB` overrides the location.

Known limit: outside a git repo, the root of a directory is found by looking for
an existing `.index/code.db`. With `paths.db` (a bare name included) or `CODE_INDEX_DB` pointing
elsewhere that marker does not exist, so from a subdirectory of a non-git
workspace the subdirectory itself becomes the root. Run `index` and the other
commands from the workspace directory there (a git repo is not affected).

- `.index/` is created with mode 0700 and never indexed.
- In a git repo, `index` appends `.index/` to the repo's `info/exclude` (the
  real git dir, also for worktrees) unless git already ignores it, and prints a
  line when it does, when the database lives under `.index/`. A database elsewhere
  inside the repo (`paths.db` such as `cache/idx.sqlite`) gets its own entries instead:
  the database file, its `-wal` and `-shm`, and the lock and state files next to it
  (`index.lock`, `auto.lock`, `auto.json`, `embed.lock`, `summarize.lock`), anchored at the
  repo root, so `git status` stays clean. A database outside the repo needs nothing.
  Only `.git/info/exclude` is written, once (entries git already ignores are not
  repeated), and `.gitignore` is never edited. `doctor` reports whether the database is ignored.
- The WAL is checkpointed on exit, so `.index` holds the database file alone
  (plus `-wal`/`-shm` while a command runs) and a cloud-synced repo is safe.
  Lock files (`index.lock`, `embed.lock`, `summarize.lock`) and the automatic-run files (`auto.lock`, `auto.json`) sit next to the database wherever it is. The wasm compile cache lives in the user cache
  directory (`code-index/wazero`), not in the repo.

## Commands

```
code-index index [PATH] [--embed] [--summarize] [--force] [--no-edges]   index a workspace (default: .)
code-index index --hook [--stdin-hook] [--event session|edit] [--status] [PATH]   automatic run (see below)
code-index sweep [--embed] [--summarize] [--force] [--no-edges]          re-index changed files, drop deleted ones
code-index summarize [TARGET] [--kind function|chunk|all] [--limit N] [--force] [--dry-run] [--quiet]
code-index chunks TARGET [--limit 20] [--json]   the indexed chunks of a symbol or file, with summaries
code-index search QUERY [--mode auto|vector|fts|hybrid] [--kind K] [--lang L] [--path SUBSTR] [--k N] [--json]
                          [--peers] [--peer DIR]...   also search paths.peers / these repos (read-only)
code-index show SYMBOL [--source] [--json]    qualified name, name or path:line
code-index callers SYMBOL [--exact] [--json]   who calls SYMBOL
code-index callees SYMBOL [--exact] [--json]   what SYMBOL calls (a file path: its top-level calls)
code-index impact SYMBOL [--depth 3] [--exact] [--json]   transitive callers
code-index impact --diff [REF] [--depth 3] [--limit N] [--exact] [--json]   impact of the symbols a git diff changes
code-index map [--limit 10] [--resolution 1.0] [--exact] [--json]   subsystem map: communities and hubs of the call graph
code-index map --report [FILE]                write the map as Markdown (default <root>/.index/MAP.md)
code-index path FROM TO [--exact] [--json]    shortest call path
code-index stats [--brief]
code-index vacuum                             checkpoint and VACUUM the database under the run locks
code-index doctor
code-index config [init [--force]]
code-index setup [--no-mod] [--no-skill] [--write-config] [--dry-run] [--binary PATH]
code-index install-skill [--dir SKILLS_DIR]
code-index install-mod [--dir DIR] [--binary PATH] [--dry-run] [--uninstall]
code-index install-hooks [--settings PATH] [--binary PATH] [--dry-run] [--uninstall] [--force]
code-index version
```

A query or symbol that starts with a dash goes after `--`, for example
`code-index search -- "-Name widget"`; everything after `--` is positional.

`search` routes by the shape of the query: a short identifier-shaped query (a name, a
path, `Verb-Noun`, `snake_case`, `camelCase`) goes to a trigram index over
names and paths; anything else goes to the vector index when embeddings exist,
and to full-text search over the symbol text otherwise. Each hit shows kind,
qualified name, `path:line`, signature, and a `[stale: ...]` marker when the
file changed since it was indexed, and the summary when it has one.

### Searching several repos

`code-index search QUERY --peers` searches the current repo and every repo listed in `paths.peers`;
`--peer DIR` (repeatable, `~/` and relative paths accepted on the command line) adds a repo for
that call only, on top of `--peers` or alone. `search.include_peers: true` makes `--peers` the
default. With neither, `search` reads the current repo only, exactly as before.

```json
{ "paths": { "peers": ["~/dev/shared-lib", "/work/api"] }, "search": { "include_peers": true } }
```

- **Finding a peer's index.** The layered configuration is evaluated for the peer's root, so its own
  `paths.db` (its `repos` entry, or a bare name in its own file) decides where its database is.
  `CODE_INDEX_DB` names the current repo's database and is not applied to peers.
- **Read-only.** A peer's database is opened read-only and nothing is created, migrated, moved or
  adopted there: no `.Wammy` to `.index` rename, no `code.sqlite` to `code.db` rename, no schema
  migration, no lock or state file, no WAL or shared-memory file. A peer that nobody has open is read
  immutable; one that another process has open is read through its existing WAL. A peer that is
  missing, has no index at the place its configuration names, has an index made by an older release
  (one that `index` would migrate), or has a write-ahead log without its shared-memory file is
  skipped with one line on stderr (`search: peer NAME skipped: ...`); the search still succeeds.
  Run `index` or `search` inside that repo once to bring it up to date. The peer's own errors during
  the search are skipped the same way; an error in the current repo is still an error.
- **Merging.** Each repo runs the usual search and returns its ranked list (`--k` hits at most). The
  lists are merged by reciprocal-rank fusion with `search.rrf_k`: a hit at rank r in its repo scores
  `1/(rrf_k + r + 1)`, so the merge interleaves the repos by rank. Raw scores are not compared,
  because they are not on one scale: depending on the route a score is a name-match rank, BM25 (which
  depends on that index's own term statistics) or a cosine similarity. A tie (the same rank in two
  repos) goes to the current repo, then to the peers in order of their canonical path, so the same
  call always gives the same list. `--k` applies to the merged list, and the shown score is the
  fused score, comparable only inside one call (`--json` keeps the repo's own score as
  `repo_score`). A hit found in two repos (two checkouts of one project) appears twice.
- **Embedding.** The query is embedded once, with the current repo's embedder, and shared by every
  index it is searched in. A peer whose index was embedded with another model or setting (its stored
  fingerprint differs) is searched without the vector leg, with a note.
- **Output.** When more than one repo was searched, text hits end with `(repo: LABEL)` and the
  `route:` line lists each repo's route; `--json` hits carry `repo` and `root`, and the result has a
  `repos` list. The label is the base name of the root, with parent directories added when two repos
  share one (`one/proj`, `two/proj`). Paths stay relative to their own repo root. If no peer could
  be searched, the output is the one of a single repo.
- **`show`, `callers` and the other commands** act on the repo of the working directory and take no
  peer option: run them with the peer as the working directory (`cd ~/dev/shared-lib && code-index
  show SYMBOL`). They open that repo's index normally, as they always do, which can migrate an old
  one.

## Keeping the index current

Two things run `code-index index --hook` for you, so the index follows your edits
without a manual `index`: the Claude Code mod, and Claude Code command hooks
written by `install-hooks`. **Use one of them, not both** (both is harmless, the
lock and the debounce make the second a cheap no-op, but it is wasted work);
`code-index doctor` has an `auto-index` line that says which one is active, and warns
when both or neither is.

- **The mod** (`install-mod`) starts the run in the background at session start and after
  a successful `Edit`, `Write` or `NotebookEdit`, without delaying the turn, and shows
  `indexing` / `building the first index` / `indexed N files` on the status line. Its option `auto_index` (default on)
  turns that off.
- **`install-hooks`** is the same for people without the mod. It adds two entries to
  `~/.claude/settings.json` (or `$CLAUDE_CONFIG_DIR/settings.json`, or `--settings PATH`):
  `SessionStart` (matcher `startup|resume|clear`) and `PostToolUse` (matcher
  `Edit|Write|MultiEdit|NotebookEdit`), each a command hook `<absolute binary> index --hook --stdin-hook` with
  `"timeout": 180` and `"async": true`. The edit is made in the file's text: everything else stays byte
  for byte, a repeat run changes nothing (an entry that already runs `index --hook --stdin-hook` counts as
  installed), the write is atomic and the first version is kept as `settings.json.bak-code-index`.
  `--dry-run` prints the diff and writes nothing, `--uninstall` removes only these entries, and a file
  that is not valid JSON is refused untouched.

`index --hook` is safe to fire often and from several sessions at once. It reads the
hook JSON from stdin with `--stdin-hook` (`cwd`, the event, and for an edit tool the
file path; the repo is the one that contains the edited file), takes a lock and returns
at once when another automatic or manual run holds it, prints nothing on stdout (a
SessionStart hook's stdout would reach the model; `--status` prints one line for a
caller that wants it), never prompts, and exits 0 whatever happens, with a note on
stderr (a bad `--event` or flag, or two paths, is a note and exit 0 too). The one exception is an invalid configuration (exit 1: a hook that cannot
read your config is something you should see). It refreshes a repo that has an index and, with
`index.auto_create` on (the default), builds the first index of a git repo that has none, under
the guard rails below; anywhere else it does nothing. When nothing changed it is a stat of every
file, no language server starts. `index --hook --probe` prints `{"state":"indexed|will_index|none"}` for the
directory and runs nothing (the plugin uses it to decide whether to tell the model about the index).

**First index.** Only when all hold: `index.auto` is not `off` (and, for an edit, is `edit`),
`index.auto_create` is on, at least one language is configured or discovered, the repo root contains `.git`
and is not the home directory or a filesystem root, and a bounded walk (the indexer's ignore rules,
stops at the first hit, gives up after 20000 entries) finds a file of a configured language. It then makes the
database directory (nothing else in the repo), appends `.index/` to `.git/info/exclude` like a manual
`index`, and runs under the same lock, debounce and `auto_deadline_s`. An interrupted first run leaves a database that opens and
the next run completes it. It never embeds or summarizes unless `auto_embed` / `auto_summarize` are on.
A language server then runs on the repo's files, as it already did for refreshes.

| key (`index.`) | default | meaning |
| --- | --- | --- |
| `auto` | `edit` | `off`: no automatic runs; `session`: at session start only; `edit`: at session start and after file edits. `CODE_INDEX_AUTO` overrides it |
| `auto_debounce_ms` | `10000` | the least time between automatic runs of one repo, from the end of the last one. The state is `auto.json` next to the database, so it holds across processes |
| `auto_deadline_s` | `120` | wall-clock bound of one automatic run; past it the run stops, what finished is kept and the next run continues (a language server that does not answer is shut down gracefully first, which can add about 8 seconds per such server: 5 s wait for its reply, then a kill) |
| `auto_embed` | `false` | also embed pending chunks (needs `embed` configured; its daily cap applies) |
| `auto_create` | `true` | an automatic run builds the first index of a git repo that has none. `CODE_INDEX_AUTO_CREATE` (true/false) overrides it |
| `auto_summarize` | `false` | also summarize (needs `summarize.enabled`; the per-run and per-day caps and the lock apply unchanged, and a hosted provider still sends source off the machine) |

All six can be set in the central file, in a `repos` entry or in the repo's own file, and
`config` shows them. **Trust:** `auto_embed` and `auto_summarize` spend money or compute, so an
untrusted repo file cannot set them (they are dropped with a note, like `embed`); `auto` (it can only be lowered: edit to session to off; a raise is dropped with a note),
`auto_debounce_ms`, `auto_deadline_s`, `ignore` and `max_file_size` stay allowed there. `auto_create` follows one rule: an untrusted repo file may set it to `false` but cannot set it to `true` (the line is dropped with a note), so it can never override a central `false`; a trusted repo file may set either. A manual `index` and
`sweep` are not affected by any of these keys. With the mod, a trigger that arrives during a run is remembered and runs once more afterwards; with `install-hooks`, an edit that lands while a run is in progress returns on `auto.lock` and is picked up by the next trigger. An edit that arrives inside the debounce window is
not dropped: the call waits out the rest of the window (holding the lock, so other callers still
return at once) and then runs once for all of them, unless the rest is longer than
`auto_deadline_s`, in which case it skips and the next trigger catches up (the search marks the
file `[stale: modified]` meanwhile). `code-index sweep` or the `reindex` tool catches up at once.

## Summaries

`code-index summarize` asks the configured model for a one- or two-sentence summary
of each function and each chunk and stores it in the index. Only that command and
`index --summarize` (or `sweep --summarize`) call a model: `index`, `search`,
`show`, `chunks` and `stats` never do. `doctor` probes the summarizer like the embedder
(a model-listing request that carries no source code; a Bedrock summarizer is not probed, because
its probe would be a billed model request), so it shows a WARN when the provider is not running.

```
code-index summarize [TARGET] [--kind function|chunk|all] [--limit N] [--force] [--dry-run] [--quiet]
```

- `TARGET` limits the run to a file, a directory or one symbol (a qualified name, a
  name or `path:line`, resolved in that order: file, directory, symbol). Without it the
  whole index is in scope.
- `--dry-run` prints how many items of each kind are pending (new, to retry, failed
  for good, done), which provider and model would be called and the caps in
  force, and calls nothing. `--limit N` stops after N model calls. `--force`
  summarizes every item in scope again. `--quiet` prints only the final line.
- What is summarized. A function item is a symbol of a callable or container kind; the
  model gets its language, file, kind, name, signature, doc comment and source lines
  (cut to `max_input_chars`). A chunk item is a row of `chunks` that no function
  summary covers (a file's chunk, with the file's source, and the chunk of a symbol of
  another kind, such as a property); the chunk of a function is described by
  that function's summary, which `chunks` shows. The system prompt asks for one or two
  plain sentences that say what the code does, not what it is called.
- When a summary is current. Each summary is stored under a hash of the
  content it describes: for a function, its kind, qualified name, signature, doc and the hash of
  its body lines (the file, the line numbers and the rest of the file are not part of it);
  for a file's chunk, the chunk text and the hash of the file; for another
  symbol's chunk, the symbol's hash. It also records the summarizer fingerprint
  `provider|model|p1` (`p1` is the prompt version). Unchanged code is never summarized
  again, changed code is summarized again on the next run, a different provider or model
  or prompt version summarizes everything again (the old summaries are shown until
  replaced), and identical content in two places is summarized once. Because the key is the
  content, re-indexing a file (a new language server, `--force`) keeps the summaries of code
  that did not change; summaries of code that changed or was deleted are removed at the end of
  an index run. A file that changed after it was indexed is skipped (`code-index sweep` first);
  its items stay pending.
- Failures. A reply the model refused (HTTP 400 and similar), an empty reply or a bad
  response marks the item failed with the reason; failed items are tried again once on
  each later run, up to three attempts in a row, then left alone until their content or
  the summarizer changes or `--force`. A timeout is not a failure: the item stays pending.
  The run stops, with what finished stored, when the provider is unreachable or rejects
  the key, after five timeouts in a row, after five identical failures in a row, and on
  SIGINT or SIGTERM (exit code 1).
- Cost guards. `summarize.enabled: false` turns it off (`summarize` fails with a message,
  `index --summarize` prints it and carries on). `max_items_per_run` and `--limit` bound
  one run; `max_items_per_day` bounds the UTC day across runs (counted before each
  request; reaching it prints `daily cap reached` and exits 0). A lock (`summarize.lock`
  next to the database) keeps two runs from overlapping. A hosted provider (`anthropic`,
  `bedrock`, `openai` on a public URL) sends the source of what it summarizes off the
  machine: the run prints one line naming it and its URL before the first call, and
  the daily cap defaults to 2000.
- Use. `show SYMBOL` prints `summary:` and `--json` has `summary`; each `search` hit
  prints its summary under the signature and `--json` hits have `summary`; the summary
  text is full-text searchable (table `summary_fts`, with the `fts` and `hybrid` modes and the
  `fts` fallback of `auto`) and, when an embedder is configured, embedded too (below); `stats`
  counts done, pending and failed per kind, then the summary vectors (`vectors: embedded N,
  pending N, failed N`), and `doctor` reports the summarizer like the embedder and warns while
  summary vectors are pending.
- Semantic search. `index --embed` (also `sweep --embed`, and the automatic runs with
  `index.auto_embed`) embeds, after the chunks, every summary that is done, still describes a
  chunk and has no vector for the current embedder (config `embed.summaries`, default `true`).
  A vector is stored once per summary, in `summary_vec`, under the summary's content key (table
  `summary_embeds` records the key and the embed fingerprint), so a summary shared by several
  symbols or chunks is embedded once and survives a re-index like the summary itself. It is
  made again when the summary text changes, and all of them are made again when the embedder
  changes (same rule as chunk vectors); a summary the embedder refuses is parked as failed.
  The embed cost guards cover it: `embed.enabled`, the `embed.max_items_per_day` cap (chunks
  and summaries count together), and the `embed.lock` file. `search` embeds the query once and adds a leg to the
  vector search: the nearest summary vectors, mapped to the symbols and files whose chunks
  carry that summary, fused by reciprocal rank with the chunk vector leg (and, in `hybrid`
  mode, the full-text legs). The route then reads `vector+summaries` or `hybrid
  (fts+vector+summaries)`. The leg is left out silently when no summary has a vector, when
  `embed.summaries` is false, and with the rest of the vector search when the embedder is
  off, unreachable or slower than `search.embed_timeout_ms`. A database made by an earlier
  release opens as it is (the table is added on open) and only the summaries are embedded on
  the next `index --embed`; no chunk is re-embedded.
- `code-index chunks TARGET [--limit N] [--json]` prints the indexed chunks of a symbol,
  a file or `path:line`: kind, name, file and line range, the text that is embedded and
  searched, and the summary. A file lists its own chunk first, then one per symbol. At
  most 20 chunks by default (200 at most), each text cut at 2,000 characters; a note says
  when the list was cut.

## Call graph

`index` and `sweep` also build call edges (skip with `--no-edges`). Every
extractor that provides edges contributes; each edge records which kind of
extractor saw it (`source`), how sure it is (`confidence`) and why (`reason`):

- **Language servers** (`lsp` extractors). For every function and method, the
  server is asked who calls it. With `callHierarchy` (`prepareCallHierarchy`,
  `incomingCalls`) each call site is an edge with confidence `exact` and reason
  `call-hierarchy`. A server with only `textDocument/references` gives edges with
  confidence `candidate` and reason `references` (a reference is not necessarily
  a call); the declaration itself is skipped. Each edge goes from the innermost
  function, method or class that contains the site, or from the file for
  top-level code. Source `lsp`.
- **Exec extractors** (a program that prints JSON-lines records; the PowerShell
  AST extractor and `wammybash` are two). They give calls, aliases, dynamic calls,
  `dot_sources` / `imports` edges between files and `invokes` edges (one file
  running another as a child process). Each call says how sure the extractor is
  (`exact`, `alias`, `candidate`) and why, and may name the file the callee is
  defined in, which tells two functions of the same name apart. Source `ast`.
  - `powershell-ast` (built in; name it in `extractor`) runs one PowerShell
    (`pwsh`, or Windows PowerShell 5.1 `powershell` when `pwsh` is absent;
    `CODE_INDEX_POWERSHELL` overrides the interpreter) over the `.ps1` and `.psm1`
    files with the PowerShell parser. It adds calls through aliases (`Set-Alias`,
    `New-Alias`, `[Alias()]`; confidence `alias`, the alias becomes a symbol of
    kind `alias` with an `alias_of` edge), dynamic calls (`& $var`,
    `Invoke-Expression`; confidence `dynamic`, the expression text is kept) and
    the file edges. It names a callee only, so a name that resolves to a workspace
    function or alias becomes an edge; Get-Process, Write-Host and other
    built-ins are not stored.
  - `wammybash` (bash) names the file of every callee and says why: `direct`,
    `alias`, `variable-constant` (`"$cmd"` where `cmd=build_release`),
    `string-eval` (`eval "build_release y"`), with confidence `exact`, `alias` or
    `candidate`. A function that exists in two files is attributed to the right
    one.
  - A missing command is skipped with one note.

When both kinds report the same call site the row has source `lsp+ast`, and the
stronger confidence wins (`exact`, then `alias`, then `candidate`), so a
PowerShell call found by the server (`candidate`) and by the AST extractor
(`exact`) reads `[lsp+ast exact]`. When an exec extractor names the callee's file,
a server edge at that site that goes elsewhere is dropped.

Edges of a language are recomputed whenever one of its files changed or was
deleted (all of them, not only the changed files: a change moves symbol ids and
who calls whom), once after `--no-edges`, and in full (the language is re-indexed)
when an extractor's command line or version changed. Chunk text gains `calls:` and
`called by:` lines; only chunks whose text changed are re-embedded. Re-indexing a file
(`--force`, a changed extractor) rewrites its chunks under new ids but keeps the vector of every
chunk whose final text (links lines included) and embedder fingerprint are unchanged: the vectors
wait in a `vec_stash` table during the run, go back to the matching new chunk once the links are
computed, and the table is emptied at the end of the run. A file that fails keeps its stashed
vectors for the retry. The stash is on disk (a copy of the re-indexed files' vectors, for the
length of the run), not in memory.

```
$ code-index callers Get-Widget
lib.ps1:10  Invoke-Helper  [lsp+ast exact] [exact]
main.ps1:3  main.ps1 (top level)  [lsp+ast exact] [exact]
main.ps1:4  main.ps1 (top level) (via gw)  [ast alias] [inferred]

$ code-index callers lib/util.sh:4        # build_release; the bare name is ambiguous
dyn.sh:4  dyn.sh (top level)  [ast exact direct] [exact]
main.sh:6  deploy  [ast exact direct] [exact]
main.sh:7  deploy (via build_release)  [ast alias alias] [inferred]
main.sh:9  deploy  [ast candidate variable-constant] [inferred]
main.sh:10  deploy  [ast candidate string-eval] [inferred]
```

The first tag is `[source confidence]`, or `[source confidence reason]` when the
extractor gave a reason. The second is the **provenance** of the edge: how its
destination was found.

- `exact`: resolved precisely: a language server's call hierarchy or references lookup
  (so a references-only server's edge is `[lsp candidate references] [exact]`: the
  server knows which symbol the site refers to, `candidate` only says a reference is not
  necessarily a call), or an extractor that named the callee's definition (a `call` with
  `to` and resolution `exact`), or a file edge (`dot_sources`, `imports`, `invokes`) whose
  path the extractor gave in full.
- `inferred`: matched by name, alias or any other heuristic: a name-only call (so every
  PowerShell AST call), a call through an alias, an `alias_of` edge, a `dynamic` call,
  a call the extractor marked `candidate`, a relative dot-source path or a bare module
  name. When the code cannot tell, it says `inferred`.
- `unknown`: an edge an exec extractor wrote before provenance existed. It shows as
  `[unknown]`, ranks below `inferred`, and is rewritten with a real value when a file of
  its language is indexed again (a changed file or `index --force`); adding the column
  forces no re-index. Edges a language server wrote before then are marked `exact` when
  the column is added, the same value a new index gives them.

When a server and an exec extractor report the same call site, the merged row is `exact` if
either is. An exec extractor can state its own provenance with the optional record key
`provenance` (`extractors/README.md`, 1.7).

`--exact` (on `callers`, `callees`, `impact` and `path`) follows only `exact` edges: with it,
`impact` stops walking at an edge that is not exact and `path` looks for a path made of exact
hops only. On an index that still has only `unknown` edges it finds nothing and says so.
`--json` edges carry a `provenance` field. `path` also prints the weakest hop of the path it
found (`weakest hop: [inferred] hop 2 of 3, ...`; `--json`: `weakest_provenance` and
`weakest_hop`); without `--exact` it is the shortest path, showing the most trustworthy edge
where several call sites join the same two functions.

`impact` follows callers up to `--depth` levels (default 3, cycles are followed
once); `path` prints the shortest chain of calls. `callees` accepts a file path
for the calls made at the top level of that file. `stats` shows the edge counts
by kind, source, confidence and provenance.

### Impact of a change

`code-index impact --diff [REF]` answers "what does this change break" from git. With
no REF it reads the uncommitted work of the working tree against `HEAD` (staged and
unstaged); `--diff REF` (or `--diff=REF`) compares REF with the working tree, so
`--diff main` on a branch covers committed and uncommitted work. It runs
`git diff -U0 --find-renames --relative` as a subprocess (an argument list, no
shell; a REF must name a commit and cannot start with `-`), maps the changed line
ranges to the indexed symbols, and runs the `impact` traversal (`--depth`, default 3)
for each. A line belongs to the innermost symbol that contains it, so an edit inside
a method names the method, not its class. `--limit N` lists at most N call sites per
changed symbol (the count still shows them all). Every edge carries the provenance tag and JSON edges the `provenance` field, as in `impact SYMBOL`; `--exact` follows only exact edges (the output then says so, and JSON has `exact_only`). `impact SYMBOL` is otherwise unchanged;
a SYMBOL together with `--diff` is an error (a bare word after `--diff` is read as
the REF and rejected when it is not a revision).

```
$ code-index impact --diff
impact --diff HEAD: 1 changed file(s), 1 changed symbol(s), depth 3

cycle.ps1  (modified)
  function Gamma  cycle.ps1:7-9  (5 call site(s))
    d1  cycle.ps1:5  Beta -> Gamma  [lsp candidate references] [exact]
    ...

affected files (1):
  cycle.ps1  (5 call site(s), changed)
```

Changed symbols are grouped by file, then the de-duplicated affected files close the
output. A file deleted by the diff lists its symbols as `[removed]` (found under its old
path while the index still has it, with the callers that now break); a rename is
followed to the new path. `--json` prints the same structure (`base`, `depth`, `files[]`
with `symbols[]` and their `edges`, and `affected_files[]`). Exit status: 0 when the
diff was read (a note on stderr says when there are no changes, or no changed
indexed symbol), 1 for `git is not on PATH`, `not a git repository`, a REF that is not a
revision or any other failure, 2 for a usage error. Limits: the index reflects the
working tree as of its last run. A changed file whose size or modification time
differs from what the index recorded is flagged ("changed after it was indexed") and
matched against both the old and the new line ranges; run `code-index sweep` first
for exact results. A function deleted from a file that was already re-indexed is no
longer in the index, so it cannot be named. Untracked files are not part of `git diff`
and are not read; lines outside any symbol (top-level code) are flagged, not analysed.

### Subsystem map

`code-index map` orients you in a repo from the call graph alone, without a model. It
clusters the symbols with Louvain modularity optimisation (`internal/community`,
deterministic: the same index gives the same map) over the undirected graph of
caller/callee pairs (one pair counts once, however many call sites). `--resolution F`
(default 1.0, F > 0) tunes the granularity: larger gives more and smaller communities.
Symbols of code kinds (functions, methods, classes and the like) that no call edge
touches are not forced into singleton clusters; they are grouped by directory
(`D1`, `D2`, ...).

For each community (`C1`, `C2`, largest first) the output gives a label made of the
dominant directory and the most central symbol (most links inside the community),
its size, the files it spans, its top symbols by degree (`in` = distinct callers,
`out` = distinct callees) and its strongest links to other communities (pairs
calling out of and into it). A final list shows the hubs, the most connected symbols
overall. `--limit N` (default 10, 0 = all) caps the communities, directory groups and
hubs listed. `--json` prints the same data (`communities`, `directory_groups`, `hubs` and
totals). `map --report [FILE]` writes a Markdown report instead and prints its
absolute path; the default `<root>/.index/MAP.md` is inside the index directory,
which git already ignores. Edges of every confidence and every provenance count,
including `candidate` ones from reference-based servers and `[inferred]` and `[unknown]`
ones (the first output line says "edges of every provenance"), so a noisy extractor gives
a noisier map. `--exact` builds the map from edges with provenance exact only (the line
then says "exact edges only", JSON has `exact_only`); on an index that still has only
`unknown` edges that leaves every symbol grouped by directory.

## Tests

```sh
go vet ./...
go test ./...
```

The tests use a fake language server (the test binary itself), recorded
extractor output and a fake Ollama HTTP server, so they need neither a real
language server, `wammybash` nor a network. Optional tests against the real tools:
`CODE_INDEX_REAL_WAMMYBASH=/path/to/wammybash go test ./cmd/code-index -run
TestRealWammybash`, `CODE_INDEX_REAL_LSP=gopls go test ./internal/extract -run
Real`. `go test ./internal/indexer -run '^$' -bench RunSynthetic -cpuprofile
cpu.out` profiles an index run over 2000 generated files.

## Third-party software

`THIRD_PARTY_NOTICES.md` lists the Go modules in the binary with their license
texts; `scripts/gen-notices.sh` regenerates it. `scripts/build-plugin.sh` and
`scripts/build-release.sh` ship it next to `LICENSE`.

## Smoke test

The installer is tested without a network and without a real `claude`: `cmd/code-index/setup_test.go`
runs `setup` against a fake `claude` (the test binary, with a state file) in temp `HOME`, `XDG_DATA_HOME`
and `CLAUDE_CONFIG_DIR`, and `cmd/code-index/installsh_test.go` runs `scripts/install.sh` twice that way
and asserts the second run changes nothing (not on Windows).

`scripts/smoke.sh` checks the consumer path on a clean Docker image that has
only Claude Code: add this repo as a marketplace, install the
`code-index-search` plugin, and, when `ANTHROPIC_API_KEY` or
`CLAUDE_CODE_OAUTH_TOKEN` is set, call the search tool through `claude -p`.

## License

MIT, see `LICENSE`.
