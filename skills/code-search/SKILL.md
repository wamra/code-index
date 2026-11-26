---
name: code-search
description: Search the symbols (functions, classes, methods, files) of the current repo with its code-index, and walk its call graph (callers, callees, impact, call path). Use when asked where something is defined, which function does X, who calls a function, what breaks if it changes, or to find code by name or by what it does, in a repo that has .Wammy/code.sqlite (or one worth indexing), before falling back to grep.
---

# code-search

`code-index` keeps one SQLite index per repo at `<repo>/.Wammy/code.sqlite`, built from the repo's extractors (language servers, or programs such as `wammybash` for bash): every symbol with its kind, qualified name, `path:line`, signature and doc comment. Commands find the repo by walking up from the working directory to the nearest `.git`.

## Is there an index?

If `.Wammy/code.sqlite` exists at the repo root, use it. If it does not, tell the user and offer to build one:

```
code-index index          # indexes the repo of the working directory
```

`index` needs an extractor for each language, listed in `~/.config/code-index/config.json` (`code-index config init` writes entries for the language servers and `wammybash` found on PATH; `code-index config` shows the effective configuration). `code-index doctor` checks the index, every extractor's command and the embedder.

## Search

```
code-index search "<query>" [--mode auto|vector|fts|hybrid] [--kind function|class|method|file|...] [--lang NAME] [--path SUBSTR] [--k 10] [--json]
```

- A short identifier-shaped query (`Get-Widget`, `deploy_release`, `Widgets/Widgets.psm1`) goes to a trigram index over names and paths; the definition ranks first.
- A plain-language query ("function that returns a widget by name") goes to the vector index when embeddings exist, and to full-text search over symbol text otherwise; the last line `route:` says which. `--mode fts` skips the embedder.
- Each hit shows kind, qualified name, `path:line`, signature and, when one has been made, a one-line summary (summary text is searched too). `[stale: modified]` or `[stale: deleted]` means the file changed after it was indexed; read the file before trusting the line number.

## Look at one symbol

```
code-index show <SYMBOL> [--source] [--json]
```

`SYMBOL` is a qualified name, a name, or `path:line` (the innermost symbol on that line). An ambiguous name lists the candidates; pick one by qualified name or `path:line`. `--source` prints the symbol's lines from disk.

## Chunks and summaries

```
code-index chunks TARGET [--limit 20] [--json]    the indexed chunks of a symbol, a file or path:line, with line range and summary
code-index summarize [TARGET] [--kind function|chunk|all] [--limit N] [--dry-run]
```

`show` prints a symbol's summary when it has one. `chunks` shows the text that is embedded and searched, a file's own chunk first. Summaries are written only by `summarize` (or `index --summarize`), which **calls the configured model**: local Ollama by default, but `anthropic`, `bedrock` or a public `openai` URL send the source off the machine. Run `summarize --dry-run` first to see how many items would be sent and to which model, then pass a `TARGET` (a symbol, a file or a directory) and a small `--limit` to summarize just what you need. Only code without a current summary is sent; the config's `summarize.max_items_per_run` and `max_items_per_day` cap the rest. `search`, `show`, `chunks`, `stats` and `index` without `--summarize` never call a model.

## Call graph

```
code-index callers SYMBOL [--json]          who calls SYMBOL
code-index callees SYMBOL [--json]          what SYMBOL calls (a file path: its top-level calls)
code-index impact SYMBOL [--depth 3] [--json]   transitive callers; d1 = direct callers
code-index path FROM TO [--json]            shortest call path from FROM to TO
```

`SYMBOL` resolves as in `show`. One line per call site: `path:line  name  [source confidence reason]` (the reason is left out when the extractor gave none; impact and path also show `caller -> callee`). Use `impact` before changing a function and `callers` instead of grepping for its name.

- Source: `lsp` (a language server), `ast` (an exec extractor: the PowerShell parser, `wammybash`), `lsp+ast` (both agree).
- Confidence: `exact` is a resolved call (from a language server only when it has call hierarchy); `alias` went through an alias (`via gw`); `candidate` may be the call (a server's plain reference, a bash call through `"$cmd"` or `eval`); `dynamic` is `& $var` / `Invoke-Expression`, only the expression text is known; `unresolved` is an alias whose target is not in the repo.
- Reason, when shown: why the extractor chose the edge (`call-hierarchy`, `references`, `direct`, `alias`, `variable-constant`, `string-eval`, ...). Treat `candidate` edges as leads to check, `exact` ones as facts.
- Two functions with the same name in different files: pass `path:line` to pick one (the bare name lists the candidates).
- An empty answer means no edge was recorded, not that nothing calls it: dynamic calls, other languages and files the server did not analyze are invisible. Check `code-index stats` for edge counts, and grep when it matters.
- Built-in cmdlets and external commands are not part of the graph.

## Keep it fresh

The index refreshes itself: with the Claude Code mod installed (or `code-index install-hooks`), `code-index index --hook` runs in the background at session start and after file edits, as `index.auto` in the config allows (`off`, `session`, `edit`; default `edit`). It only refreshes a repo that already has an index. `code-index doctor` shows whether the mod or the hooks are doing it. If hits are still marked stale (a repo with the automation off, or a run that hit its deadline), run:

```
code-index sweep          # re-indexes changed files, drops deleted ones
```

Add `--embed` to (re)build embeddings when an embedder is configured. `code-index stats --brief` shows how many files changed since indexing.

With the mod, the model also has native tools: `search`, `show`, `chunks`, `summarize`, `callers`, `callees`, `impact`, `path` (call path FROM TO), `status` (the brief state and staleness) and `reindex` (index the repo now; it may start language servers, so use it only when `status` shows the index stale).

## Limits

- Edges come from the language's extractors: a language server (call hierarchy, else `textDocument/references`; one request per function, so indexing a large repo takes a while) and exec extractors (the PowerShell AST extractor needs `pwsh`, `wammybash` must be on PATH; one that is missing is skipped with a note). Pass `--no-edges` to `index` or `sweep` to skip them.
- Edges are recomputed for a whole language whenever one of its files changes.
- A call site is mapped to the innermost function, method or class that contains it; a call in top-level code has the file as caller.
- A server without call hierarchy may report references that are not calls (an export list, a string); they appear as `lsp candidate references` edges.
