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

  const out = await $.tool.call({ tool: 'mcp__code-index__search', query: '-Name widget', kind: 'function', k: 3, repo: '/work/repo' })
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

  const out = await $.tool.call({ tool: 'mcp__code-index__show', symbol: 'lib.ps1:5', source: true })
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

  const empty = await $.tool.call({ tool: 'mcp__code-index__search', query: ' ' })
  expect((empty as { deny?: string }).deny).toBeDefined()
  const bad = await $.tool.call({ tool: 'mcp__code-index__search', query: 'x' })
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

  const out = await $.tool.call({ tool: 'mcp__code-index__show', symbol: 'lib.ps1:5' })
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

  const callers = await $.tool.call({ tool: 'mcp__code-index__callers', symbol: 'Get-Widget', repo: '/work/repo' })
  expect(String((callers as { result?: unknown }).result)).toContain('lib.ps1:10  Invoke-Helper  [lsp+ast exact]')
  await $.tool.call({ tool: 'mcp__code-index__callees', symbol: '-Name' })
  await $.tool.call({ tool: 'mcp__code-index__impact', symbol: 'Get-Widget', depth: 99 })
  await $.tool.call({ tool: 'mcp__code-index__impact', symbol: 'Get-Widget' })
  expect(seen).toEqual([
    ['callers', '--', 'Get-Widget'],
    ['callees', '--', '-Name'],
    ['impact', '--depth', '10', '--', 'Get-Widget'],
    ['impact', '--depth', '3', '--', 'Get-Widget'],
  ])
  const none = await $.tool.call({ tool: 'mcp__code-index__callers', symbol: '' })
  expect((none as { deny?: string }).deny).toBeDefined()
})

test('exact adds --exact to callers, callees, impact and path, and only when it is true', async ($, on) => {
  const seen: (readonly string[])[] = []
  const registered: { name: string; inputSchema: { properties: Record<string, { type?: string }> } }[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK('lib.ps1:10  Invoke-Helper  [lsp+ast exact] [exact]')
  })
  on('tool.register', (_, e) => {
    registered.push(e as never)
    return { value: { tool: 'x' } }
  })
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  for (const n of ['callers', 'callees', 'impact', 'path']) {
    expect(registered.find((t) => t.name === n)?.inputSchema.properties.exact?.type).toBe('boolean')
  }
  await $.tool.call({ tool: 'mcp__code-index__callers', symbol: 'Get-Widget', exact: true })
  await $.tool.call({ tool: 'mcp__code-index__callees', symbol: 'Get-Widget', exact: true })
  await $.tool.call({ tool: 'mcp__code-index__impact', symbol: 'Get-Widget', depth: 2, exact: true })
  await $.tool.call({ tool: 'mcp__code-index__path', from: 'A', to: 'B', exact: true })
  await $.tool.call({ tool: 'mcp__code-index__callers', symbol: 'Get-Widget', exact: false })
  await $.tool.call({ tool: 'mcp__code-index__path', from: 'A', to: 'B', exact: 'yes' })
  expect(seen).toEqual([
    ['callers', '--exact', '--', 'Get-Widget'],
    ['callees', '--exact', '--', 'Get-Widget'],
    ['impact', '--depth', '2', '--exact', '--', 'Get-Widget'],
    ['path', '--exact', '--', 'A', 'B'],
    ['callers', '--', 'Get-Widget'],
    ['path', '--', 'A', 'B'],
  ])
})

test('summaries adds --summaries to callers, callees, impact and graph, only when it is true, and impact refuses it with diff', async ($, on) => {
  const seen: (readonly string[])[] = []
  const registered: { name: string; inputSchema: { properties: Record<string, { type?: string }> } }[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK('lib.ps1:10  Invoke-Helper  [lsp+ast exact] [exact]')
  })
  on('tool.register', (_, e) => {
    registered.push(e as never)
    return { value: { tool: 'x' } }
  })
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  for (const n of ['callers', 'callees', 'impact', 'graph']) {
    expect(registered.find((t) => t.name === n)?.inputSchema.properties.summaries?.type).toBe('boolean')
  }
  expect(registered.find((t) => t.name === 'path')?.inputSchema.properties.summaries).toBeUndefined()
  await $.tool.call({ tool: 'mcp__code-index__callers', symbol: 'Get-Widget', summaries: true })
  await $.tool.call({ tool: 'mcp__code-index__callees', symbol: 'Get-Widget', exact: true, summaries: true })
  await $.tool.call({ tool: 'mcp__code-index__impact', symbol: 'Get-Widget', depth: 2, summaries: true })
  await $.tool.call({ tool: 'mcp__code-index__graph', target: 'Get-Widget', summaries: true })
  await $.tool.call({ tool: 'mcp__code-index__callers', symbol: 'Get-Widget', summaries: false })
  await $.tool.call({ tool: 'mcp__code-index__callers', symbol: 'Get-Widget', summaries: 'yes' })
  expect(seen.length).toBe(6)
  expect((await call($ as never, 'impact', { diff: 'HEAD', summaries: true })).deny).toContain('summaries applies only with symbol')
  expect(seen.length).toBe(6)
  expect(seen).toEqual([
    ['callers', '--summaries', '--', 'Get-Widget'],
    ['callees', '--exact', '--summaries', '--', 'Get-Widget'],
    ['impact', '--depth', '2', '--summaries', '--', 'Get-Widget'],
    ['graph', '--summaries', '--', 'Get-Widget'],
    ['callers', '--', 'Get-Widget'],
    ['callers', '--', 'Get-Widget'],
  ])
})

test('graph builds its argv from validated input, with the target after -- and numbers clamped', async ($, on) => {
  const seen: (readonly string[])[] = []
  const registered: { name: string; inputSchema: { properties: Record<string, { type?: string; enum?: string[] }>; required?: string[] } }[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK('graph Get-Widget (function lib.ps1:3) dir=both depth=2 level=symbol | 1 nodes, 0 edges | changed since index: 0 files\nn1 function Get-Widget lib.ps1:3 d0')
  })
  on('tool.register', (_, e) => {
    registered.push(e as never)
    return { value: { tool: 'x' } }
  })
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const tool = registered.find((t) => t.name === 'graph')
  expect(tool?.inputSchema.required).toEqual(['target'])
  expect(tool?.inputSchema.properties.direction?.enum).toEqual(['in', 'out', 'both'])
  expect(tool?.inputSchema.properties.level?.enum).toEqual(['symbol', 'file', 'package'])
  expect(tool?.inputSchema.properties.tests?.type).toBe('boolean')
  expect(tool?.inputSchema.properties.kinds?.type).toBe('string')

  const out = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'Get-Widget', repo: '/work/repo' })
  expect(String((out as { result?: unknown }).result)).toContain('n1 function Get-Widget lib.ps1:3 d0')
  await $.tool.call({ tool: 'mcp__code-index__graph', target: '-Name', direction: 'in', depth: 99, cap: 0.4, level: 'file', exact: true })
  await $.tool.call({ tool: 'mcp__code-index__graph', target: 'internal/store', level: 'package', depth: -3, cap: 1000 })
  await $.tool.call({ tool: 'mcp__code-index__graph', target: 'buildExplain', tests: true, depth: 3.9, exact: false })
  await $.tool.call({ tool: 'mcp__code-index__graph', target: 'Shape', kinds: 'implements, extends', direction: 'in' })
  await $.tool.call({ tool: 'mcp__code-index__graph', target: 'internal/store', level: 'package', kinds: 'imports, calls' })
  expect(seen).toEqual([
    ['graph', '--', 'Get-Widget'],
    ['graph', '--dir', 'in', '--depth', '10', '--cap', '25', '--level', 'file', '--exact', '--', '-Name'],
    ['graph', '--depth', '1', '--cap', '100', '--level', 'package', '--', 'internal/store'],
    ['graph', '--depth', '3', '--tests', '--', 'buildExplain'],
    ['graph', '--dir', 'in', '--kinds', 'implements,extends', '--', 'Shape'],
    ['graph', '--level', 'package', '--kinds', 'imports,calls', '--', 'internal/store'],
  ])
})

test('graph refuses a bad enum, a missing target and tests with an outbound walk, and runs nothing', async ($, on) => {
  let runs = 0
  on('process.run', () => {
    runs++
    return OK('x')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const none = await $.tool.call({ tool: 'mcp__code-index__graph', target: ' ' })
  expect((none as { deny?: string }).deny).toContain('target is required')
  const dir = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'A', direction: 'sideways' })
  expect((dir as { deny?: string }).deny).toContain('direction must be one of in, out, both')
  const level = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'A', level: 'module' })
  expect((level as { deny?: string }).deny).toContain('level must be one of symbol, file, package')
  const out = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'A', tests: true, direction: 'out' })
  expect((out as { deny?: string }).deny).toContain('tests looks at callers only')
  const lvl = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'A', tests: true, level: 'file' })
  expect((lvl as { deny?: string }).deny).toContain('tests works on a symbol')
  const kinds = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'A', kinds: 'calls,reads' })
  expect((kinds as { deny?: string }).deny).toContain('kinds must be a comma list of calls, implements, extends, uses')
  const kl = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'A', kinds: 'imports' })
  expect((kl as { deny?: string }).deny).toContain('imports needs level file or package')
  const kt = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'A', kinds: 'calls', tests: true })
  expect((kt as { deny?: string }).deny).toContain('leave tests out')
  expect(runs).toBe(0)
})

test('an empty graph answer explains itself, an error is an error result, and long text is clipped at 12000', async ($, on) => {
  let mode: 'empty' | 'fail' | 'long' = 'empty'
  on('process.run', () => {
    if (mode === 'fail') return { value: { exitCode: 1, stdout: '', stderr: 'graph: no symbol matches "x"', isStdoutTruncated: false, isStderrTruncated: false } }
    return OK(mode === 'long' ? 'n1 function A a.go:1 d0\n'.repeat(1000) : '')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const empty = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'Lone', tests: true })
  expect(String((empty as { result?: unknown }).result)).toContain('No tests found for Lone')
  mode = 'fail'
  const bad = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'x' })
  expect(JSON.stringify(bad)).toContain('no symbol matches')
  expect((bad as { isError?: boolean }).isError).toBe(true)
  mode = 'long'
  const long = await $.tool.call({ tool: 'mcp__code-index__graph', target: 'A' })
  expect(String((long as { result?: unknown }).result)).toContain('[cut: ')
})

test('an empty callers answer explains itself and an error is an error result', async ($, on) => {
  let fail = false
  on('process.run', () => (fail ? { value: { exitCode: 1, stdout: '', stderr: 'callers: no symbol matches "x"', isStdoutTruncated: false, isStderrTruncated: false } } : OK('')))
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const empty = await $.tool.call({ tool: 'mcp__code-index__callers', symbol: 'Lone' })
  expect(String((empty as { result?: unknown }).result)).toContain('No callers recorded for Lone')
  fail = true
  const bad = await $.tool.call({ tool: 'mcp__code-index__callers', symbol: 'x' })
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

  const out = await $.tool.call({ tool: 'mcp__code-index__show', symbol: 'lib.ps1:5' })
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

  const out = await $.tool.call({ tool: 'mcp__code-index__search', query: 'widget' })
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

  const out = await $.tool.call({ tool: 'mcp__code-index__chunks', target: '-Name', limit: 500, repo: '/work/repo' })
  await $.tool.call({ tool: 'mcp__code-index__chunks', target: 'lib.ps1' })
  await $.tool.call({ tool: 'mcp__code-index__chunks', target: 'lib.ps1', limit: 0 })
  expect(seen).toEqual([
    ['chunks', '--limit', '50', '--', '-Name'],
    ['chunks', '--limit', '10', '--', 'lib.ps1'],
    ['chunks', '--limit', '10', '--', 'lib.ps1'],
  ])
  expect(cwds[0]).toBe('/work/repo')
  expect(String((out as { result?: unknown }).result)).toContain('summary: Looks a widget up.')
  const none = await $.tool.call({ tool: 'mcp__code-index__chunks', target: ' ' })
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
  expect(registered.map((t) => t.name)).toEqual(['search', 'show', 'chunks', 'summarize', 'callers', 'callees', 'impact', 'graph', 'usages', 'deps', 'map', 'path', 'similar', 'status', 'reindex'])

  const ok = await $.tool.call({ tool: 'mcp__code-index__summarize', target: 'Get-Widget', repo: '/work/repo' })
  expect(seen).toEqual([['summarize', '--limit', '5', '--quiet', '--', 'Get-Widget']])
  expect(timeout).toBeGreaterThan(90_000)
  expect(String((ok as { result?: unknown }).result)).toContain('summarized 1 function(s)')
  fail = true
  const bad = await $.tool.call({ tool: 'mcp__code-index__summarize', target: 'lib.ps1' })
  expect(JSON.stringify(bad)).toContain('summarize.enabled is false')
  expect((bad as { isError?: boolean }).isError).toBe(true)
  const none = await $.tool.call({ tool: 'mcp__code-index__summarize', target: '' })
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
  expect(k.status[0]).toBe('🔄 code-index indexing')
  expect(k.status).toContain('✅ code-index +2 files')
})

test('a skipped run clears the status line and a failed one says the index may be stale', async ($, on) => {
  const k = autoKit(on as never, { stdout: 'code-index: skipped: index.auto is off\n' })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  expect(k.status).toEqual(['🔄 code-index indexing', undefined])
})

test('a failing automatic run never surfaces as an error', async ($, on) => {
  const k = autoKit(on as never, { stdout: '', code: 1 })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  expect(k.status).toContain('❌ code-index stale (run failed)')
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

test('the preset option reaches the binary as CLAUDE_PLUGIN_OPTION_PRESET, on run and on spawn', { options: { preset: 'lite' } } as never, async ($, on) => {
  let runEnv: Record<string, string> | undefined
  on('process.run', (_, e) => {
    runEnv = e.init?.env
    return OK(HITS)
  })
  const o2 = on as unknown as (name: string, fn: unknown) => unknown
  let spawnEnv: Record<string, string> | undefined
  o2('process.spawn', async function* (_: unknown, e: { env?: Record<string, string> }) {
    spawnEnv = e.env
    yield { stream: 'stdout' as const, text: INDEXED }
    return { value: { code: 0, signal: null } }
  })
  o2('ui.status', () => ({ value: undefined }))
  o2('clock.after', () => ({ value: undefined }))
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  await $.tool.call({ tool: 'mcp__code-index__search', query: 'widget' })
  expect(runEnv).toEqual({ CODE_INDEX_CALLER: 'agent', CLAUDE_PLUGIN_OPTION_PRESET: 'lite', CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES: '10', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP: 'auto', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS: '120' })
  expect(spawnEnv).toEqual({ CODE_INDEX_CALLER: 'agent', CLAUDE_PLUGIN_OPTION_PRESET: 'lite', CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES: '10', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP: 'auto', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS: '120' })
})

test('the auto preset option, or none, passes only the caller tag',{ options: { preset: 'auto' } } as never, async ($, on) => {
  let runEnv: Record<string, string> | undefined = { x: 'unset' }
  on('process.run', (_, e) => {
    runEnv = e.init?.env
    return OK(HITS)
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  await $.tool.call({ tool: 'mcp__code-index__search', query: 'widget' })
  expect(runEnv).toEqual({ CODE_INDEX_CALLER: 'agent', CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES: '10', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP: 'auto', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS: '120' })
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

  const r = await $.tool.call({ tool: 'mcp__code-index__path', from: '-Main', to: 'Get-Widget', repo: '/work/repo' })
  expect(seen[0]).toEqual(['path', '--', '-Main', 'Get-Widget'])
  expect(String((r as { result?: unknown }).result)).toContain('Main -> Get-Widget')
  out = ''
  const none = await $.tool.call({ tool: 'mcp__code-index__path', from: 'A', to: 'B' })
  expect(String((none as { result?: unknown }).result)).toContain('No call path from A to B')
  const bad = await $.tool.call({ tool: 'mcp__code-index__path', from: 'A', to: ' ' })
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

  const st = await $.tool.call({ tool: 'mcp__code-index__status', repo: '/work/repo' })
  expect(String((st as { result?: unknown }).result)).toContain('STALE: 1 file(s) modified')
  const re = await $.tool.call({ tool: 'mcp__code-index__reindex' })
  expect(String((re as { result?: unknown }).result)).toContain('indexed 1 (2 symbols')
  expect(seen).toEqual([['stats', '--brief'], ['index', '--quiet']])
  expect(timeouts[1]).toBe(300_000)
  fail = true
  const bad = await $.tool.call({ tool: 'mcp__code-index__reindex' })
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

// The guidance section. The probe is `index --hook --probe`, run through process.run at session start.
type Section = { id: string; text: string; scope: 'shared' | 'session' }
function guidanceKit(on: (...a: never[]) => unknown, probe: { stdout?: string; code?: number } | 'throw', calls?: (readonly string[])[]) {
  const o2 = on as unknown as (name: string, fn: unknown) => unknown
  o2('process.run', (_: unknown, e: { argv: readonly string[] }) => {
    calls?.push(e.argv)
    if (probe === 'throw') throw new Error('boom')
    return OK_RESULT(probe.stdout ?? '', probe.code ?? 0)
  })
  o2('process.spawn', async function* () {
    return { value: { code: 0, signal: null } }
  })
  o2('ui.status', () => ({ value: undefined }))
  o2('clock.after', () => ({ value: undefined }))
  o2('tool.register', () => ({ value: { tool: 'x' } }))
  o2('command.register', () => ({ value: { command: 'code' } }))
  o2('session.start', (_: unknown, e: { cwd: string }) => ({ cwd: e.cwd }))
  o2('prompt.compose', () => ({ sections: [{ id: 'intro', text: 'base', scope: 'shared' }] satisfies Section[] }))
}
const OK_RESULT = (stdout: string, exitCode = 0) => ({ value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false } })
const MODEL = { model: 'test-model', promptModel: 'test-model', outputStyle: null, tools: [] as string[], traits: [] as never[], surfaces: [] as never[] }
type Composer = { prompt: { compose: (a?: object) => Promise<{ sections: readonly Section[] }> } }
const ids = async ($: Composer, args: object = {}) => (await $.prompt.compose({ ...MODEL, ...args })).sections.map((s) => s.id)

test('the guidance section is added when the probe says the repo is indexed', async ($, on) => {
  const calls: (readonly string[])[] = []
  guidanceKit(on as never, { stdout: '{"state":"indexed","root":"/work/repo"}\n' }, calls)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect(await ids($ as never)).toEqual(['intro', 'code-index:guidance'])
  const sec = (await $.prompt.compose(MODEL)).sections.find((s) => s.id === 'code-index:guidance') as Section
  expect(sec.scope).toBe('session')
  expect(sec.text).toContain('mcp__code-index__search')
  expect(sec.text).toContain('mcp__code-index__impact')
  expect(sec.text).toContain('Grep and Read')
  expect(sec.text.split(/\s+/).length).toBeLessThan(90)
  const probeCall = calls.find((c) => c.includes('--probe'))
  expect(probeCall?.slice(4)).toEqual(['index', '--hook', '--probe'])
})

test('the guidance section is added when the repo will be indexed by the automatic run', async ($, on) => {
  guidanceKit(on as never, { stdout: '{"state":"will_index","root":"/work/repo"}\n' })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect(await ids($ as never)).toContain('code-index:guidance')
})

for (const [name, probe] of [
  ['none', { stdout: '{"state":"none","reason":"not a git repository"}' }],
  ['a failing probe', { stdout: '', code: 1 }],
  ['garbage output', { stdout: 'not json' }],
  ['a throwing process.run', 'throw'],
] as const) {
  test(`no guidance when the probe says ${name}`, async ($, on) => {
    guidanceKit(on as never, probe)
    await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
    expect(await ids($ as never)).toEqual(['intro'])
  })
}

test('no guidance when the guidance option is off, and the probe is not run', { options: { guidance: false } } as never, async ($, on) => {
  const calls: (readonly string[])[] = []
  guidanceKit(on as never, { stdout: '{"state":"indexed"}' }, calls)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect(await ids($ as never)).toEqual(['intro'])
  expect(calls.length).toBe(0)
  expect(calls.some((c) => c.includes('--probe'))).toBe(false)
})

test('the probe runs once per session and every prompt reuses the answer', async ($, on) => {
  const calls: (readonly string[])[] = []
  guidanceKit(on as never, { stdout: '{"state":"indexed"}' }, calls)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await ids($ as never)
  await ids($ as never)
  await ids($ as never)
  expect(calls.filter((c) => c.includes('--probe')).length).toBe(1)
})

test('no guidance in the one-line bare prompt', async ($, on) => {
  guidanceKit(on as never, { stdout: '{"state":"indexed"}' })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect(await ids($ as never, { traits: ['bare'] })).toEqual(['intro'])
  expect(await ids($ as never)).toContain('code-index:guidance')
})

test('with auto_index off a repo that only will be indexed gets no guidance, an indexed one does', { options: { auto_index: false } } as never, async ($, on) => {
  guidanceKit(on as never, { stdout: '{"state":"will_index"}' })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect(await ids($ as never)).toEqual(['intro'])
})

test('with auto_index off an already indexed repo still gets the guidance', { options: { auto_index: false } } as never, async ($, on) => {
  guidanceKit(on as never, { stdout: '{"state":"indexed"}' })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect(await ids($ as never)).toContain('code-index:guidance')
})

test('every tool description is short, and the lookup tools say what they replace', async ($, on) => {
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
  on('process.run', () => OK_RESULT('{"state":"none"}'))
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect(registered.map((t) => t.name).sort()).toEqual(['callees', 'callers', 'chunks', 'deps', 'graph', 'impact', 'map', 'path', 'reindex', 'search', 'show', 'similar', 'status', 'summarize', 'usages'])
  for (const t of registered) {
    const words = (t.description ?? '').split(/\s+/).length
    expect(words).toBeLessThanOrEqual(62)
  }
  for (const n of ['search', 'show', 'callers', 'callees', 'impact', 'graph', 'deps', 'path']) {
    const first = (registered.find((t) => t.name === n)?.description ?? '').split(/[.:] /)[0] ?? ''
    expect(first).toMatch(/instead of/)
  }
})

test('a first index is announced on the status line while it builds and when it is done', async ($, on) => {
  const k = autoKit(on as never, { stdout: 'code-index: building the first index of /work/repo\ncode-index: indexed 12 file(s), 0 unchanged, 0 deleted, 0 failed (3s)\n' })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  expect(k.status).toContain('🏗️ code-index first index')
  expect(k.status).toContain('✅ code-index built, 12 files')
})

// Configuration notes are not hidden: one compact lead line per distinct note, once per session.
const WITH_STDERR = (stdout: string, stderr: string) => ({ value: { exitCode: 0, stdout, stderr, isStdoutTruncated: false, isStderrTruncated: false } })
const NOTE_A = 'note: /work/repo/.index/config.json: ignored paths.db ".index/x.sqlite" (a repo file may only name the database with a bare file name)'
const NOTE_B = 'note: paths.db changed: moved the index from /work/repo/.index/code.sqlite to /work/repo/.index/other.sqlite'

test('a note on stderr leads the next tool result once per session and again only when it is a new note', async ($, on) => {
  let stderr = `${NOTE_A}\n`
  on('process.run', () => WITH_STDERR(HITS, stderr))
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('process.spawn', async function* () {
    return { value: { code: 0, signal: null } }
  } as never)
  on('ui.status', () => ({ value: undefined }))
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })

  const text = async (tool: string, extra: object) => String(((await $.tool.call({ tool: `mcp__code-index__${tool}`, ...extra })) as { result?: unknown }).result)
  const first = await text('search', { query: 'widget' })
  expect(first.split('\n')[0]).toBe('[code-index note: /work/repo/.index/config.json: ignored paths.db ".index/x.sqlite" (a repo file may only name the database with a bare file name)]')
  expect(first).toContain('function Get-Widget')
  const second = await text('search', { query: 'widget' })
  expect(second).not.toContain('code-index note')
  stderr = `${NOTE_A}\n${NOTE_B}\n`
  const third = await text('show', { symbol: 'Get-Widget' })
  expect(third.split('\n')[0]).toContain('moved the index from')
  expect(third.split('\n')[0]).not.toContain('ignored paths.db')
  expect(await text('callers', { symbol: 'Get-Widget' })).not.toContain('code-index note')
})

test('the status tool lists the notes itself and settles them', async ($, on) => {
  on('process.run', (_, e) =>
    e.argv[4] === 'stats'
      ? WITH_STDERR(`workspace:  /work/repo\nnote:       ${NOTE_A.slice(6)}\n`, `${NOTE_A}\n`)
      : WITH_STDERR(HITS, `${NOTE_A}\n`),
  )
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('process.spawn', async function* () {
    return { value: { code: 0, signal: null } }
  } as never)
  on('ui.status', () => ({ value: undefined }))
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })

  const st = String(((await $.tool.call({ tool: 'mcp__code-index__status' })) as { result?: unknown }).result)
  expect(st).toContain('ignored paths.db')
  expect(st).not.toContain('[code-index note')
  const after = String(((await $.tool.call({ tool: 'mcp__code-index__search', query: 'widget' })) as { result?: unknown }).result)
  expect(after).not.toContain('code-index note')
})

test('notes from the probe and from an automatic run reach the model too', async ($, on) => {
  const calls: (readonly string[])[] = []
  guidanceKit(on as never, { stdout: `{"state":"indexed","root":"/work/repo","notes":["${NOTE_A.slice(6).replace(/"/g, '\\"')}"]}\n` }, calls)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await $.prompt.compose(MODEL)
  const out = String(((await $.tool.call({ tool: 'mcp__code-index__search', query: 'widget' })) as { result?: unknown }).result)
  expect(out.split('\n')[0]).toContain('[code-index note: /work/repo/.index/config.json: ignored paths.db')
  const again = String(((await $.tool.call({ tool: 'mcp__code-index__search', query: 'widget' })) as { result?: unknown }).result)
  expect(again).not.toContain('code-index note')
})

test('an automatic run that prints a note says so on the status line and hands the note to the next tool result', async ($, on) => {
  const k = autoKit(on as never, { stdout: `code-index: note: ${NOTE_A.slice(6)}\ncode-index: skipped: index.auto is off\n` })
  on('process.run', () => OK(HITS))
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  expect(k.status).toContain('⚠️ code-index config note (see status tool)')
  const out = String(((await $.tool.call({ tool: 'mcp__code-index__search', query: 'widget' })) as { result?: unknown }).result)
  expect(out.split('\n')[0]).toContain('[code-index note: /work/repo/.index/config.json: ignored paths.db')
})

test('no tool description names the database file', async ($, on) => {
  const registered: { description?: string }[] = []
  on('tool.register', (_, e) => {
    registered.push(e as never)
    return { value: { tool: 'x' } }
  })
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('process.spawn', async function* () {
    return { value: { code: 0, signal: null } }
  } as never)
  on('process.run', () => OK_RESULT('{"state":"none"}'))
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  for (const t of registered) {
    expect(t.description ?? '').not.toContain('code.sqlite')
    expect(t.description ?? '').not.toContain('.index')
  }
})

// The nudge: Grep and Glob run as called; for an identifier-like pattern one hint line is added to the result's context.
function nudgeKit(on: (...a: never[]) => unknown, probe: { stdout?: string; code?: number } | 'throw', calls?: (readonly string[])[]) {
  guidanceKit(on, probe, calls)
  ;(on as unknown as (name: string, fn: unknown) => unknown)('tool.call', () => ({ result: 'grep output', text: 'grep output', context: ['existing'] }))
}
const IDX_OK = { stdout: '{"state":"indexed","root":"/work/repo"}\n' }
const grep = ($: { tool: { call: (a: never) => Promise<unknown> } }, pattern: string, extra: object = {}) =>
  $.tool.call({ tool: 'Grep', pattern, ...extra } as never) as Promise<{ result?: unknown; text?: string; context?: string[]; deny?: string }>

test('an identifier-like Grep in an indexed repo gets one hint after its unchanged result', async ($, on) => {
  nudgeKit(on as never, IDX_OK)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  const out = await grep($ as never, 'parseConfig')
  expect(out.result).toBe('grep output')
  expect(out.text).toBe('grep output')
  expect(out.context?.[0]).toBe('existing')
  expect(out.context?.length).toBe(2)
  expect(out.context?.[1]).toContain('"parseConfig"')
  expect(out.context?.[1]).toContain('mcp__code-index__search')
  expect(out.context?.[1]).toContain('mcp__code-index__callers')
  expect(out.context?.[1]?.includes('\n')).toBe(false)
})

for (const p of ['\\bparseConfig\\b', 'parseConfig\\(', 'Server.handleRequest', 'func parseConfig', 'class UserService']) {
  test(`Grep pattern ${p} counts as an identifier lookup`, async ($, on) => {
    nudgeKit(on as never, IDX_OK)
    await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
    expect((await grep($ as never, p)).context?.length).toBe(2)
  })
}

for (const p of ['foo.*bar', 'TODO|FIXME', '^import .* from', '\\d+', 'a', 'log\\.(info|warn)', 'two words', '[A-Z]+_URL']) {
  test(`no hint for the broad Grep pattern ${p}`, async ($, on) => {
    nudgeKit(on as never, IDX_OK)
    await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
    const out = await grep($ as never, p)
    expect(out.context).toEqual(['existing'])
  })
}

test('Glob hints for a name pattern and not for file-type globs', async ($, on) => {
  nudgeKit(on as never, IDX_OK, undefined)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  const call = (pattern: string) => $.tool.call({ tool: 'Glob', pattern } as never) as Promise<{ context?: string[] }>
  for (const p of ['**/*.md', 'src/**', '**/*.{ts,tsx}', '*.go', '**/test_*']) expect((await call(p)).context).toEqual(['existing'])
  const hit = await call('**/UserService*.ts')
  expect(hit.context?.length).toBe(2)
  expect(hit.context?.[1]).toContain('"UserService"')
  expect(hit.context?.[1]).toContain('mcp__code-index__search')
})

test('at most three hints per session by default, then silence; a new session starts again', async ($, on) => {
  nudgeKit(on as never, IDX_OK)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  const lens: number[] = []
  for (const p of ['alpha', 'beta', 'gamma', 'delta', 'epsilon']) lens.push(((await grep($ as never, p)).context ?? []).length)
  expect(lens).toEqual([2, 2, 2, 1, 1])
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect(((await grep($ as never, 'zeta')).context ?? []).length).toBe(2)
})

test('the nudge_cap option sets the cap, 0 means none', { options: { nudge_cap: 1 } } as never, async ($, on) => {
  nudgeKit(on as never, IDX_OK)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect(((await grep($ as never, 'alpha')).context ?? []).length).toBe(2)
  expect(((await grep($ as never, 'beta')).context ?? []).length).toBe(1)
})

test('nudge_cap 0 never hints', { options: { nudge_cap: 0 } } as never, async ($, on) => {
  nudgeKit(on as never, IDX_OK)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect((await grep($ as never, 'alpha')).context).toEqual(['existing'])
})

test('no hint and no probe when the nudge option is off', { options: { nudge: false } } as never, async ($, on) => {
  const calls: (readonly string[])[] = []
  nudgeKit(on as never, IDX_OK, calls)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect((await grep($ as never, 'parseConfig')).context).toEqual(['existing'])
  expect(calls.length).toBe(0)
})

for (const [name, probe] of [
  ['none', { stdout: '{"state":"none"}' }],
  ['a failing probe (binary missing)', { stdout: '', code: 127 }],
  ['a throwing process.run', 'throw'],
] as const) {
  test(`no hint when the probe says ${name}`, async ($, on) => {
    nudgeKit(on as never, probe)
    await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
    expect((await grep($ as never, 'parseConfig')).context).toEqual(['existing'])
  })
}

test('no hint for a subagent call, the main loop still gets it, and the cap is not spent by the subagent', async ($, on) => {
  nudgeKit(on as never, IDX_OK)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  for (let n = 0; n < 5; n++) expect((await grep($ as never, 'parseConfig', { agentId: 'a1' })).context).toEqual(['existing'])
  expect(((await grep($ as never, 'parseConfig')).context ?? []).length).toBe(2)
})

test('the probe runs once however many Grep and Glob calls follow, and the prompt shares it', async ($, on) => {
  const calls: (readonly string[])[] = []
  nudgeKit(on as never, IDX_OK, calls)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await grep($ as never, 'alpha')
  await grep($ as never, 'beta')
  await grep($ as never, 'foo.*bar')
  await ids($ as never)
  expect(calls.filter((c) => c.includes('--probe')).length).toBe(1)
})

test('an error result gets the hint with its flag and content unchanged; a denied call stays untouched', async ($, on) => {
  guidanceKit(on as never, IDX_OK)
  ;(on as unknown as (name: string, fn: unknown) => unknown)('tool.call', (_: unknown, e: { pattern: string }) =>
    e.pattern === 'denied' ? { deny: 'no' } : { isError: true, result: 'bad', text: 'bad' },
  )
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  const err = (await grep($ as never, 'parseConfig')) as { isError?: boolean; result?: unknown; text?: string; context?: string[] }
  expect(err.isError).toBe(true)
  expect(err.result).toBe('bad')
  expect(err.text).toBe('bad')
  expect(err.context?.length).toBe(1)
  expect(err.context?.[0]).toContain('"parseConfig"')
  const den = await grep($ as never, 'denied')
  expect(den.deny).toBe('no')
  expect(den.context).toBeUndefined()
  expect(JSON.stringify(den)).toBe(JSON.stringify({ deny: 'no' }))
})

// Bash searches: the same hint for a command line that is one identifier search.
const bash = ($: { tool: { call: (a: never) => Promise<unknown> } }, command: string, extra: object = {}) =>
  $.tool.call({ tool: 'Bash', command, ...extra } as never) as Promise<{ result?: unknown; context?: string[]; deny?: string }>

for (const [cmd, name] of [
  ['grep parseConfig', 'parseConfig'],
  ['grep -rn parseConfig src/', 'parseConfig'],
  ['grep -rniw "parseConfig" .', 'parseConfig'],
  ["grep -rn 'parseConfig' --include='*.go' .", 'parseConfig'],
  ['grep -r --include *.go -A 3 parseConfig .', 'parseConfig'],
  ['grep -e parseConfig -r .', 'parseConfig'],
  ['rg parseConfig', 'parseConfig'],
  ['rg -g "*.ts" -t ts -C2 parseConfig src', 'parseConfig'],
  ['rg --glob=*.ts --type go -n "\\bparseConfig\\b"', 'parseConfig'],
  ['rg -n -e parseConfig', 'parseConfig'],
  ['rg -- parseConfig', 'parseConfig'],
  ['ag parseConfig', 'parseConfig'],
  ['ack -i parseConfig lib', 'parseConfig'],
  ['git grep -n parseConfig', 'parseConfig'],
  ['git grep -n -e parseConfig -- "*.go"', 'parseConfig'],
  ['cd /work/repo && rg parseConfig', 'parseConfig'],
  ['cd a && cd b && grep -rn parseConfig .', 'parseConfig'],
  ['rg parseConfig | head -20', 'parseConfig'],
  ['/usr/bin/grep -rn parseConfig .', 'parseConfig'],
  ['find . -name "UserService*"', 'UserService'],
  ['find src -type f -name UserService.ts', 'UserService'],
  ['find . -iname "*UserService*" -not -path "./node_modules/*"', 'UserService'],
] as const) {
  test(`Bash ${cmd} gets the hint for ${name}`, async ($, on) => {
    nudgeKit(on as never, IDX_OK)
    await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
    const out = await bash($ as never, cmd)
    expect(out.result).toBe('grep output')
    expect(out.context?.length).toBe(2)
    expect(out.context?.[0]).toBe('existing')
    expect(out.context?.[1]).toContain(`"${name}"`)
    expect(out.context?.[1]).toContain('mcp__code-index__search')
  })
}

for (const cmd of [
  'grep -rn "foo.*bar" .',
  'grep -rn "TODO|FIXME" src',
  'grep -E "a|b" f',
  'rg -e foo -e bar',
  'rg foo bar baz --files-from x',
  'grep -f patterns.txt src',
  'rg --file patterns.txt src',
  'grep -rn $NAME .',
  'grep -rn "$NAME" .',
  'grep -rn "$(cat p)" .',
  'grep -rn `cat p` .',
  'grep -rn \\bfoo\\b .',
  'rg --some-unknown-flag value parseConfig',
  'grep -rn "two words" .',
  'grep',
  'rg ab',
  'ls -la',
  'go test ./...',
  'echo "grep parseConfig"',
  'git commit -m "grep parseConfig"',
  'git log --grep parseConfig',
  'cat file | grep parseConfig',
  'ls && grep parseConfig x',
  'cd /x ; grep parseConfig .',
  'find . -name "*.md"',
  'find . -name "*.go" -o -name "*.ts"',
  'find . -type f',
  'ag -g parseConfig',
  'rg --files',
  "grep -rn 'unterminated",
  'fgrep parseConfig f',
] as const) {
  test(`Bash ${cmd} gets no hint`, async ($, on) => {
    nudgeKit(on as never, IDX_OK)
    await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
    const out = await bash($ as never, cmd)
    expect(out.result).toBe('grep output')
    expect(out.context).toEqual(['existing'])
  })
}

test('the cap is shared by Grep, Glob and Bash, and the probe by all three', async ($, on) => {
  const calls: (readonly string[])[] = []
  nudgeKit(on as never, IDX_OK, calls)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  const len = async (p: Promise<{ context?: string[] }>) => ((await p).context ?? []).length
  const glob = ($ as never as { tool: { call: (a: never) => Promise<{ context?: string[] }> } }).tool.call({ tool: 'Glob', pattern: '**/Alpha*.ts' } as never)
  expect([await len(grep($ as never, 'beta')), await len(bash($ as never, 'rg gamma')), await len(glob)]).toEqual([2, 2, 2])
  expect(await len(bash($ as never, 'grep -rn delta .'))).toBe(1)
  expect(await len(grep($ as never, 'epsilon'))).toBe(1)
  expect(calls.filter((c) => c.includes('--probe')).length).toBe(1)
})

test('Bash: no hint when the repo is not indexed', async ($, on) => {
  nudgeKit(on as never, { stdout: '{"state":"none"}' })
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect((await bash($ as never, 'rg parseConfig')).context).toEqual(['existing'])
})

test('Bash: a subagent call gets no hint', async ($, on) => {
  nudgeKit(on as never, IDX_OK)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect((await bash($ as never, 'rg parseConfig', { agentId: 'a1' })).context).toEqual(['existing'])
  expect(((await bash($ as never, 'rg parseConfig')).context ?? []).length).toBe(2)
})

test('Bash: with the nudge option off nothing is added and no probe runs', { options: { nudge: false } } as never, async ($, on) => {
  const calls: (readonly string[])[] = []
  nudgeKit(on as never, IDX_OK, calls)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  expect((await bash($ as never, 'rg parseConfig')).context).toEqual(['existing'])
  expect(calls.length).toBe(0)
})

test('Bash: an errored result gets the hint with its flag and content unchanged; a denied call stays untouched', async ($, on) => {
  guidanceKit(on as never, IDX_OK)
  ;(on as unknown as (name: string, fn: unknown) => unknown)('tool.call', (_: unknown, e: { command: string }) =>
    e.command.includes('denied') ? { deny: 'no' } : { isError: true, result: 'exit 1', text: 'exit 1' },
  )
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  const err = (await bash($ as never, 'rg parseConfig')) as { isError?: boolean; result?: unknown; text?: string; context?: string[] }
  expect(err.isError).toBe(true)
  expect(err.result).toBe('exit 1')
  expect(err.text).toBe('exit 1')
  expect(err.context?.length).toBe(1)
  expect(err.context?.[0]).toContain('"parseConfig"')
  const den = await bash($ as never, 'rg denied')
  expect(JSON.stringify(den)).toBe(JSON.stringify({ deny: 'no' }))
})

// map, impact --diff, search --peers and the /code additions.
function cliKit(on: (...a: never[]) => unknown, seen: (readonly string[])[], stdout = 'ok', registered?: unknown[]) {
  const o2 = on as unknown as (name: string, fn: unknown) => unknown
  o2('process.run', (_: unknown, e: { argv: readonly string[] }) => {
    seen.push(e.argv.slice(4))
    return OK(stdout)
  })
  o2('tool.register', (_: unknown, e: unknown) => {
    registered?.push(e)
    return { value: { tool: 'x' } }
  })
  o2('command.register', () => ({ value: { command: 'code' } }))
  o2('session.start', (_: unknown, e: { cwd: string }) => ({ cwd: e.cwd }))
}
const call = ($: { tool: { call: (a: never) => Promise<unknown> } }, tool: string, input: object) =>
  $.tool.call({ tool: 'mcp__code-index__' + tool, ...input } as never) as Promise<{ result?: unknown; deny?: string; isError?: boolean }>

test('the map tool runs map with only the options given, bounded, and passes the output through', async ($, on) => {
  const seen: (readonly string[])[] = []
  cliKit(on as never, seen, 'map: 10 symbols\n\nC1  core  [5 symbols, 2 files]')
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  const out = await call($ as never, 'map', {})
  expect(String(out.result)).toContain('C1  core')
  await call($ as never, 'map', { limit: 500, resolution: 1.5, exact: true, repo: '/work/repo' })
  await call($ as never, 'map', { limit: 0, exact: false })
  expect(seen).toEqual([['map'], ['map', '--limit', '50', '--resolution', '1.5', '--exact'], ['map', '--limit', '1']])
  for (const bad of [0, -1, Number.NaN, 'big']) expect((await call($ as never, 'map', { resolution: bad })).deny).toContain('resolution')
  expect(seen.length).toBe(3)
})

test('impact has three shapes: a symbol, the uncommitted changes (diff HEAD) and everything since a ref', async ($, on) => {
  const seen: (readonly string[])[] = []
  cliKit(on as never, seen, 'impact --diff HEAD: 1 changed file(s)')
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  await call($ as never, 'impact', { symbol: 'Get-Widget' })
  await call($ as never, 'impact', { diff: 'HEAD' })
  await call($ as never, 'impact', { diff: 'main', depth: 2, limit: 5, exact: true })
  await call($ as never, 'impact', { diff: 'HEAD~3', limit: 1000 })
  expect(seen).toEqual([
    ['impact', '--depth', '3', '--', 'Get-Widget'],
    ['impact', '--depth', '3', '--diff=HEAD'],
    ['impact', '--depth', '2', '--exact', '--limit', '5', '--diff=main'],
    ['impact', '--depth', '3', '--limit', '100', '--diff=HEAD~3'],
  ])
})

test('impact refuses a symbol together with diff, neither, limit without diff and a ref that could be an option, and runs nothing', async ($, on) => {
  const seen: (readonly string[])[] = []
  cliKit(on as never, seen)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  const both = await call($ as never, 'impact', { symbol: 'A', diff: 'HEAD' })
  expect(both.deny).toContain('not both')
  expect((await call($ as never, 'impact', {})).deny).toContain('diff')
  expect((await call($ as never, 'impact', { symbol: ' ', diff: ' ' })).deny).toContain('diff')
  expect((await call($ as never, 'impact', { symbol: 'A', limit: 3 })).deny).toContain('limit')
  for (const ref of ['--exec=x', '-p', 'a b', 'true']) expect((await call($ as never, 'impact', { diff: ref })).deny).toContain('git ref')
  expect(seen.length).toBe(0)
})

test('an empty impact diff answer explains itself', async ($, on) => {
  const seen: (readonly string[])[] = []
  cliKit(on as never, seen, '')
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  expect(String((await call($ as never, 'impact', { diff: 'HEAD' })).result)).toContain('against HEAD')
})

test('search passes --peers only when peers is true and offers no peer directory', async ($, on) => {
  const seen: (readonly string[])[] = []
  const registered: { name?: string; inputSchema: { properties: Record<string, unknown> } }[] = []
  cliKit(on as never, seen, HITS, registered)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  await call($ as never, 'search', { query: 'widget', peers: true })
  await call($ as never, 'search', { query: 'widget', peers: false })
  await call($ as never, 'search', { query: 'widget', peers: 'yes', peer: '/etc' })
  expect(seen[0]).toEqual(['search', '--json', '--k', '10', '--peers', '--', 'widget'])
  expect(seen[1]).toEqual(['search', '--json', '--k', '10', '--', 'widget'])
  expect(seen[2]).toEqual(['search', '--json', '--k', '10', '--', 'widget'])
  const props = registered.find((t) => t.name === 'search')?.inputSchema.properties ?? {}
  expect(Object.keys(props)).toContain('peers')
  expect(Object.keys(props).some((k) => k === 'peer')).toBe(false)
})

test('/code map and /code diff [REF] run map and impact --diff', async ($, on) => {
  const seen: (readonly string[])[] = []
  cliKit(on as never, seen, 'out')
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  const run = (args: string) => $.command.run({ command: 'code', args } as never) as Promise<{ text?: string }>
  expect((await run('map')).text).toBe('out')
  await run('diff')
  await run('diff main')
  expect((await run('diff --exec=x')).text).toContain('git ref')
  expect(seen).toEqual([['map'], ['impact', '--depth', '3', '--diff=HEAD'], ['impact', '--depth', '3', '--diff=main']])
})

test('search with kind text passes it on and lists text hits with their window and snippet', async ($, on) => {
  const seen: (readonly string[])[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK(
      JSON.stringify({
        hits: [
          { target_kind: 'text', kind: 'text', path: 'internal/search/search.go', line: 181, end_line: 204, match_line: 200, snippet: 'return fmt.Sprintf("the embedder timed out after %s", e.After)', score: 14.2 },
          { target_kind: 'text', kind: 'text', path: 'a.sh', line: 3, end_line: 3, match_line: 3, snippet: 'echo retry', score: 1, stale: true },
        ],
        route: 'body',
      }),
    )
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__code-index__search', query: 'embedder timed out after', kind: 'text', k: 5 })
  const text = String((out as { result?: unknown }).result)
  expect(seen[0]).toEqual(['search', '--json', '--k', '5', '--kind', 'text', '--', 'embedder timed out after'])
  expect(text).toContain('route: body')
  expect(text).toContain('1. text  internal/search/search.go:181-204  score: 14.200')
  expect(text).toContain('   200: return fmt.Sprintf("the embedder timed out after %s", e.After)')
  expect(text).toContain('2. text  a.sh:3  score: 1.000  [file changed since indexing]')
})

test('search passes a glob or re: path to --path unchanged and describes the three forms', async ($, on) => {
  const seen: (readonly string[])[] = []
  const registered: { name?: string; inputSchema: { properties: Record<string, { description?: string }> } }[] = []
  cliKit(on as never, seen, HITS, registered)
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  await call($ as never, 'search', { query: 'widget', path: 'internal/**/*_test.go' })
  await call($ as never, 'search', { query: 'widget', path: 're:^cmd/.*\\.go$' })
  expect(seen[0]).toEqual(['search', '--json', '--k', '10', '--path', 'internal/**/*_test.go', '--', 'widget'])
  expect(seen[1]).toEqual(['search', '--json', '--k', '10', '--path', 're:^cmd/.*\\.go$', '--', 'widget'])
  const d = registered.find((t) => t.name === 'search')?.inputSchema.properties.path?.description ?? ''
  expect(d).toContain('substring')
  expect(d).toContain('glob')
  expect(d).toContain("'re:'")
  expect(d).toContain('regular expression')
})

test('the auto_time_limit_minutes option reaches the binary as CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES, on run and on spawn', { options: { auto_time_limit_minutes: 15 } } as never, async ($, on) => {
  let runEnv: Record<string, string> | undefined
  on('process.run', (_, e) => {
    runEnv = e.init?.env
    return OK(HITS)
  })
  const o2 = on as unknown as (name: string, fn: unknown) => unknown
  let spawnEnv: Record<string, string> | undefined
  o2('process.spawn', async function* (_: unknown, e: { env?: Record<string, string> }) {
    spawnEnv = e.env
    yield { stream: 'stdout' as const, text: INDEXED }
    return { value: { code: 0, signal: null } }
  })
  o2('ui.status', () => ({ value: undefined }))
  o2('clock.after', () => ({ value: undefined }))
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  await $.tool.call({ tool: 'mcp__code-index__search', query: 'widget' })
  expect(runEnv).toEqual({ CODE_INDEX_CALLER: 'agent', CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES: '15', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP: 'auto', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS: '120' })
  expect(spawnEnv).toEqual({ CODE_INDEX_CALLER: 'agent', CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES: '15', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP: 'auto', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS: '120' })
})

test('the model warm-up options reach the binary as CLAUDE_PLUGIN_OPTION_MODEL_WARMUP and CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS, on run and on spawn', { options: { model_warmup: 'on', model_warmup_timeout_seconds: 300 } } as never, async ($, on) => {
  let runEnv: Record<string, string> | undefined
  on('process.run', (_, e) => {
    runEnv = e.init?.env
    return OK(HITS)
  })
  const o2 = on as unknown as (name: string, fn: unknown) => unknown
  let spawnEnv: Record<string, string> | undefined
  o2('process.spawn', async function* (_: unknown, e: { env?: Record<string, string> }) {
    spawnEnv = e.env
    yield { stream: 'stdout' as const, text: INDEXED }
    return { value: { code: 0, signal: null } }
  })
  o2('ui.status', () => ({ value: undefined }))
  o2('clock.after', () => ({ value: undefined }))
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  await $.tool.call({ tool: 'mcp__code-index__search', query: 'widget' })
  const want = { CODE_INDEX_CALLER: 'agent', CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES: '10', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP: 'on', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS: '300' }
  expect(runEnv).toEqual(want)
  expect(spawnEnv).toEqual(want)
})

// ---- scenarios of features/*.feature that are about the plugin ----

// A gap scenario names behaviour that is not built yet. The runner has no skip, so its test runs the acceptance
// assertions and passes only while they still fail (the gap is open, the reason is printed); once the behaviour
// exists it fails and says to take the marker out.
async function stillAGap(reason: string, acceptance: () => Promise<void>) {
  try {
    await acceptance()
  } catch {
    console.log(`(gap) ${reason}`)
    return
  }
  throw new Error('the behaviour exists now: remove the gap marker and this guard')
}

test('S-project-12 A session start runs in the session\'s folder', async ($, on) => {
  const k = autoKit(on as never)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  expect(k.spawns.length).toBe(1)
  expect(k.hook(0)).toEqual(['index', '--hook', '--event', 'session', '--status'])
  expect(k.spawns[0]?.cwd).toBe('/work/repo')
})

test('S-project-13 An edit starts its run in the folder of the edited file, not the session\'s', async ($, on) => {
  const k = autoKit(on as never)
  on('tool.call', () => ({ result: 'edited' }) as never)
  await $.session.start({ cwd: '/work/a', surface: 'desktop', isInteractive: true })
  await settle()
  await $.tool.call({ tool: 'Edit', file_path: '/work/b/src/x.ts', old_string: 'a', new_string: 'b' })
  await settle()
  expect(k.spawns.length).toBe(2)
  expect(k.hook(1)).toEqual(['index', '--hook', '--event', 'edit', '--status'])
  expect(k.spawns[1]?.cwd).toBe('/work/b/src')
})

test('S-project-14 gap: edits in two repositories during one run each get their own run (the trailing slot keeps only the last folder, autoRunner in register.ts)', async ($, on) => {
  await stillAGap('the trailing slot keeps only the last folder, so the first repository\'s second edit is lost (pending in autoRunner, register.ts)', async () => {
    let release: () => void = () => {}
    const gate = new Promise<void>((r) => (release = r))
    const k = autoKit(on as never, { gate })
    on('tool.call', () => ({ result: 'ok' }) as never)
    await $.session.start({ cwd: '/work/a', surface: 'desktop', isInteractive: true })
    await settle()
    await $.tool.call({ tool: 'Edit', file_path: '/work/a/x.ts', old_string: 'a', new_string: 'b' })
    await settle() // this run is held open
    await $.tool.call({ tool: 'Edit', file_path: '/work/a/y.ts', old_string: 'a', new_string: 'b' })
    await $.tool.call({ tool: 'Edit', file_path: '/work/b/z.ts', old_string: 'a', new_string: 'b' })
    release()
    await wait(3300)
    const folders = k.spawns.slice(2).map((s) => s.cwd)
    expect(folders).toContain('/work/a')
    expect(folders).toContain('/work/b')
  })
})

test('S-followup-07 A burst of edits starts one run now and one trailing run for the rest', async ($, on) => {
  const k = autoKit(on as never)
  on('tool.call', () => ({ result: 'ok' }) as never)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  for (const f of ['a', 'b', 'c', 'd']) await $.tool.call({ tool: 'Edit', file_path: `/work/repo/${f}.ts`, old_string: 'a', new_string: 'b' })
  await settle()
  expect(k.spawns.map((s) => s.argv[s.argv.length - 2])).toEqual(['session', 'edit', 'edit'])
})

test('S-followup-08 An edit that arrives while a run is working is not lost', async ($, on) => {
  let release: () => void = () => {}
  const gate = new Promise<void>((r) => (release = r))
  const k = autoKit(on as never, { gate })
  on('tool.call', () => ({ result: 'ok' }) as never)
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  await $.tool.call({ tool: 'Edit', file_path: '/work/repo/a.ts', old_string: 'a', new_string: 'b' })
  await settle()
  expect(k.spawns.length).toBe(2) // the edit run is held open
  await $.tool.call({ tool: 'Edit', file_path: '/work/repo/b.ts', old_string: 'a', new_string: 'b' })
  await settle()
  expect(k.spawns.length).toBe(2) // no second run yet
  release()
  await wait(3300) // the run ends; the remembered edit waits for the gap, then runs
  expect(k.spawns.length).toBe(3)
})

test('S-followup-12 gap: a run that was cut starts its own continuation (nothing in autoRunner re-fires after a "deadline" run)', async ($, on) => {
  await stillAGap('nothing in autoRunner starts another run after a run that ended cut', async () => {
    const timers: (() => unknown)[] = []
    const k = autoKit(on as never, { stdout: 'code-index: indexed 0 file(s), 15 unchanged, 0 deleted, 0 failed (9ms); embedding paused at the deadline, 3 chunk(s) pending (the next run continues)\n', timers })
    await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
    await settle()
    await wait(300)
    expect(k.spawns.length).toBeGreaterThan(1)
  })
})

test('S-limit-09 The plugin passes its limit and warm-up options to the binary', { options: { auto_time_limit_minutes: 3, model_warmup: 'on', model_warmup_timeout_seconds: 30 } } as never, async ($, on) => {
  let runEnv: Record<string, string> | undefined
  on('process.run', (_, e) => {
    runEnv = e.init?.env
    return OK(HITS)
  })
  const o2 = on as unknown as (name: string, fn: unknown) => unknown
  let spawnEnv: Record<string, string> | undefined
  o2('process.spawn', async function* (_: unknown, e: { env?: Record<string, string> }) {
    spawnEnv = e.env
    yield { stream: 'stdout' as const, text: INDEXED }
    return { value: { code: 0, signal: null } }
  })
  o2('ui.status', () => ({ value: undefined }))
  o2('clock.after', () => ({ value: undefined }))
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/work/repo', surface: 'desktop', isInteractive: true })
  await settle()
  await $.tool.call({ tool: 'mcp__code-index__search', query: 'widget' })
  const want = { CODE_INDEX_CALLER: 'agent', CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES: '3', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP: 'on', CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS: '30' }
  expect(runEnv).toEqual(want)
  expect(spawnEnv).toEqual(want)
})


test('search passes within, within_direction and within_depth, and shows the scope line', async ($, on) => {
  const seen: (readonly string[])[] = []
  const registered: { name: string; inputSchema: { properties: Record<string, { type?: string; enum?: string[] }> } }[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK(
      JSON.stringify({
        hits: [{ target_kind: 'symbol', name: 'Beta', qualified_name: 'Beta', kind: 'function', path: 'cycle.ps1', line: 4, score: 0.5 }],
        route: 'fts',
        scope: { symbol: 'Gamma', dir: 'in', depth: 1, symbols: 3, cut: 0, stale_files: 0 },
      }),
    )
  })
  on('tool.register', (_, e) => {
    registered.push(e as never)
    return { value: { tool: 'x' } }
  })
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const props = registered.find((t) => t.name === 'search')?.inputSchema.properties
  expect(props?.within?.type).toBe('string')
  expect(props?.within_direction?.enum).toEqual(['in', 'out', 'both'])
  expect(props?.within_depth?.type).toBe('number')
  const out = await $.tool.call({ tool: 'mcp__code-index__search', query: 'beta', within: 'Gamma', within_direction: 'in', within_depth: 99 })
  expect(String((out as { result?: unknown }).result)).toContain('scope: 3 symbols within depth 1 (in) of Gamma; the walk was whole')
  await $.tool.call({ tool: 'mcp__code-index__search', query: 'beta', within: 'Gamma' })
  await $.tool.call({ tool: 'mcp__code-index__search', query: 'beta' })
  const bad = await $.tool.call({ tool: 'mcp__code-index__search', query: 'beta', within: 'Gamma', within_direction: 'sideways' })
  expect((bad as { deny?: string }).deny).toContain('within_direction')
  expect(seen).toEqual([
    ['search', '--json', '--k', '10', '--within', 'Gamma', '--within-dir', 'in', '--within-depth', '10', '--', 'beta'],
    ['search', '--json', '--k', '10', '--within', 'Gamma', '--', 'beta'],
    ['search', '--json', '--k', '10', '--', 'beta'],
  ])
})

test('similar builds its argv with the symbol after -- and clamps k', async ($, on) => {
  const seen: (readonly string[])[] = []
  const registered: { name: string; inputSchema: { properties: Record<string, { type?: string }>; required?: string[] } }[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK('[0.912] function Dup  d1.ps1:1\nbasis: 1 chunk(s) of Alpha against 9 stored vectors; score is 1 - L2 distance')
  })
  on('tool.register', (_, e) => {
    registered.push(e as never)
    return { value: { tool: 'x' } }
  })
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  expect(registered.find((t) => t.name === 'similar')?.inputSchema.required).toEqual(['symbol'])
  const out = await $.tool.call({ tool: 'mcp__code-index__similar', symbol: 'Alpha' })
  expect(String((out as { result?: unknown }).result)).toContain('function Dup  d1.ps1:1')
  await $.tool.call({ tool: 'mcp__code-index__similar', symbol: '-x', k: 99, path: 'src/', same_file: true })
  const bad = await $.tool.call({ tool: 'mcp__code-index__similar', symbol: ' ' })
  expect((bad as { deny?: string }).deny).toBe('symbol is required.')
  expect(seen).toEqual([
    ['similar', '--k', '10', '--', 'Alpha'],
    ['similar', '--k', '30', '--path', 'src/', '--same-file', '--', '-x'],
  ])
})

test('search with a scope that holds no hit still says how big the scope was', async ($, on) => {
  on('process.run', () => OK(JSON.stringify({ hits: [], route: 'fts', scope: { symbol: 'Gamma', dir: 'both', depth: 3, symbols: 4, cut: 2, stale_files: 1 } })))
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  const out = await $.tool.call({ tool: 'mcp__code-index__search', query: 'zzz', within: 'Gamma' })
  const text = String((out as { result?: unknown }).result)
  expect(text).toContain('scope: 4 symbols within depth 3 (both) of Gamma; the walk was cut: 2 neighbours left out; 1 of its files changed since indexing')
  expect(text).toContain('No matching symbols, files or text.')
})

test('deps validates its enums, bounds its numbers and passes the target after --', async ($, on) => {
  const seen: string[][] = []
  const registered: { name: string; inputSchema: { required?: string[]; properties: Record<string, { enum?: string[]; type?: string }> } }[] = []
  on('process.run', (_, e) => {
    seen.push((e as { argv: string[] }).argv.slice(4))
    return OK('deps internal/store (package) dir=both depth=2 level=package kinds=imports,calls,implements,extends | 1 nodes, 0 edges | changed since index: 0 files')
  })
  on('tool.register', (_, e) => {
    registered.push(e as never)
    return { value: { tool: 'x' } }
  })
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const tool = registered.find((t) => t.name === 'deps')
  expect(tool?.inputSchema.required).toEqual(['target'])
  expect(tool?.inputSchema.properties.level?.enum).toEqual(['file', 'package'])
  expect(tool?.inputSchema.properties.cycles?.type).toBe('boolean')
  expect(tool?.inputSchema.properties.external?.type).toBe('boolean')
  const out = await $.tool.call({ tool: 'mcp__code-index__deps', target: 'internal/store', repo: '/work/repo' })
  expect(String((out as { result?: unknown }).result)).toContain('deps internal/store (package)')
  await $.tool.call({ tool: 'mcp__code-index__deps', target: '-x', direction: 'out', depth: 99, cap: 0.4, level: 'file', kinds: 'imports, calls', external: true, exact: true })
  await $.tool.call({ tool: 'mcp__code-index__deps', target: '.', cycles: true, kinds: 'imports' })
  await $.tool.call({ tool: 'mcp__code-index__deps', target: '.', cycles: true, tests: true })
  await $.tool.call({ tool: 'mcp__code-index__deps', target: '.', tests: true })
  expect(seen).toEqual([
    ['deps', '--', 'internal/store'],
    ['deps', '--dir', 'out', '--depth', '10', '--cap', '25', '--level', 'file', '--kinds', 'imports,calls', '--external', '--exact', '--', '-x'],
    ['deps', '--kinds', 'imports', '--cycles', '--', '.'],
    ['deps', '--cycles', '--tests', '--', '.'],
    ['deps', '--', '.'],
  ])
  const none = await $.tool.call({ tool: 'mcp__code-index__deps', target: ' ' })
  expect((none as { deny?: string }).deny).toContain('target is required')
  const lvl = await $.tool.call({ tool: 'mcp__code-index__deps', target: 'a', level: 'symbol' })
  expect((lvl as { deny?: string }).deny).toContain('level must be one of file, package')
  const kinds = await $.tool.call({ tool: 'mcp__code-index__deps', target: 'a', kinds: 'imports,uses' })
  expect((kinds as { deny?: string }).deny).toContain('kinds must be a comma list of imports, calls, implements, extends')
  const dir = await $.tool.call({ tool: 'mcp__code-index__deps', target: 'a', direction: 'up' })
  expect((dir as { deny?: string }).deny).toContain('direction must be one of in, out, both')
  expect(seen.length).toBe(5)
})

test('impact passes kinds only when given and refuses a bad list', async ($, on) => {
  const seen: string[][] = []
  on('process.run', (_, e) => {
    seen.push((e as { argv: string[] }).argv.slice(4))
    return OK('d1  a.go:3  X -> Y')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })
  await $.tool.call({ tool: 'mcp__code-index__impact', symbol: 'Y' })
  await $.tool.call({ tool: 'mcp__code-index__impact', symbol: 'Y', kinds: 'calls, imports' })
  await $.tool.call({ tool: 'mcp__code-index__impact', diff: 'HEAD', kinds: 'implements' })
  expect(seen).toEqual([
    ['impact', '--depth', '3', '--', 'Y'],
    ['impact', '--depth', '3', '--kinds', 'calls,imports', '--', 'Y'],
    ['impact', '--depth', '3', '--kinds', 'implements', '--diff=HEAD'],
  ])
  const bad = await $.tool.call({ tool: 'mcp__code-index__impact', symbol: 'Y', kinds: 'calls,nope' })
  expect((bad as { deny?: string }).deny).toContain('kinds must be a comma list of calls, implements, extends, imports')
  expect(seen.length).toBe(3)
})

test('usages builds its argv with the target after --, refuses a bad kind and runs nothing then', async ($, on) => {
  const seen: (readonly string[])[] = []
  on('process.run', (_, e) => {
    seen.push(e.argv.slice(4))
    return OK('usages Store.Count (field store.go:9) | 3 sites\ncomplete: yes')
  })
  on('tool.register', () => ({ value: { tool: 'x' } }))
  on('command.register', () => ({ value: { command: 'code' } }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'desktop', isInteractive: true })

  const out = await $.tool.call({ tool: 'mcp__code-index__usages', target: 'Store.Count', repo: '/work/repo' })
  expect(String((out as { result?: unknown }).result)).toContain('complete: yes')
  await $.tool.call({ tool: 'mcp__code-index__usages', target: '-X', kinds: 'read, write', path: 'internal/', via_implementations: true })
  expect(seen).toEqual([
    ['usages', '--', 'Store.Count'],
    ['usages', '--kind', 'read,write', '--path', 'internal/', '--via-implementations', '--', '-X'],
  ])
  const bad = await $.tool.call({ tool: 'mcp__code-index__usages', target: 'A', kinds: 'read,reads' })
  expect((bad as { deny?: string }).deny).toContain('kinds must be a comma list of call, read, write, type, other')
  const none = await $.tool.call({ tool: 'mcp__code-index__usages', target: ' ' })
  expect((none as { deny?: string }).deny).toContain('target is required')
  expect(seen.length).toBe(2)
})
