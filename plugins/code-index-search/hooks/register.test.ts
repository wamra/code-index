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
  expect(registered.map((t) => t.name)).toEqual(['search', 'show', 'chunks', 'summarize', 'callers', 'callees', 'impact'])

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
