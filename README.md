# code-index

Your codebase, indexed for Claude Code.

code-index gives Claude a map of your repo: every symbol with its signature and docs, who calls what,
and what a change will break. Claude asks the index instead of grepping and reading whole files, so
answers arrive faster and cost far fewer tokens.

## Why

- **Finds the right place fast.** Ask where something lives, who calls it, or what a diff touches, and
  Claude gets a short, exact answer instead of a pile of file contents.
- **A fraction of the tokens.** On the 31-question benchmark shipped in `bench/`, the index answered in
  about 13 times fewer bytes than grep plus file reads. For vague, concept-style questions plain search
  still wins, so Claude keeps using it there.
- **Trust you can measure.** Every call-graph edge says how it was found (`exact`, `inferred` or
  `unknown`), and `--exact` keeps only the ones a language server confirmed.
- **Private by default.** The index is one SQLite file inside your repo, in `.index/`, ignored by git. Nothing
  leaves your machine unless you point it at a hosted embedding service yourself.
- **Works with no model at all.** Names, signatures and doc comments are searchable out of the box;
  add Ollama or another embedder when you want search by meaning.

## What you get

- Eleven tools Claude can call: `search`, `show`, `chunks`, `summarize`, `callers`, `callees`, `impact`,
  `map`, `path`, `status` and `reindex`.
- `/code` commands in the chat, including `/code map` for a one-screen picture of the architecture and
  `/code diff` for the blast radius of your uncommitted changes.
- A skill and a navigator agent that teach Claude when to reach for the index.
- A quiet hint when Claude greps for a single identifier, pointing it at the faster tool.
- The first index and every refresh happen automatically, in the background.
- Search across several related repos at once.
- Language servers and your own extractors for any language; a PowerShell extractor is included.
- macOS, Linux and Windows, Intel and Arm. The binaries are bundled with the plugin.

## Install

You need Claude Code. Two commands in a terminal:

```
claude plugin marketplace add wamra/code-index#plugin
claude plugin install code-index-search@code-index-plugin
```

Restart Claude Code and open any git repo. The index builds itself.

Or from inside Claude Code:

```
/plugin marketplace add wamra/code-index#plugin
/plugin install code-index-search@code-index-plugin
```

| | command |
| --- | --- |
| update | `claude plugin marketplace update code-index-plugin`, then `claude plugin update code-index-search@code-index-plugin` |
| disable / enable | `claude plugin disable code-index-search@code-index-plugin` / `claude plugin enable code-index-search@code-index-plugin` |
| uninstall | `claude plugin uninstall code-index-search@code-index-plugin` |

Settings are optional: run `/plugin configure code-index-search@code-index-plugin` to change them.
Updating or uninstalling the plugin never touches your indexes.

## License

MIT. See `LICENSE`.
