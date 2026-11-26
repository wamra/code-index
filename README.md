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

It is the sibling of `session-index`,
which does the same for Claude Code chat sessions, and shares its SQLite stack
(`ncruces/go-sqlite3` + `sqlite-vec` through wazero) and its provider code.

Status: symbols, search, call graph and traversal, and on-demand summaries of functions
and chunks. Hooks and an LSP proxy are planned.

## Install

Building from source needs Go 1.27.4 or newer. Semantic search needs Ollama
with `embeddinggemma`, or another provider (see Configure). Without one, search
falls back to names and full text.

**macOS, Linux:**

```
scripts/install.sh              # builds, installs to ~/.local/bin, writes a starter config, adds the skill and the mod, runs doctor
cd <repo> && code-index index   # index a repo
```

Flags: `--bin-dir DIR`, `--no-skill`, `--no-mod`. The installer writes the global config
only when none exists.

**Windows (PowerShell):** `scripts\install.ps1` (`-BinDir`, `-NoSkill`, `-NoMod`).

**By hand:** `go build -o code-index ./cmd/code-index`, then
`code-index config init` and `code-index install-skill`.

**Release archives:** `scripts/build-release.sh` writes archives for macOS,
Linux and Windows (amd64, arm64) with checksums into `dist/`.

`code-index install-skill [--dir SKILLS_DIR]` writes the `code-search` skill to
`~/.claude/skills/code-search/SKILL.md`; it tells Claude Code when to use
`code-index search`, `show` and the call-graph commands.

**Tools inside Claude Code:** `code-index install-mod [--dir DIR] [--binary PATH] [--dry-run] [--uninstall]`
installs the `code-index-search` mod with nothing but the binary: `search`, `show`,
`callers`, `callees` and `impact` tools the model calls directly, and a `/code` command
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
scripts run `install-mod` unless `--no-mod` / `-NoMod` is given.

The binary is self-contained (no CGO).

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
  "paths": { "db": "{root}/.Wammy/code.sqlite" },
  "search": { "default_k": 10, "rrf_k": 60, "candidate_multiplier": 3, "min_candidates": 30,
              "path_filter_multiplier": 5, "path_filter_max": 1000 },
  "embed": { "provider": "ollama", "model": "embeddinggemma", "enabled": true },
  "index": { "ignore": ["node_modules", "dist"], "max_file_size": 1048576 }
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
- `paths.db`: the index database (default `{root}/.Wammy/code.sqlite`). `~` is the
  home directory, `{root}` the repo root (the placeholder the extractor `argv`
  uses), and a relative value is relative to the repo root.
- `search`: `default_k` (hits when `--k` is not given, default 10), `rrf_k` (the
  reciprocal-rank-fusion constant, 60), `candidate_multiplier` (3) and
  `min_candidates` (30): each search leg fetches `candidate_multiplier` times the
  hit count, but at least `min_candidates` candidates; `path_filter_multiplier`
  (5) and `path_filter_max` (1000): with `--path` the vector leg fetches that many
  times more candidates, up to the maximum, because the filter runs after the
  nearest-neighbour search. 0 or unset means the default; a negative value is an
  error. The BM25 column weights, the stop-word list and the minimum term lengths
  are not settings.
- `index.ignore`: `.gitignore`-style patterns on top of the `.gitignore` files
  of the workspace. `max_file_size` is in bytes.
- Environment: `CODE_INDEX_CONFIG` (the config file's own location, the only
  setting that lives outside it), `CODE_INDEX_DB` (overrides `paths.db`; `~` and
  `{root}` work, a relative value is relative to the working directory),
  `CODE_INDEX_EMBED_{PROVIDER,MODEL,BASE_URL}` and
  `CODE_INDEX_SUMMARIZE_{PROVIDER,MODEL,BASE_URL}` (override the same keys of
  `embed` and `summarize`),
  `CODE_INDEX_CPUPROFILE` (write a CPU profile of the run to this file; read it
  with `go tool pprof -top code-index FILE`).

**Rule.** Everything is configured in this one file; the only thing outside it is
the file's own location (`CODE_INDEX_CONFIG`). Environment variables override the
file, and command-line flags (`--k`) override both. `code-index config` prints
the effective values with the defaults filled in, and `_db`, the database path
for the current repo.

### Per-repo configuration

Configuration can live in one file or several, all with the same schema. Three
places are read, each decoded as the same `config` shape:

1. the top level of the central file (`~/.config/code-index/config.json`, or
   `CODE_INDEX_CONFIG`);
2. a `repos` entry of the central file, keyed by the repo root path;
3. `<repo>/.Wammy/config.json`.

Merge order: built-in defaults, central top level, the matching `repos` entry,
the repo's own file, environment. Each step merges section by section:
`languages` per language key, `extractors` per extractor name, `paths`, `embed`,
`summarize`, `search` and `index` replaced as whole sections when the file has them. Any of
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

**Trust.** `<repo>/.Wammy/config.json` can arrive with a clone, so it may not make
`index` and `sweep` run commands or send source to a host it picked (a
`version_argv` runs on every index run, even when nothing changed). Unless the
matching central `repos` entry sets `trust_repo_config: true`, the repo's file is
read through an allowlist:

- kept: `languages.<name>.extensions`, `languages.<name>.extractor` (names),
  `language_id`, the timeouts, `index` and `search` (data only). For a language that exists in the
  central file these overlay its entry field by field, so the central command
  stays; a language that exists only in the repo file is made from these fields;
- dropped, each with a note: `extractors.<name>`, `command`/`args`/`env` of a
  language, `embed` and `summarize`, and `paths` (a repo file cannot choose where
  the index is written unless trusted: it could point the database at any file
  you can write).

A name left pointing at an extractor defined nowhere is a validation error that
carries the fix: define it in the central file under `repos."<root>"`, or set
`repos."<root>".trust_repo_config` to true. `repos` and `trust_repo_config` in a
repo's file are ignored with a note, so a repo cannot trust itself. With the
repo trusted, its file behaves as before: it may define extractors and commands,
so trust only repositories you have read (see `extractors/README.md`, section 4).

## Where the index lives

Each repo has its own database, by default at `<repo>/.Wammy/code.sqlite` (`paths.db`
moves it, see Configuration). The repo root is
the nearest ancestor of the target directory (the `PATH` argument, else the
working directory) that contains `.git` (a directory, or a file in worktrees
and submodules); outside a git repo it is the directory itself. Every command
finds the database by walking up from the working directory, so `search` works
from any subdirectory. `CODE_INDEX_DB` overrides the location.

Known limit: outside a git repo, the root of a directory is found by looking for
an existing `.Wammy/code.sqlite`. With `paths.db` or `CODE_INDEX_DB` pointing
elsewhere that marker does not exist, so from a subdirectory of a non-git
workspace the subdirectory itself becomes the root. Run `index` and the other
commands from the workspace directory there (a git repo is not affected).

- `.Wammy/` is created with mode 0700 and never indexed.
- In a git repo, `index` appends `.Wammy/` to the repo's `info/exclude` (the
  real git dir, also for worktrees) unless git already ignores it, and prints a
  line when it does, but only when the database lives under `.Wammy/`; with
  `paths.db` or `CODE_INDEX_DB` elsewhere nothing is added. `.gitignore` is never
  edited. `doctor` reports whether `.Wammy/` is ignored (or that the database is
  not under it).
- The WAL is checkpointed on exit, so `.Wammy` holds the database file alone
  (plus `-wal`/`-shm` while a command runs) and a cloud-synced repo is safe.
  Lock files (`index.lock`, `embed.lock`, `summarize.lock`) sit next to the database wherever it is. The wasm compile cache lives in the user cache
  directory (`code-index/wazero`), not in the repo.

## Commands

```
code-index index [PATH] [--embed] [--summarize] [--force] [--no-edges]   index a workspace (default: .)
code-index sweep [--embed] [--summarize] [--force] [--no-edges]          re-index changed files, drop deleted ones
code-index summarize [TARGET] [--kind function|chunk|all] [--limit N] [--force] [--dry-run] [--quiet]
code-index chunks TARGET [--limit 20] [--json]   the indexed chunks of a symbol or file, with summaries
code-index search QUERY [--mode auto|vector|fts|hybrid] [--kind K] [--lang L] [--path SUBSTR] [--k N] [--json]
code-index show SYMBOL [--source] [--json]    qualified name, name or path:line
code-index callers SYMBOL [--json]            who calls SYMBOL
code-index callees SYMBOL [--json]            what SYMBOL calls (a file path: its top-level calls)
code-index impact SYMBOL [--depth 3] [--json] transitive callers
code-index path FROM TO [--json]              shortest call path
code-index stats
code-index doctor
code-index config [init [--force]]
code-index install-skill [--dir SKILLS_DIR]
code-index install-mod [--dir DIR] [--binary PATH] [--dry-run] [--uninstall]
code-index version
```

`search` routes like session-index: a short identifier-shaped query (a name, a
path, `Verb-Noun`, `snake_case`, `camelCase`) goes to a trigram index over
names and paths; anything else goes to the vector index when embeddings exist,
and to full-text search over the symbol text otherwise. Each hit shows kind,
qualified name, `path:line`, signature, and a `[stale: ...]` marker when the
file changed since it was indexed, and the summary when it has one.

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
  `fts` fallback of `auto`; it is not embedded); `stats` counts done, pending and failed per
  kind and `doctor` reports the summarizer like the embedder.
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
`called by:` lines; only chunks whose text changed are re-embedded.

```
$ code-index callers Get-Widget
lib.ps1:10  Invoke-Helper  [lsp+ast exact]
main.ps1:3  main.ps1 (top level)  [lsp+ast exact]
main.ps1:4  main.ps1 (top level) (via gw)  [ast alias]

$ code-index callers lib/util.sh:4        # build_release; the bare name is ambiguous
dyn.sh:4  dyn.sh (top level)  [ast exact direct]
main.sh:6  deploy  [ast exact direct]
main.sh:7  deploy (via build_release)  [ast alias alias]
main.sh:9  deploy  [ast candidate variable-constant]
main.sh:10  deploy  [ast candidate string-eval]
```

The tag is `[source confidence]`, or `[source confidence reason]` when the extractor
gave a reason.

`impact` follows callers up to `--depth` levels (default 3, cycles are followed
once); `path` prints the shortest chain of calls. `callees` accepts a file path
for the calls made at the top level of that file. `stats` shows the edge counts
by kind, source and confidence.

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

## Smoke test

`scripts/smoke.sh` checks the consumer path on a clean Docker image that has
only Claude Code: add this repo as a marketplace, install the
`code-index-search` plugin, and, when `ANTHROPIC_API_KEY` or
`CLAUDE_CODE_OAUTH_TOKEN` is set, call the search tool through `claude -p`.

## License

MIT, see `LICENSE`.
