import { expect, test } from 'claude-code/testing'

const HITS = JSON.stringify({
  hits: [
    {
      target_kind: 'symbol',
      name: 'Get-Widget',
      qualified_name: 'Get-Widget',
      kind: 'function',
      lang: 'powershell',
      path: 'Widgets/Widgets.psm1',
      line: 6,
      signature: 'function Get-Widget ()',
      score: 3.19,
    },
  ],
  route: 'name',
})

const OK = (stdout: string) => ({ value: { exitCode: 0, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false } })

test('the search tool runs the binary with --json, puts the query after -- and formats hits', async ($, on) => {
  let seen: readonly string[] = []
  let cwd: string | undefined
  on('process.run', (_, e) => {
    seen = e.argv
    cwd = e.init?.cwd
    return OK(HITS)
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__code-index-search__search', query: '-Name widget', kind: 'function', k: 3, repo: '/work/repo' })
  expect(seen[0]).toBe('sh')
  expect(seen[1]).toBe('-c')
  expect(seen[3]).toMatch(/\/bin\/code-index$/)
  expect(seen.slice(4)).toEqual(['search', '--json', '--k', '3', '--kind', 'function', '--', '-Name widget'])
  expect(cwd).toBe('/work/repo')
  const text = String((out as { result?: unknown }).result)
  expect(text).toContain('function Get-Widget  Widgets/Widgets.psm1:6')
  expect(text).toContain('route: name')
})

test('the show tool passes --source and the symbol after --', async ($, on) => {
  let seen: readonly string[] = []
  on('process.run', (_, e) => {
    seen = e.argv
    return OK('function Get-Widget\n  file: Widgets/Widgets.psm1:6-16')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__code-index-search__show', symbol: 'lib.ps1:5', source: true })
  expect(seen[0]).toBe('sh')
  expect(seen.slice(4)).toEqual(['show', '--source', '--', 'lib.ps1:5'])
  expect(String((out as { result?: unknown }).result)).toContain('Widgets/Widgets.psm1:6-16')
})

test('an empty query is refused and a failing binary is an error result', async ($, on) => {
  on('process.run', () => ({ value: { exitCode: 1, stdout: '', stderr: 'search: no index for /work/repo; run `code-index index`', isStdoutTruncated: false, isStderrTruncated: false } }))
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const empty = await $.tool.call({ tool: 'mcp__code-index-search__search', query: ' ' })
  expect((empty as { deny?: string }).deny).toBeDefined()
  const bad = await $.tool.call({ tool: 'mcp__code-index-search__search', query: 'x' })
  expect(JSON.stringify(bad)).toContain('no index')
})

test('without the bundled launcher (sh exits 127) it falls back to code-index on PATH', async ($, on) => {
  const calls: string[] = []
  on('process.run', (_, e) => {
    calls.push(e.argv[0] ?? '')
    return e.argv[0] === 'sh'
      ? { value: { exitCode: 127, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
      : OK('function Get-Widget\n  file: Widgets/Widgets.psm1:6-16')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__code-index-search__show', symbol: 'lib.ps1:5' })
  expect(calls).toEqual(['sh', 'code-index'])
  expect(String((out as { result?: unknown }).result)).toContain('Widgets/Widgets.psm1:6-16')
})

test('callers, callees and impact run the matching subcommand with the symbol after --', async ($, on) => {
  const seen: (readonly string[])[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK('lib.ps1:10  Invoke-Helper  [lsp+ast exact]')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const callers = await $.tool.call({ tool: 'mcp__code-index-search__callers', symbol: 'Get-Widget', repo: '/work/repo' })
  expect(String((callers as { result?: unknown }).result)).toContain('lib.ps1:10  Invoke-Helper  [lsp+ast exact]')
  await $.tool.call({ tool: 'mcp__code-index-search__callees', symbol: '-Name' })
  await $.tool.call({ tool: 'mcp__code-index-search__impact', symbol: 'Get-Widget', depth: 99 })
  await $.tool.call({ tool: 'mcp__code-index-search__impact', symbol: 'Get-Widget' })
  expect(seen).toEqual([
    ['callers', '--', 'Get-Widget'],
    ['callees', '--', '-Name'],
    ['impact', '--depth', '10', '--', 'Get-Widget'],
    ['impact', '--depth', '3', '--', 'Get-Widget'],
  ])
  const none = await $.tool.call({ tool: 'mcp__code-index-search__callers', symbol: '' })
  expect((none as { deny?: string }).deny).toBeDefined()
})

test('an empty callers answer explains itself and an error is an error result', async ($, on) => {
  let fail = false
  on('process.run', () => (fail ? { value: { exitCode: 1, stdout: '', stderr: 'callers: no symbol matches "x"', isStdoutTruncated: false, isStderrTruncated: false } } : OK('')))
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const empty = await $.tool.call({ tool: 'mcp__code-index-search__callers', symbol: 'Lone' })
  expect(String((empty as { result?: unknown }).result)).toContain('No callers recorded for Lone')
  fail = true
  const bad = await $.tool.call({ tool: 'mcp__code-index-search__callers', symbol: 'x' })
  expect(JSON.stringify(bad)).toContain('no symbol matches')
})

test('/code callers <symbol> runs callers and prints its lines', async ($, on) => {
  let seen: readonly string[] = []
  on('process.run', (_, e) => {
    seen = e.argv.slice(4)
    return OK('main.ps1:3  main.ps1 (top level)  [lsp+ast exact]')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.command.run({ command: 'code', args: 'callers Get-Widget' } as never)
  expect(seen).toEqual(['callers', '--', 'Get-Widget'])
  expect(String((out as { text?: unknown }).text)).toContain('main.ps1:3  main.ps1 (top level)')
})

test('when sh cannot start at all (no sh on the machine) it falls back to code-index on PATH', async ($, on) => {
  const calls: string[] = []
  on('process.run', (_, e) => {
    calls.push(e.argv[0] ?? '')
    if (e.argv[0] === 'sh') throw new Error('spawn sh ENOENT')
    return OK('function Get-Widget\n  file: Widgets/Widgets.psm1:6-16')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__code-index-search__show', symbol: 'lib.ps1:5' })
  expect(calls).toEqual(['sh', 'code-index'])
  expect(String((out as { result?: unknown }).result)).toContain('Widgets/Widgets.psm1:6-16')
})

test('search hits show their summary and the summary tool path is not run by search', async ($, on) => {
  const seen: (readonly string[])[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK(
      JSON.stringify({
        hits: [
          { target_kind: 'symbol', qualified_name: 'Get-Widget', kind: 'function', path: 'Widgets/Widgets.psm1', line: 6, signature: 'function Get-Widget', summary: 'Looks a widget up by name\nand returns it.', score: 1 },
          { target_kind: 'file', path: 'lib.ps1', line: 1, score: 0.5 },
        ],
        route: 'name',
      }),
    )
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__code-index-search__search', query: 'widget' })
  const text = String((out as { result?: unknown }).result)
  expect(text).toContain('   summary: Looks a widget up by name and returns it.')
  expect(text.split('\n').filter((l) => l.includes('summary:')).length).toBe(1)
  expect(seen.length).toBe(1)
  expect(seen[0]?.[0]).toBe('search')
})

test('the chunks tool bounds the limit and puts the target after --', async ($, on) => {
  const seen: (readonly string[])[] = []
  const cwds: (string | undefined)[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    cwds.push(e.init?.cwd)
    return OK('chunk 1  function Get-Widget  Widgets/Widgets.psm1:6-16\nsummary: Looks a widget up.\ntext:\n  function Get-Widget')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__code-index-search__chunks', target: '-Name', limit: 500, repo: '/work/repo' })
  await $.tool.call({ tool: 'mcp__code-index-search__chunks', target: 'lib.ps1' })
  await $.tool.call({ tool: 'mcp__code-index-search__chunks', target: 'lib.ps1', limit: 0 })
  expect(seen).toEqual([
    ['chunks', '--limit', '50', '--', '-Name'],
    ['chunks', '--limit', '10', '--', 'lib.ps1'],
    ['chunks', '--limit', '10', '--', 'lib.ps1'],
  ])
  expect(cwds[0]).toBe('/work/repo')
  expect(String((out as { result?: unknown }).result)).toContain('summary: Looks a widget up.')
  const none = await $.tool.call({ tool: 'mcp__code-index-search__chunks', target: ' ' })
  expect((none as { deny?: string }).deny).toBeDefined()
})

test('the summarize tool runs one bounded summarize of the named target, with a long timeout, and reports failures', async ($, on) => {
  const seen: (readonly string[])[] = []
  let timeout: number | undefined
  let fail = false
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    timeout = e.init?.timeoutMs
    return fail
      ? { value: { exitCode: 1, stdout: '', stderr: 'summarize: disabled (summarize.enabled is false in /home/user/.config/code-index/config.json); no model was called', isStdoutTruncated: false, isStderrTruncated: false } }
      : OK('summarized 1 function(s) and 0 chunk(s) with ollama|gemma4:e4b|p1\n')
  })
  const registered: { name?: string; description?: string }[] = []
  on('tool.register', (_, e) => {
    registered.push(e as never)
    return { value: { tool: 'x' } }
  })
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const tool = registered.find((t) => t.name === 'summarize')
  expect(tool?.description).toContain('CALLS THE CONFIGURED MODEL')
  expect(registered.map((t) => t.name)).toEqual(['search', 'show', 'chunks', 'summarize', 'callers', 'callees', 'impact', 'path', 'status', 'reindex'])

  const ok = await $.tool.call({ tool: 'mcp__code-index-search__summarize', target: 'Get-Widget', repo: '/work/repo' })
  expect(seen).toEqual([['summarize', '--limit', '5', '--quiet', '--', 'Get-Widget']])
  expect(timeout).toBeGreaterThan(90_000)
  expect(String((ok as { result?: unknown }).result)).toContain('summarized 1 function(s)')
  fail = true
  const bad = await $.tool.call({ tool: 'mcp__code-index-search__summarize', target: 'lib.ps1' })
  expect(JSON.stringify(bad)).toContain('summarize.enabled is false')
  expect((bad as { isError?: boolean }).isError).toBe(true)
  const none = await $.tool.call({ tool: 'mcp__code-index-search__summarize', target: '' })
  expect((none as { deny?: string }).deny).toBeDefined()
})

// The automatic runs. process.spawn is answered by a generator that records the call and yields stdout.
type Spawn = { argv: readonly string[]; cwd?: string }
const INDEXED = 'code-index: indexed 2 file(s), 3 unchanged, 0 deleted, 0 failed (40ms)\n'

function autoKit(on: (...a: never[]) => unknown, o: { stdout?: string; code?: number; timers?: (() => unknown)[]; gate?: Promise<void> } = {}) {
  const spawns: Spawn[] = []
  const status: (string | undefined)[] = []
  const o2 = on as unknown as (name: string, fn: unknown) => unknown
  o2('process.spawn', async function* (_: unknown, e: Spawn) {
    spawns.push({ argv: e.argv, cwd: e.cwd })
    if (o.gate && spawns.length === 2) await o.gate
    const out = o.stdout ?? INDEXED
    if (out) yield { stream: 'stdout' as const, text: out }
    return { value: { code: o.code ?? 0, signal: null } }
  })
  o2('ui.status', (_: unknown, e: { text?: string }) => {
    status.push(e.text)
    return { value: undefined }
  })
  o2('clock.after', (_: unknown, e: { fn?: () => unknown }) => {
    if (o.timers && typeof e?.fn === 'function') o.timers.push(e.fn)
    return { value: undefined }
  })
  o2('tool.register', () => ({ value: { tool: 'x' } }))
  o2('command.register', () => ({ value: { command: 'code' } }))
  o2('session.start', (_: unknown, e: { cwd: string }) => ({ cwd: e.cwd }))
  return { spawns, status, hook: (i: number) => spawns[i]?.argv.slice(4) }
}

const wait = (ms: number) => new Promise<void>((r) => (globalThis as unknown as { setTimeout: (f: () => void, ms: number) => unknown }).setTimeout(r, ms))
const settle = () => wait(60)

test('session start runs index --hook in the background and shows the result on the status line', async ($, on) => {
  const k = autoKit(on as never)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  expect(k.spawns.length).toBe(1)
  expect(k.hook(0)).toEqual(['index', '--hook', '--event', 'session', '--status'])
  expect(k.spawns[0]?.cwd).toBe('/work/repo')
  expect(k.status[0]).toBe('code-index: indexing')
  expect(k.status).toContain('code-index: indexed 2 files')
})

test('a skipped run clears the status line and a failed one says the index may be stale', async ($, on) => {
  const k = autoKit(on as never, { stdout: 'code-index: skipped: index.auto is off\n' })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  expect(k.status).toEqual(['code-index: indexing', undefined])
})

test('a failing automatic run never surfaces as an error', async ($, on) => {
  const k = autoKit(on as never, { stdout: '', code: 1 })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  expect(k.status).toContain('code-index: index may be stale (the run failed)')
})

test('a successful Edit starts an edit run in the directory of the file and returns the edit result unchanged', async ($, on) => {
  const k = autoKit(on as never)
  on('tool.call', () => ({ result: 'edited' }) as never)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  const out = await $.tool.call({ tool: 'Edit', file_path: '/work/repo/src/a.ts', old_string: 'a', new_string: 'b' })
  await settle()
  expect((out as { result?: unknown }).result).toBe('edited')
  expect(k.spawns.length).toBe(2)
  expect(k.hook(1)).toEqual(['index', '--hook', '--event', 'edit', '--status'])
  expect(k.spawns[1]?.cwd).toBe('/work/repo/src')
})

test('Write and NotebookEdit start runs too, each in its own file directory', async ($, on) => {
  const k = autoKit(on as never)
  on('tool.call', () => ({ result: 'ok' }) as never)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  await $.tool.call({ tool: 'Write', file_path: '/work/repo/docs/x.md', content: 'x' })
  await settle()
  await wait(3100) // past the in-process gap
  await $.tool.call({ tool: 'NotebookEdit', notebook_path: '/work/repo/nb/a.ipynb', new_source: 'x' })
  await settle()
  expect(k.spawns.map((s) => s.cwd)).toEqual(['/work/repo', '/work/repo/docs', '/work/repo/nb'])
})

test('a failed or refused edit starts nothing', async ($, on) => {
  const k = autoKit(on as never)
  let mode: 'error' | 'ok' = 'error'
  on('tool.call', () => (mode === 'error' ? { result: 'old_string not found', isError: true } : { result: 'ok' }) as never)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  const bad = await $.tool.call({ tool: 'Edit', file_path: '/work/repo/a.ts', old_string: 'a', new_string: 'b' })
  await settle()
  expect((bad as { isError?: boolean }).isError).toBe(true)
  expect(k.spawns.length).toBe(1) // the session start only
  mode = 'ok'
})

test('a burst of edits starts one run now and one trailing run for the rest (the binary decides what to do)', async ($, on) => {
  const k = autoKit(on as never)
  on('tool.call', () => ({ result: 'ok' }) as never)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  for (const f of ['a', 'b', 'c', 'd']) await $.tool.call({ tool: 'Edit', file_path: `/work/repo/${f}.ts`, old_string: 'a', new_string: 'b' })
  await settle()
  expect(k.spawns.map((s) => s.argv[s.argv.length - 2])).toEqual(['session', 'edit', 'edit'])
})

test('a run that found nothing to do (0 indexed, 0 failed) clears the status line instead of saying stale', async ($, on) => {
  const k = autoKit(on as never, { stdout: 'code-index: indexed 0 file(s), 15 unchanged, 0 deleted, 0 failed (9ms)\n' })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  expect(k.status[k.status.length - 1]).toBeUndefined()
  expect(k.status.some((t) => t?.includes('stale'))).toBe(false)
})

test('a run with failed files says the index may be stale', async ($, on) => {
  const k = autoKit(on as never, { stdout: 'code-index: indexed 3 file(s), 15 unchanged, 0 deleted, 2 failed (9ms)\n' })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  expect(k.status.some((t) => t?.includes('stale'))).toBe(true)
})

test('an edit that arrives while a run is working is not lost: one more run follows it', async ($, on) => {
  let release: () => void = () => {}
  const gate = new Promise<void>((r) => (release = r))
  const k = autoKit(on as never, { gate })
  on('tool.call', () => ({ result: 'ok' }) as never)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  await $.tool.call({ tool: 'Edit', file_path: '/work/repo/a.ts', old_string: 'a', new_string: 'b' })
  await settle()
  expect(k.spawns.length).toBe(2) // the edit run is now held open
  await $.tool.call({ tool: 'Edit', file_path: '/work/repo/b.ts', old_string: 'a', new_string: 'b' })
  await settle()
  expect(k.spawns.length).toBe(2) // running: the trigger is remembered, not started
  release()
  await wait(3300) // the run ends; the remembered edit waits for the 3 s gap, then runs
  expect(k.spawns.length).toBe(3)
  expect(k.spawns[2]?.cwd).toBe('/work/repo')
})

test('with the auto_index option off nothing runs on session start or after an edit', { options: { auto_index: false } } as never, async ($, on) => {
  const k = autoKit(on as never)
  on('tool.call', () => ({ result: 'ok' }) as never)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await $.tool.call({ tool: 'Edit', file_path: '/work/repo/a.ts', old_string: 'a', new_string: 'b' })
  await settle()
  expect(k.spawns.length).toBe(0)
  expect(k.status.length).toBe(0)
})

test('the path tool runs path FROM TO with both symbols after -- and says when there is no path', async ($, on) => {
  const seen: (readonly string[])[] = []
  let out = 'Main -> Get-Widget'
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK(out)
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('process.spawn', async function* () {
    return { value: { code: 0, signal: null } }
  } as never)
  on('ui.status', () => ({ value: undefined }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const r = await $.tool.call({ tool: 'mcp__code-index-search__path', from: '-Main', to: 'Get-Widget', repo: '/work/repo' })
  expect(seen[0]).toEqual(['path', '--', '-Main', 'Get-Widget'])
  expect(String((r as { result?: unknown }).result)).toContain('Main -> Get-Widget')
  out = ''
  const none = await $.tool.call({ tool: 'mcp__code-index-search__path', from: 'A', to: 'B' })
  expect(String((none as { result?: unknown }).result)).toContain('No call path from A to B')
  const bad = await $.tool.call({ tool: 'mcp__code-index-search__path', from: 'A', to: ' ' })
  expect((bad as { deny?: string }).deny).toBeDefined()
})

test('the status tool runs stats --brief; the reindex tool runs a bounded quiet index and reports errors', async ($, on) => {
  const seen: (readonly string[])[] = []
  const timeouts: (number | undefined)[] = []
  let fail = false
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    timeouts.push(e.init?.timeoutMs)
    return fail
      ? { value: { exitCode: 1, stdout: '', stderr: 'index: no languages configured', isStdoutTruncated: false, isStderrTruncated: false } }
      : OK(e.argv[4] === 'stats' ? 'workspace:  /work/repo\nfreshness:  STALE: 1 file(s) modified, 0 deleted since indexing\n' : '/work/repo: 5 file(s) of configured languages; indexed 1 (2 symbols, 3 chunks), unchanged 4, failed 0, deleted 0 (1s)\n')
  })
  const registered: { name?: string; description?: string }[] = []
  on('tool.register', (_, e) => {
    registered.push(e as never)
    return { value: { tool: 'x' } }
  })
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('process.spawn', async function* () {
    return { value: { code: 0, signal: null } }
  } as never)
  on('ui.status', () => ({ value: undefined }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  expect(registered.find((t) => t.name === 'reindex')?.description).toContain('MAY START LANGUAGE SERVERS')

  const st = await $.tool.call({ tool: 'mcp__code-index-search__status', repo: '/work/repo' })
  expect(String((st as { result?: unknown }).result)).toContain('STALE: 1 file(s) modified')
  const re = await $.tool.call({ tool: 'mcp__code-index-search__reindex' })
  expect(String((re as { result?: unknown }).result)).toContain('indexed 1 (2 symbols')
  expect(seen).toEqual([['stats', '--brief'], ['index', '--quiet']])
  expect(timeouts[1]).toBe(300_000)
  fail = true
  const bad = await $.tool.call({ tool: 'mcp__code-index-search__reindex' })
  expect(JSON.stringify(bad)).toContain('no languages configured')
  expect((bad as { isError?: boolean }).isError).toBe(true)
})

test('/code status and /code path run the matching subcommands', async ($, on) => {
  const seen: (readonly string[])[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK('ok')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('process.spawn', async function* () {
    return { value: { code: 0, signal: null } }
  } as never)
  on('ui.status', () => ({ value: undefined }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  await $.command.run({ command: 'code', args: 'status' } as never)
  await $.command.run({ command: 'code', args: 'path Main Get-Widget' } as never)
  expect(seen).toEqual([['stats', '--brief'], ['path', '--', 'Main', 'Get-Widget']])
})
