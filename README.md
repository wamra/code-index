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
- **Status for dashboards.** `code-index status` prints this repository's pipeline (files, symbols, call edges, embedded, summarized, each with done, pending and failed), how many files changed on disk since the last index run, and what needs attention with the command that fixes each. `--json` prints the same as `index-status/1` JSON for the index-status plugin; `--detail` adds the language, symbol-kind and edge splits. It is read-only and makes no model call.
- **Model and search statistics.** `status` also reports, per model, what it made (done, waiting, failed and why, per day) and, once a run was measured, how fast it ran: items, seconds and the tokens the provider reported, for the chunk embeddings (`embed`), the summaries (`summarize`) and the summary vectors (`embed_summaries`). For search it reports which route answered, how long searches and query embeddings took, which legs (name, full text, body text, vector, summary vector) found the results of a search that ran several, how many searches found nothing, and how many had a result opened with `show` or `chunks` within 30 minutes. The measurements are kept in `code-metrics.jsonl` in the folder of the index database (normally `.index/`): one line per run or search, with the mode, timings and hashed result ids, never the query or any content; the file is cut in half when it passes 4 MiB. Only the repo's own index is measured, never a peer's. `CODE_INDEX_METRICS=off` turns the measuring off. An opened result is counted only when it is opened with `show` or `chunks`, so that figure is a lower bound.
- **Capacity preset.** The top-level `preset` key (`auto`, the default, `lite`, `standard`, `full` or `custom`; `CODE_INDEX_PRESET` overrides it) sets defaults for the keys that nothing else sets: `auto` measures this machine's RAM and CPU count (no model call) and picks `lite` below 16 GiB RAM or 8 CPUs, `full` from 32 GiB and 10 CPUs, else `standard`. `lite` switches summaries off by default (`summarize.enabled` and `index.auto_summarize` false), `standard` and `full` give a manual `summarize` run a time budget of 10 and 30 minutes (`summarize.budget_s`, or `--budget DURATION` for one run, 0 = no limit). `custom` uses only config.json and the built-in defaults. An explicit key in any config layer, an environment variable or a flag always wins; files are never rewritten; a repo's own untrusted file cannot set `preset`. `code-index config`, `doctor` and `status` show the preset (`auto -> lite (11.7 GiB RAM, 8 CPUs)`, with the source in brackets such as `[env CODE_INDEX_PRESET]`, `[config]` or `[plugin option]` when it did not come from the default) and which values came from it; `status` also has a `summaries` check (`on`, `off (preset lite)` or `off (config)`) so a dashboard can hide the summarize backlog. `summarize` also stops, before calling the model, while chunks wait to be embedded and embedding is on (`code-index index --embed` drains them; `--ignore-backlog` overrides), and an automatic run records a summarize that the deadline cut or the backlog skipped.
- **Dashboard commands.** `status --json` also lists the jobs that run now (`running`: index, auto, embed, summarize), found by trying the lock files in `.index/` and releasing each at once. `search QUERY --json --explain` adds an `explain` object (`search-explain/1`): the route and why, the time and row counts of each stage (route, query embedding, each leg, rank fusion, loading rows), each leg's rank and own score (bm25, L2 distance) for the hits and for up to 200 candidates, the cosine of the hits to the query and to each other, and whether the stored vectors are unit length; `--explain-terms` also embeds each query term on its own and gives its cosine to the hits. Hits carry a `key` (`path::qualified_name`, the path for a file, `path:first-last` for a window of body text). An explained search is not written to the statistics log, and with `--peers` only the current repo is explained. `vectors --json [--limit N] [--dims D]` (`vectors/1`) exports an evenly spread sample of the stored chunk vectors (default 20000, at most 200000) reduced by PCA to 2 to 32 dimensions, with the language, symbol kind, a short label and the file date of each point; the projection basis (up to 32 components) is cached in `.index/vectors-basis.json`, fitted once on a fixed-size deterministic sample whatever `--limit` and `--dims` are (they only choose how many points and how many of its first components are exported) and refitted only when the embedder changes or the vector count moves by more than 10% from the count it was fitted at, so coordinates stay stable while the index grows slowly; `search --explain` uses its first two components to place the query and its hits in the same plane as the default map. `repos [--json]` (`repos/1`: `root`, `db`, `indexed_at`, sorted by root) lists every indexed repo from any directory: each successful `index`, `sweep` or automatic run records its repo as one file in `repos.d` beside the central config file (a failed write only warns), and entries whose database is gone are skipped. `config --json` (`config/1`) prints the effective configuration, the preset line and the settable keys with type, current value, default and source (env, repo file, central file, preset or default; `config set` writes only the keys you name, never a preset-derived value); `config set KEY=VALUE...` changes them in the central config file, for this repo (or every repo with `--global`), after validating the result, keeping the previous file as `.bak`; an empty value removes the key and an unknown key exits 2. Settable: `embed.enabled`, `embed.summaries`, `embed.model`, `summarize.enabled`, `summarize.model`, `search.default_k`, `search.rrf_k`, `search.include_peers`, `index.auto`, `index.auto_debounce_ms`, `index.auto_embed`, `index.auto_summarize`, `index.auto_deadline_s`, `index.ignore`, `index.include`, `paths.peers`. Database paths, base URLs, API key variable names, providers and trust are not.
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

## Upgrading an index from v3.1.1 or earlier

Vectors used to live in sqlite-vec (`vec0`) tables. They are plain tables now, and the first run that
writes to an older index (any `index`, `sweep` or automatic run, `summarize` or `vacuum`) converts them once, in one
transaction, copying every stored vector (nothing is embedded again) and checking the copy before it
drops the old tables. Commands that only read the index (`search`, `show`, `callers`, `callees`, `impact`, `graph`, `path`, `map`, `chunks`, `stats`, `status`, `vectors`, `doctor`) open it read-only (SQLite `mode=ro`, never `immutable`): they convert, migrate and move nothing and write nothing to the database (`search`, `show` and `chunks` only append one line to the statistics file beside it, see above; `vectors` writes only its basis cache file beside the database), and read the old vector tables as they are, as a search over a peer repo does. An index whose schema they cannot read, or that does not exist, is an error that says to run `code-index index` (the automatic run after the next edit does the upgrade too); moving a database after `paths.db` changed is also left to `index`. The converted index no longer works for vector search with v3.1.1 or earlier: those versions fail
`search` in the default, `vector` and `hybrid` modes (`--mode fts` and indexing still work), so update
every install that shares the index. During the conversion the disk needs about two and a half times the size of the vectors in free space (the copy sits in the write-ahead log and then in the file; 100,000 vectors of 768 dimensions, 340 MB, took 3 s and peaked 825 MB above the old size). The old pages stay in the file as free space, so it grows by about the size of the vectors and shrinks only after `code-index vacuum`. Another process opening the index meanwhile waits for the conversion. If the old tables are damaged and cannot be converted, writing commands say so and name the files to delete before `code-index index --embed`; the read-only commands (`search --mode fts`, `show`, `stats`) still read the index.

## License

MIT. See `LICENSE`.
