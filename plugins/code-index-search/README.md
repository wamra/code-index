# code-index-search

A Claude Code mod that puts the `code-index` binary inside the session. It gives the model seven tools and gives you one slash command.

- `search` tool: searches the current repo's code index (`<repo>/.Wammy/code.sqlite`) for functions, classes, methods and files. Filters: mode, kind, lang, path, k. `repo` points it at another repo. A hit carries its one-line summary when one has been made, and summary text is searched too.
- `show` tool: shows one symbol (kind, file and line range, signature, doc comment, summary, children), optionally with its source lines.
- `chunks` tool: lists the indexed chunks of a symbol, a file or `path:line` (the text that is embedded and searched, line range, summary); `limit` 1 to 50, default 10, and a note says when the list was cut. Read-only.
- `summarize` tool: writes the summary of ONE named symbol or file into the index. It runs `code-index summarize --limit 5` on the target, so it calls the model set in the `summarize` section of the code-index config (local Ollama by default; `anthropic`, `bedrock` and a public `openai` URL send the code off the machine) and takes seconds per item. Only items without a current summary are sent, a file has more items than the limit so a second call continues, and the config's caps apply; it fails with the CLI's message when `summarize.enabled` is false. No other tool calls a model.
- `callers` tool: who calls a symbol, from the call graph in the index. One line per call site: `path:line`, the calling function (the file path for top-level code) and `[source confidence reason]` (the reason is left out when there is none). Source is `lsp` (a language server), `ast` (an exec extractor: the PowerShell parser, wammybash) or `lsp+ast`; confidence is `exact` (a resolved call), `alias` (called through an alias, shown as `via <alias>`), `candidate` (may be the call: a server's plain reference, a bash `"$cmd"` or `eval`), `dynamic` (`& $var`, `Invoke-Expression`: the target is only known at run time) or `unresolved`; the reason says why (`call-hierarchy`, `references`, `direct`, `variable-constant`, ...).
- `callees` tool: what a function calls, in the same format. A file path lists the calls made at the top level of that file.
- `impact` tool: the transitive callers of a symbol (`depth` 1 to 10, default 3; `d1` lines are direct callers). Cycles are followed once.
- `/code <query>`: prints search hits. `/code show <symbol>` shows a symbol. `/code callers <symbol>` lists callers. `/code index` indexes or re-indexes this repo and embeds new chunks when an embedder is configured. `/code` alone prints index stats.

Setup: install the `code-index` binary and make sure it is on PATH, or set the plugin option `binary` to its full path. Semantic search needs an embedding provider in the code-index config; otherwise plain-language queries fall back to full-text search.

The model tools only read and take a `repo` parameter like `search`. The call graph exists once `code-index index` has run with edges on (the default; `--no-edges` skips them). Indexing is left to `/code index` or `code-index index`.

Install: `code-index install-mod`. The mod is embedded in the binary, so no checkout is needed. It writes the marketplace to `${XDG_DATA_HOME:-~/.local/share}/code-index/marketplace` (Windows: `%LOCALAPPDATA%\code-index\marketplace`; `--dir DIR` picks another), then runs `claude plugin marketplace add <dir>` and `claude plugin install code-index-search@code-index --config binary=<absolute path of the running executable>`. Run again after an upgrade: it refreshes the files, updates the marketplace and plugin, and saves the binary option. `--binary PATH` points the plugin at another binary, `--dry-run` prints the files and commands and changes nothing. Restart Claude Code afterwards. `scripts/install.sh` and `scripts\install.ps1` call it.

Uninstall: `code-index install-mod --uninstall` (uninstalls the plugin, removes the `code-index` marketplace and deletes the directory above). Without `claude` on PATH, `install-mod` still writes the files, prints the commands to run by hand and exits 1.

By hand from a checkout: `claude plugin marketplace add <owner>/code-index` (or a local checkout path), then `claude plugin install code-index-search@code-index`. Set the plugin option `binary` to a full path when `code-index` is not on PATH.

The `plugin` branch (built by CI from `main`) carries the six binaries, so installing from that branch needs no separate binary. `scripts/build-plugin.sh OUT` builds the same tree locally.
