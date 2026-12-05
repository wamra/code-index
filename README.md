# code-index

A code index for Claude Code. Claude looks up symbols, callers and the impact of a change in a local
index instead of grepping and reading whole files: faster answers, far fewer tokens.

## Highlights

- **Fewer tokens.** About 13× fewer bytes than grep plus file reads on the 31-question benchmark in
  `bench/`. For vague, concept-style questions grep still wins, and Claude falls back to it.
- **Exact answers.** Callers, callees, the impact of a diff, call paths and a one-screen map of the
  architecture (`/code map`, `/code diff`). Every call edge is labelled `exact`, `inferred` or `unknown`.
- **Zero setup.** The index builds and refreshes itself in the background. It works without a model and uses a local Ollama with `embeddinggemma`
  for search by meaning when one is running. Glob and regex file patterns scope what is indexed and searched.
- **Private.** One SQLite file in the repo's `.index/`, ignored by git. Nothing leaves your machine
  unless you configure a hosted embedder or summarizer. Ollama cloud models, which a local Ollama
  forwards to a hosted service (tag `cloud` or `-cloud`, or reported as remote), are refused.
- **Any language.** Language servers or your own extractors. macOS, Linux and Windows, Intel and Arm,
  with the binaries bundled.

## Install

Requires Claude Code v2.1.287 or later (the plugin is a hooks module).

```
claude plugin marketplace add wamra/wammy-plugins
claude plugin install code-index@wammy-plugins
```

Restart Claude Code and open a git repo. If you installed `code-index-search` earlier,
uninstall it and install `code-index`.

```
claude plugin marketplace update wammy-plugins && claude plugin update code-index@wammy-plugins
claude plugin disable code-index@wammy-plugins
claude plugin uninstall code-index@wammy-plugins
```

Settings are optional: `claude plugin configure code-index@wammy-plugins`. Updating or
uninstalling never touches your indexes.

## License

MIT. See `LICENSE`.
