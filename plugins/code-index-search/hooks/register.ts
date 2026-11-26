import type { EngineInterface, Register } from 'claude-code'

const DEFAULT_BIN = 'code-index'

const SEARCH = 'mcp__code-index-search__search'
const SHOW = 'mcp__code-index-search__show'
const CALLERS = 'mcp__code-index-search__callers'
const CALLEES = 'mcp__code-index-search__callees'
const IMPACT = 'mcp__code-index-search__impact'
const CHUNKS = 'mcp__code-index-search__chunks'
const SUMMARIZE = 'mcp__code-index-search__summarize'
const PATH = 'mcp__code-index-search__path'
const STATUS = 'mcp__code-index-search__status'
const REINDEX = 'mcp__code-index-search__reindex'
const MAX_TEXT = 12000

type Hit = {
  target_kind?: string
  name?: string
  qualified_name?: string
  kind?: string
  lang?: string
  path?: string
  line?: number
  signature?: string
  doc?: string
  summary?: string
  score?: number
  stale?: boolean
}

type SearchInput = {
  query: string
  mode?: 'auto' | 'vector' | 'fts' | 'hybrid'
  kind?: string
  lang?: string
  path?: string
  k?: number
  repo?: string
}

type ShowInput = { symbol: string; source?: boolean; repo?: string }

type GraphInput = { symbol: string; depth?: number; repo?: string }

type ChunksInput = { target: string; limit?: number; repo?: string }

type SummarizeInput = { target: string; repo?: string }

type PathInput = { from: string; to: string; repo?: string }

type RepoInput = { repo?: string }

// What the engine passes to a tool.call hook of the built-in file-editing tools: the file the call writes.
type EditInput = { file_path?: string; notebook_path?: string }

const clip = (s: string, n: number) => (s.length > n ? `${s.slice(0, n)}\n[cut: ${s.length - n} more characters]` : s)

const one = (s: string | undefined, n: number) => (s ?? '').replace(/\s+/g, ' ').trim().slice(0, n)

// Flags go first and the query after "--", so a query that starts with a dash
// is never read as a flag.
function searchArgv(i: SearchInput): string[] {
  const argv = ['search', '--json', '--k', String(Math.min(Math.max(i.k ?? 10, 1), 30))]
  if (i.mode) argv.push('--mode', i.mode)
  if (i.kind) argv.push('--kind', i.kind)
  if (i.lang) argv.push('--lang', i.lang)
  if (i.path) argv.push('--path', i.path)
  argv.push('--', i.query)
  return argv
}

function formatHits(stdout: string): string {
  let parsed: { hits?: Hit[]; route?: string }
  try {
    parsed = JSON.parse(stdout)
  } catch {
    return clip(stdout.trim() || 'No output from code-index.', MAX_TEXT)
  }
  const hits = parsed.hits ?? []
  if (hits.length === 0) return 'No matching symbols or files.'
  const lines = hits.map((h, n) => {
    const where = `${h.path ?? '?'}${h.line ? `:${h.line}` : ''}`
    const what = h.target_kind === 'file' ? 'file' : `${h.kind ?? 'symbol'} ${h.qualified_name || h.name || '?'}`
    const rows = [`${n + 1}. ${what}  ${where}  score: ${(h.score ?? 0).toFixed(3)}${h.stale ? '  [file changed since indexing]' : ''}`]
    if (h.signature) rows.push(`   ${one(h.signature, 200)}`)
    if (h.doc) rows.push(`   ${one(h.doc, 200)}`)
    if (h.summary) rows.push(`   summary: ${one(h.summary, 300)}`)
    return rows.join('\n')
  })
  const route = parsed.route ? `route: ${parsed.route}\n` : ''
  return `${route}${lines.join('\n')}\n\nRead one with the show tool (qualified name, name or path:line). Paths are relative to the repo root.`
}

// "callers", "callees" and "impact" print one line per call edge:
// path:line  name  [source confidence reason]. The symbol goes after "--" like the search query.
function graphArgv(cmd: 'callers' | 'callees' | 'impact', i: GraphInput): string[] {
  const argv: string[] = [cmd]
  if (cmd === 'impact') argv.push('--depth', String(Math.min(Math.max(Math.trunc(i.depth ?? 3) || 3, 1), 10)))
  argv.push('--', i.symbol)
  return argv
}

// "chunks" takes a symbol, a file path or path:line after "--" like the other tools; the number of chunks is bounded here
// (the binary caps it at 200 and prints a note when it cut the list).
function chunksArgv(i: ChunksInput): string[] {
  const limit = Math.min(Math.max(Math.trunc(i.limit ?? 10) || 10, 1), 50)
  return ['chunks', '--limit', String(limit), '--', i.target]
}

// "summarize" is bounded to a handful of items per call: it names one symbol or file, and a file has more items than
// the limit allows, so a second call continues with the next ones.
const SUMMARIZE_LIMIT = 5

function summarizeArgv(i: SummarizeInput): string[] {
  return ['summarize', '--limit', String(SUMMARIZE_LIMIT), '--quiet', '--', i.target]
}

// "path" prints the shortest call chain from one symbol to another; both go after "--" like the other symbols.
function pathArgv(i: PathInput): string[] {
  return ['path', '--', i.from, i.to]
}

// "status" is stats --brief: counts, summaries, embedder and how many files changed since indexing.
const STATUS_ARGV = ['stats', '--brief']

// "reindex" is a plain index run of the repo: --quiet leaves the one summary line. It never embeds or summarizes.
const REINDEX_ARGV = ['index', '--quiet']
const REINDEX_TIMEOUT_MS = 300_000

const LAUNCH = 'if [ -f "$0" ]; then exec sh "$0" "$@"; fi; exit 127'

// Without a "binary" option the plugin runs its bundled launcher (bin/ next to plugin.json) and
// falls back to code-index on PATH when the launcher is absent (sh exits 127) or cannot start at
// all (for example there is no sh).
async function run($: EngineInterface, bin: string, argv: string[], repo?: string, timeoutMs = 90_000) {
  try {
    const opts = { timeoutMs, ...(repo ? { cwd: repo } : {}) }
    let r
    if (bin === DEFAULT_BIN) {
      // The existence test is explicit: a missing script makes bash exit 127 but dash exit 2.
      r = await $.process.run(['sh', '-c', LAUNCH, `${$.plugin.root}/bin/code-index`, ...argv], opts).catch(() => undefined)
      if (!r || r.exitCode === 127) r = await $.process.run([bin, ...argv], opts)
    } else {
      r = await $.process.run([bin, ...argv], opts)
    }
    if (r.exitCode !== 0) return { ok: false as const, text: clip(`code-index exited ${r.exitCode}: ${r.stderr.trim() || r.stdout.trim()}`, MAX_TEXT) }
    return { ok: true as const, text: r.stdout }
  } catch (err) {
    return { ok: false as const, text: `Could not run '${bin}': ${String(err)}. Set the code-index-search "binary" option to the executable's full path.` }
  }
}

// The automatic runs: `code-index index --hook` decides from config.json whether to do anything (index.auto, debounce,
// deadline, trust); the mod only starts it, in the background, and keeps bursts of edits from starting a process each.
const AUTO_GAP_MS = 3000
const STATUS_CLEAR_MS = 6000

// Runs argv in the background and resolves with its exit code and stdout. The launcher is tried first and
// code-index on PATH when it is absent (exit 127) or cannot start, as run() does.
async function runBackground($: EngineInterface, bin: string, argv: string[], cwd?: string) {
  const once = async (full: string[]) => {
    const child = $.process.spawn({ argv: full, ...(cwd ? { cwd } : {}) })
    let text = ''
    let r = await child.next()
    while (!r.done) {
      if (r.value.stream === 'stdout') text += r.value.text
      r = await child.next()
    }
    return { code: r.value.code, text }
  }
  if (bin !== DEFAULT_BIN) return once([bin, ...argv])
  const r = await once(['sh', '-c', LAUNCH, `${$.plugin.root}/bin/code-index`, ...argv]).catch(() => undefined)
  return !r || r.code === 127 ? once([bin, ...argv]) : r
}

// The status line shows an automatic run: "indexing" while it works, then what it did; a skip clears it at once.
function showResult($: EngineInterface, code: number | null, text: string) {
  const line = text.trim().split('\n').pop() ?? ''
  const m = /indexed (\d+) file\(s\)/.exec(line)
  if (code === 0 && (/^code-index: (deadline|failed:)/.test(line) || /, [1-9]\d* failed\b/.test(line))) $.ui.status('code-index: index is stale (the run stopped early)')
  else if (code === 0 && m && m[1] !== '0') $.ui.status(`code-index: indexed ${m[1]} file${m[1] === '1' ? '' : 's'}`)
  else if (code !== 0) $.ui.status('code-index: index may be stale (the run failed)')
  else return $.ui.status(undefined)
  void $.clock.after(STATUS_CLEAR_MS, () => $.ui.status(undefined))
}

export function autoRunner($: EngineInterface, bin: string, enabled: boolean) {
  let last = 0
  let running = false
  let pending: { event: 'session' | 'edit'; cwd?: string } | undefined
  const fire = (event: 'session' | 'edit', cwd?: string) => {
    if (!enabled) return
    if (running) {
      // a trigger during a run is not dropped: one more run follows it, so the last edits of a burst are indexed
      pending = { event, cwd }
      return
    }
    if (event === 'edit' && Date.now() - last < AUTO_GAP_MS) {
      pending = { event, cwd }
      void $.clock.after(AUTO_GAP_MS, () => {
        const p = pending
        pending = undefined
        if (p) fire(p.event, p.cwd)
      })
      return
    }
    if (event === 'edit') last = Date.now()
    running = true
    void (async () => {
      try {
        $.ui.status('code-index: indexing')
        const r = await runBackground($, bin, ['index', '--hook', '--event', event, '--status'], cwd)
        showResult($, r.code, r.text)
      } catch {
        $.ui.status(undefined) // an automatic run never surfaces an error
      } finally {
        running = false
        const p = pending
        pending = undefined
        if (p) fire('edit', p.cwd)
      }
    })()
  }
  return fire
}

const dirOf = (p: string | undefined) => (p && p.includes('/') ? p.slice(0, p.lastIndexOf('/')) || '/' : undefined)

// One handler for the three graph tools.
async function graph($: EngineInterface, bin: string, cmd: 'callers' | 'callees' | 'impact', e: unknown) {
  const i = e as GraphInput
  if (typeof i.symbol !== 'string' || i.symbol.trim() === '') return { deny: 'symbol is required.' }
  const r = await run($, bin, graphArgv(cmd, i), i.repo)
  // An empty answer is not an error: the CLI explains on stderr, which run() drops on success.
  const empty = `No ${cmd === 'callees' ? 'callees' : 'callers'} recorded for ${i.symbol}. The call graph may not be indexed: run 'code-index index' in the repo.`
  return { result: clip(r.ok ? r.text.trim() || empty : r.text, MAX_TEXT), ...(r.ok ? {} : { isError: true as const }) } as never
}

// Summarizing calls a model, one request per item, so it gets a longer timeout than the read-only tools.
const SUMMARIZE_TIMEOUT_MS = 300_000

const REPO = { type: 'string', description: 'Absolute path inside the repo to search. Default: the session directory.' } as const

export const register: Register = (on, options) => {
  const bin = String((options as { binary?: string } | undefined)?.binary || DEFAULT_BIN)
  const autoIndex = (options as { auto_index?: boolean } | undefined)?.auto_index !== false
  let auto: ReturnType<typeof autoRunner> | undefined

  on('session.start', async ($, e, next) => {
    auto = autoRunner($, bin, autoIndex)
    await $.tool.register({
      name: 'search',
      description:
        "Search the code index of the current repo (<repo>/.Wammy/code.sqlite): functions, classes, methods and files with their signatures, doc comments and, where they have been made, one-line summaries (summary text is searched too). Use it to find where something is defined or which code does a thing, before grepping. Default mode routes identifiers and paths to name search and plain-language questions to semantic search. If the repo has no index, the result says so: run 'code-index index' in the repo with Bash, then search again.",
      inputSchema: {
        type: 'object',
        properties: {
          query: { type: 'string', description: 'An identifier, a path fragment, or a plain-language description of the code.' },
          mode: { type: 'string', enum: ['auto', 'vector', 'fts', 'hybrid'], description: "Default 'auto'." },
          kind: { type: 'string', description: "Only this kind: 'function', 'class', 'method', ... or 'file'." },
          lang: { type: 'string', description: "Only this language, as named in the config, for example 'powershell'." },
          path: { type: 'string', description: 'Only files whose path contains this text.' },
          k: { type: 'number', description: 'Hits to return, 1 to 30 (default 10).' },
          repo: REPO,
        },
        required: ['query'],
      },
      isDeferred: false,
    })
    await $.tool.register({
      name: 'show',
      description:
        "Show one indexed symbol found by the search tool: kind, file and line range, signature, doc comment, the one-line summary when one has been made, and children. Pass a qualified name, a name, or path:line. Set source to also get the symbol's source lines.",
      inputSchema: {
        type: 'object',
        properties: {
          symbol: { type: 'string', description: 'Qualified name, name, or path:line.' },
          source: { type: 'boolean', description: "Also return the symbol's source lines from disk." },
          repo: REPO,
        },
        required: ['symbol'],
      },
      isDeferred: false,
    })
    await $.tool.register({
      name: 'chunks',
      description:
        "List the indexed chunks of a symbol or a file: the text that is embedded and searched (kind, name, file, signature, doc, the symbols a file contains), with line range and the summary when there is one. Pass a qualified name, a name, path:line, or a file path (the file's own chunk first, then one per symbol). Read-only; the list is bounded (default 10, at most 50, a note says when it was cut).",
      inputSchema: {
        type: 'object',
        properties: {
          target: { type: 'string', description: 'Qualified name, name, path:line, or a file path relative to the repo root.' },
          limit: { type: 'number', description: 'Chunks to return, 1 to 50 (default 10).' },
          repo: REPO,
        },
        required: ['target'],
      },
      isDeferred: false,
    })
    await $.tool.register({
      name: 'summarize',
      description:
        "Write the one-line summary of ONE named symbol or file into the code index, so later search and show results carry it. This CALLS THE CONFIGURED MODEL (the summarize section of the code-index config: local Ollama by default; a hosted provider such as anthropic, openai or bedrock sends the code of what it summarizes off the machine) and takes a few seconds per item. It is bounded to " + SUMMARIZE_LIMIT + " items per call, only items without a current summary are sent, and the config's per-run and per-day caps apply; a file has several items, so call again to continue. Fails with a message when summarize.enabled is false. Run it only when a summary is wanted; search, show and chunks never call a model.",
      inputSchema: {
        type: 'object',
        properties: {
          target: { type: 'string', description: 'Qualified name, name, path:line, or a file path relative to the repo root.' },
          repo: REPO,
        },
        required: ['target'],
      },
      isDeferred: false,
    })
    const SYMBOL = { type: 'string', description: 'Qualified name, name, or path:line. A file path means the top-level code of that file.' } as const
    await $.tool.register({
      name: 'callers',
      description:
        "List who calls a symbol, from the call graph in the code index (the language's extractors: a language server's call hierarchy or references, and exec extractors such as the PowerShell parser or wammybash). One line per call site: path:line, the calling function (or the file for top-level code), and [source confidence reason]: exact is a resolved call, alias went through an alias, candidate may be the call (check it), dynamic cannot be resolved statically; the reason says why. Use it before changing a function, instead of grepping for its name.",
      inputSchema: { type: 'object', properties: { symbol: SYMBOL, repo: REPO }, required: ['symbol'] },
      isDeferred: false,
    })
    await $.tool.register({
      name: 'callees',
      description:
        "List what a function calls, from the call graph in the code index: one line per call site with path:line, the callee and [source confidence reason]. Pass a file path to list the calls made at the top level of that file; dynamic calls (& $var, Invoke-Expression) show their expression with confidence dynamic.",
      inputSchema: { type: 'object', properties: { symbol: SYMBOL, repo: REPO }, required: ['symbol'] },
      isDeferred: false,
    })
    await $.tool.register({
      name: 'impact',
      description:
        "List the transitive callers of a symbol: everything that could be affected by changing it. One line per call edge, d1 = direct callers, d2 = their callers, and so on (default depth 3, cycles are followed once). Run it before changing a widely used function.",
      inputSchema: {
        type: 'object',
        properties: { symbol: SYMBOL, depth: { type: 'number', description: 'Caller levels to follow, 1 to 10 (default 3).' }, repo: REPO },
        required: ['symbol'],
      },
      isDeferred: false,
    })
    await $.tool.register({
      name: 'path',
      description:
        "Find the shortest call path FROM one symbol TO another in the call graph of the code index: one line per hop, so you can see how A reaches B (A calls X calls B). Pass qualified names, names or path:line. Answers that there is no path when the graph has none; the graph holds the calls the language's extractors found, so a dynamic call can hide a real path.",
      inputSchema: {
        type: 'object',
        properties: {
          from: { type: 'string', description: 'The caller end: qualified name, name, or path:line.' },
          to: { type: 'string', description: 'The callee end: qualified name, name, or path:line.' },
          repo: REPO,
        },
        required: ['from', 'to'],
      },
      isDeferred: false,
    })
    await $.tool.register({
      name: 'status',
      description:
        "Show the state of the code index of the current repo in a few lines: files, symbols, edges and chunks, summaries done and pending, the embedder, and how many indexed files changed or were deleted on disk since indexing (STALE). Read-only. Check it when search results look out of date; the index refreshes itself at session start and after edits unless automatic indexing is off.",
      inputSchema: { type: 'object', properties: { repo: REPO } },
      isDeferred: false,
    })
    await $.tool.register({
      name: 'reindex',
      description:
        "Re-index the current repo NOW (code-index index): new and changed files are read, deleted ones dropped and the call graph is rebuilt, then the one-line summary is returned. It MAY START LANGUAGE SERVERS (one per configured language, which can take tens of seconds and use memory) and is bounded to " + REINDEX_TIMEOUT_MS / 1000 + " seconds. It does not embed or summarize. Use it only when the index is stale (see the status tool) and does not refresh itself; an unchanged repo returns quickly.",
      inputSchema: { type: 'object', properties: { repo: REPO } },
      isDeferred: false,
    })
    await $.command.register({
      name: 'code',
      description:
        'Search the code index: /code <query>, /code show <symbol>, /code callers <symbol>, /code path <from> <to>, /code status, /code index to (re)index this repo, or /code alone for index stats',
      argumentHint: '[query | show <symbol> | callers <symbol> | path <from> <to> | status | index]',
    })
    auto('session', e.cwd)
    return next(e)
  })

  on('tool.call', { tool: SEARCH }, async ($, e) => {
    const i = e as unknown as SearchInput
    if (typeof i.query !== 'string' || i.query.trim() === '') return { deny: 'query is required.' }
    const r = await run($, bin, searchArgv(i), i.repo)
    return { result: r.ok ? formatHits(r.text) : r.text, ...(r.ok ? {} : { isError: true as const }) } as never
  }).catch(() => ({ deny: 'code-index-search failed unexpectedly; try the code-index command in Bash.' }))

  on('tool.call', { tool: SHOW }, async ($, e) => {
    const i = e as unknown as ShowInput
    if (typeof i.symbol !== 'string' || i.symbol.trim() === '') return { deny: 'symbol is required.' }
    const r = await run($, bin, ['show', ...(i.source ? ['--source'] : []), '--', i.symbol], i.repo)
    return { result: clip(r.text.trim() || 'No such symbol.', MAX_TEXT), ...(r.ok ? {} : { isError: true as const }) } as never
  }).catch(() => ({ deny: 'code-index-search failed unexpectedly; try the code-index command in Bash.' }))

  on('tool.call', { tool: CHUNKS }, async ($, e) => {
    const i = e as unknown as ChunksInput
    if (typeof i.target !== 'string' || i.target.trim() === '') return { deny: 'target is required.' }
    const r = await run($, bin, chunksArgv(i), i.repo)
    return { result: clip(r.text.trim() || 'No chunks.', MAX_TEXT), ...(r.ok ? {} : { isError: true as const }) } as never
  }).catch(() => ({ deny: 'code-index-search failed unexpectedly; try the code-index command in Bash.' }))

  on('tool.call', { tool: SUMMARIZE }, async ($, e) => {
    const i = e as unknown as SummarizeInput
    if (typeof i.target !== 'string' || i.target.trim() === '') return { deny: 'target is required.' }
    const r = await run($, bin, summarizeArgv(i), i.repo, SUMMARIZE_TIMEOUT_MS)
    return { result: clip(r.text.trim() || 'No output.', MAX_TEXT), ...(r.ok ? {} : { isError: true as const }) } as never
  }).catch(() => ({ deny: 'code-index-search failed unexpectedly; try the code-index command in Bash.' }))

  on('tool.call', { tool: PATH }, async ($, e) => {
    const i = e as unknown as PathInput
    if (typeof i.from !== 'string' || i.from.trim() === '' || typeof i.to !== 'string' || i.to.trim() === '') return { deny: 'from and to are required.' }
    const r = await run($, bin, pathArgv(i), i.repo)
    return { result: clip(r.ok ? r.text.trim() || `No call path from ${i.from} to ${i.to}.` : r.text, MAX_TEXT), ...(r.ok ? {} : { isError: true as const }) } as never
  }).catch(() => ({ deny: 'code-index-search failed unexpectedly; try the code-index command in Bash.' }))

  on('tool.call', { tool: STATUS }, async ($, e) => {
    const r = await run($, bin, STATUS_ARGV, (e as unknown as RepoInput).repo)
    return { result: clip(r.text.trim() || 'No output.', MAX_TEXT), ...(r.ok ? {} : { isError: true as const }) } as never
  }).catch(() => ({ deny: 'code-index-search failed unexpectedly; try the code-index command in Bash.' }))

  on('tool.call', { tool: REINDEX }, async ($, e) => {
    const r = await run($, bin, REINDEX_ARGV, (e as unknown as RepoInput).repo, REINDEX_TIMEOUT_MS)
    return { result: clip(r.text.trim() || 'No output.', MAX_TEXT), ...(r.ok ? {} : { isError: true as const }) } as never
  }).catch(() => ({ deny: 'code-index-search failed unexpectedly; try the code-index command in Bash.' }))

  // After a file-editing tool call that succeeded, start an automatic run. The tool's own result is returned unchanged,
  // whatever happens here; a failed or refused edit starts nothing. Edit, Write and NotebookEdit are the built-in tools
  // that write a file (NotebookEdit names its file notebook_path).
  const afterEdit = async (e: unknown, next: (e: never) => Promise<unknown>) => {
    const r = await next(e as never)
    try {
      const x = r as { deny?: string; isError?: boolean }
      if (!x.deny && !x.isError) {
        const i = e as EditInput
        auto?.('edit', dirOf(i.file_path ?? i.notebook_path))
      }
    } catch {
      // never fail the edit
    }
    return r as never
  }
  on('tool.call', { tool: 'Edit' }, async ($, e, next) => afterEdit(e, next as never)).catch(($, e, next) => next(e))
  on('tool.call', { tool: 'Write' }, async ($, e, next) => afterEdit(e, next as never)).catch(($, e, next) => next(e))
  on('tool.call', { tool: 'NotebookEdit' }, async ($, e, next) => afterEdit(e, next as never)).catch(($, e, next) => next(e))

  on('tool.call', { tool: CALLERS }, async ($, e) => graph($, bin, 'callers', e)).catch(() => ({ deny: 'code-index-search failed unexpectedly; try the code-index command in Bash.' }))
  on('tool.call', { tool: CALLEES }, async ($, e) => graph($, bin, 'callees', e)).catch(() => ({ deny: 'code-index-search failed unexpectedly; try the code-index command in Bash.' }))
  on('tool.call', { tool: IMPACT }, async ($, e) => graph($, bin, 'impact', e)).catch(() => ({ deny: 'code-index-search failed unexpectedly; try the code-index command in Bash.' }))

  on('command.run', { command: 'code' }, async ($, e) => {
    const args = e.args.trim()
    if (args === '') {
      const r = await run($, bin, ['stats'])
      return { text: clip(r.text.trim() || 'No output.', MAX_TEXT) }
    }
    if (args === 'status') {
      const r = await run($, bin, STATUS_ARGV)
      return { text: clip(r.text.trim() || 'No output.', MAX_TEXT) }
    }
    const p = /^path\s+(\S+)\s+(\S+)$/.exec(args)
    if (p) {
      const r = await run($, bin, pathArgv({ from: p[1] ?? '', to: p[2] ?? '' }))
      return { text: clip(r.text.trim() || 'No call path.', MAX_TEXT) }
    }
    if (args === 'index') {
      // --embed is a no-op with a note when no embedder is configured.
      const r = await run($, bin, ['index', '--embed'], undefined, 600_000)
      return { text: clip(r.text.trim() || 'No output.', MAX_TEXT) }
    }
    const m = /^show\s+(.+)$/.exec(args)
    if (m) {
      const r = await run($, bin, ['show', '--', m[1] ?? ''])
      return { text: clip(r.text.trim() || 'No such symbol.', MAX_TEXT) }
    }
    const c = /^callers\s+(.+)$/.exec(args)
    if (c) {
      const r = await run($, bin, graphArgv('callers', { symbol: c[1] ?? '' }))
      return { text: clip(r.text.trim() || 'No callers recorded.', MAX_TEXT) }
    }
    const r = await run($, bin, searchArgv({ query: args }))
    return { text: r.ok ? formatHits(r.text) : r.text }
  })
}
