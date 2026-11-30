# bench: does the index beat grep?

`bench/indexvsgrep` is a deterministic benchmark with no model in it. For a set of
questions with a hand-verified ground truth it runs two fixed command sequences,
one that uses the `code-index` commands and one that uses `grep` or `rg` plus
file reads, and compares what each one costs (commands, output bytes, an
estimated token count, wall time) and how correct it is (recall and precision
against the ground truth).

It models an assistant's behaviour with fixed strategies. It does not measure what
a live model chooses to do and it does not measure token billing. See
[Limits](#limits).

## Run it

The questions describe one exact tree, the tracked files of commit `b9e0c5d`, the parent of the commit that added `bench/`
of this repository. Export that tree into an empty directory and run the harness
on the copy. Do not point `--repo` at a working copy that contains `bench/`: their text would be grepped and indexed too, and the line numbers
of the ground truth would not match a different commit (the harness refuses to run
when an expected file is missing or a range falls past the end of a file).

```sh
# the binary under test, built from this worktree
GOTOOLCHAIN=auto go build -o /private/tmp/code-index/bench-bin/code-index ./cmd/code-index

# the tree the questions describe
mkdir -p /private/tmp/code-index/bench-src
git archive b9e0c5d | tar -x -C /private/tmp/code-index/bench-src

# run (builds a fresh index into a temp directory, prints text tables)
GOTOOLCHAIN=auto go run ./bench/indexvsgrep \
  --repo /private/tmp/code-index/bench-src \
  --binary /private/tmp/code-index/bench-bin/code-index
```

Flags:

| flag | meaning |
|---|---|
| `--repo DIR` | the tree to benchmark (required) |
| `--binary PATH` | the `code-index` binary under test (default: `code-index` on `PATH`) |
| `--questions FILE` | a question file; default is the embedded `bench/indexvsgrep/questions.json` |
| `--json` | the full report as JSON: every command with its bytes and time, every cited location |
| `--md` | the results as Markdown tables |
| `--repeat N` | run each command N times, report the median wall time (default 3) |
| `--db PATH` | reuse an existing index instead of building one |
| `--only ID,ID` | run only these questions |
| `--grep` | use `grep -rn` even when `rg` is on `PATH` |
| `--read window\|file` | the grep strategy reads 50-line windows (default) or whole files |
| `--read-top-k N`, `--read-before N`, `--read-after N` | the read parameters (defaults below) |
| `--embed-model NAME` | turn the embedder on with a local Ollama model (default: off) |

The benchmark is not a Go test, so `go test ./...` does not run it. The scoring
functions have unit tests (`go test ./bench/...`) that also run on Windows.

What the harness does to your machine: it creates a temp directory, builds the index
there (`CODE_INDEX_DB` points into it), points `CODE_INDEX_CONFIG` at a file that does
not exist (the binary then discovers languages from `PATH` and writes nothing, and
`~/.config/code-index/config.json` is not read), sets `CODE_INDEX_AUTO=off`, drops every
other `CODE_INDEX_*` variable from the environment, and removes the temp directory when
it ends. The repository copy gets no `.index/` directory. Language discovery looks at
`PATH` and, for the PowerShell language server, reads `~/.claude/plugins/cache`; nothing is
written there.

## The questions

A question file is JSON: `{"description", "corpus", "method", "questions": [...]}`. Each
question has:

| field | meaning |
|---|---|
| `id` | `D01`, `C03`, `I02`, `K05`: kind letter and a number |
| `kind` | `definition` (where is X defined), `callers` (who calls X), `impact` (what breaks if X changes: callers up to three levels), `concept` (where is a behaviour handled) |
| `symbol` | the name an assistant has (definition, callers, impact) |
| `query` | concept: the natural-language question passed to `code-index search` |
| `grep` | concept: the regular expression the grep strategy runs (case-insensitive) |
| `defined_in` | callers, impact: the file of the definition asked about; used to pick the candidate when a name is ambiguous |
| `expected` | the ground truth: a list of `file` or `file:START-END` items (1-based, inclusive, slash-separated paths relative to the repo root) |
| `notes` | why the question is in the set, and where grep or the index is expected to struggle |
| `verified` | how the ground truth was established |

The ground truth must be built by reading the code. Both strategies are scored against
it; nothing is taken from their output. The `method` field of the shipped file says how
each kind was verified, and discloses what the author saw while building it.

## The two strategies

Both run in the repository directory. Every command's output is captured as an
assistant would see it (stdout followed by stderr) and its bytes are counted.

### grep strategy

Uses `rg` when it is on `PATH` (the report says which tool and version; `--grep` forces
`grep -rn`). Searches run over the whole tree, with hits sorted by path and line so that
runs are repeatable. One command shows at most `maxGrepLines` = 200 lines; what is shown is what is counted.

| kind | commands |
|---|---|
| definition | `rg -n -F -w SYMBOL`; then read a window around one anchor in each of the top K files |
| concept | `rg -n -i -e GREP`; then read a window around the first hit of each of the top K files |
| callers | `rg -n -F -w SYMBOL`; then read a window around each of up to 8 hits that are neither comments nor declarations |
| impact | hop 1 `rg -n -F -w SYMBOL`; the enclosing functions of up to 8 non-comment, non-declaration hits are found and read; hop 2 `rg -w` over their names (at most 8, joined with `\|`); the same again for hop 3, whose hits are not read |

Choices, and why:

- **Top files** are ranked by number of hits, ties by path. For a definition the anchor is
  the first declaration-like hit that contains the symbol (a line starting with `func`,
  `function`, `def`, `sub`, `class`, `type`, `interface` or `struct`), else the first hit.
  For a concept it is the first hit of the file.
- **K = 3 files.** An assistant rarely opens more than a handful of files for one question.
- **Window = 10 lines above the anchor, the anchor, 39 lines below: 50 lines.** In the
  benchmarked sources a function has a median of 11 lines, a 75th percentile of 22 and a 90th
  percentile of 42 (counted on the 671 functions of the non-test Go files), so a 50-line
  window holds the declaration and body of nine functions in ten. Overlapping windows in one file
  are merged. Every merged window is one tool call and costs the bytes of its lines (each line plus
  one newline). `--read file` reads whole files instead, to bracket the cost from above.
- **200 lines per command** is a round cap: tools that run grep for an assistant truncate long
  output, and an unbounded dump of a common name would not be a fair model. It is a constant,
  not a figure taken from any product.
- **Enclosing function** (impact): the nearest `func` line (or `function`, `def`, `sub`) above
  the hit, found by the harness at no cost beyond the window it reads. Names of `init`, `main`,
  tests and benchmarks and names shorter than three characters are not searched again because
  nothing calls them by name. Three hops match the index's default depth of 3.
- **Not modelled:** an assistant that reads more cleverly, that refines a grep after seeing
  noise, that uses a language server, or that reads whole files when it should read windows.
  The `grep output only` row shows the cost and recall of the first command alone.

### index strategy

| kind | commands |
|---|---|
| definition | `code-index search SYMBOL` |
| concept | `code-index search "QUERY"` (names, signatures, docs, summaries and, since the body leg, the text of the files; a text hit cites its 24-line window) |
| callers | `code-index callers SYMBOL`; if the output says the name is ambiguous, `code-index callers PATH:LINE` for the candidate in the question's `defined_in` file |
| impact | `code-index impact SYMBOL` (default depth 3), with the same disambiguation step |

For definition and concept questions a second figure, `index + reads`, adds the same
confirming reads the grep strategy gets: a 50-line window around the first location of each
of the first K files that the output named. Callers and impact output already is the call
site, so the figure equals `index` there. The listing of candidates printed by an ambiguous
command is counted in bytes and its locations count as cited locations.

## Metrics

- **Calls**: commands plus file reads (every merged window is a read). The index strategy has no reads except in the `index + reads` row.
- **Bytes**: output bytes of the commands plus the bytes of the lines read. The read time is not measured (simulated at the cost of reading from the page cache), so wall time compares commands only.
- **Estimated tokens**: `ceil(bytes / 4)`. This is a rule of thumb, not a tokenizer count. Code and path-heavy text usually tokenizes worse than 4 bytes per token, so absolute token figures are a floor; the ratio between the strategies is the useful number.
- **Wall time**: the median of `--repeat` runs of each command, summed over the commands. The index commands are a separate process each time (open the database, start the SQLite runtime); `rg` is faster per command. Reads are not timed.
- **Cited location**: a `path:line` or `path:start-end` that a command printed. For grep that is each hit line. For the index it is every token of that shape in the output whose path exists in the tree (so a `search` hit, the `file:` line of `show`, a call site in `callers` or `impact`). Duplicates count once.
- **A cited or read interval matches an item** when they are in the same file and, for a range item, share at least one line. A whole-file item matches any interval of its file. This is lenient: a 50-line window that touches the first line of a 100-line range counts, so it favours the strategy that reads. It is the same rule for both strategies.
- **Recall** = items found / items expected. An item is found when any cited location or read window matches it.
- **Precision** = cited locations that match some expected item / cited locations. Reads count for recall only: the file was named by a hit, so a window adds no new location to cite. A strategy that cites nothing has no precision (`n/a`) and is left out of the precision average. For callers and impact, the expected items are the ranges of the calling functions, so a call-site line inside a caller is relevant, while the declaration line, a comment and a string in a test are not.
- Per kind: median and total of bytes, tokens, calls, median wall time, and the macro mean of recall and precision over the questions.

## Limits

- It models fixed strategies. A live assistant picks its own commands, reads more or less, and may combine both tools. The modelled grep assistant is competent and patient (it reads exactly the right kind of window, finds enclosing functions for free); the modelled index assistant is passive (it runs one command and stops). Neither is a measurement of a model.
- Token counts are estimates (bytes / 4). No real billing, caching or context-window effects are measured.
- Ground truth was written by one person reading one repository. The repository is a Go program with some shell and PowerShell test fixtures; results may differ for other languages, larger repositories, or code whose call graph a language server resolves less well. The repository is also the one the index was developed on.
- For callers and impact the truth is derived from `rg` and reading, so a whole-word grep finds every expected item by construction and grep recall on those kinds says little. The benchmark's value there is cost and noise (precision). The index independently agreed with the truth, which cross-checks both.
- The concept questions' grep patterns and query texts were written by someone who had read the code, which helps both strategies compared with a cold assistant.
- Semantic (vector) search needs an embedder. The baseline run has the embedder off, so `search` uses the trigram name index and full-text search only. Concept questions are where an embedder would help, so the baseline understates the index on those; `--embed-model` produces a supplementary run.
- The call graph depends on the language servers found on the machine. `code-index doctor` lists them, the harness records the `doctor` lines for language servers, the embedder and the summarizer. A machine without `gopls` has no Go call graph and `callers` and `impact` would be empty.
- A body text hit cites its whole 24-line window. A window shares a line with an expected range more easily than a single line does, so the overlap rule above favours the body leg; counting only the line that matched gives lower concept recall.
- Wall times are from one machine and include a process start per index command. Reads are not timed.
- The index is built once, at the start, on a fresh copy, and not changed. A repeat build of the same tree should give the same commands and bytes; wall times vary.
- `callers`/`impact` follow what the language server reports as references, including function values (`open = lsp.Start`); the ground truth counts those as uses too. Dynamic dispatch through a table (the command table in `cmd/code-index/main.go`) is not followed by either.

## Live mode (optional design, not run)

Not run, not implemented. Nothing in this directory starts a `claude` session or reads or writes a Claude profile.

What it would measure that this benchmark cannot: the commands a model really chooses, how many turns it takes, and the token usage it is billed for, with and without the plugin, on the same questions.

Design sketch:

1. Prepare two throwaway profiles in temporary directories (never the real one), one with the plugin installed (`claude plugin marketplace add ...` then `claude plugin install code-index@...`, as `test/smoke/smoke.sh` does) and one without it, each with only the tools the arm should have. Point the harness at the profile with an environment variable or flag documented by the installed CLI (to be verified; this note does not name one).
2. Index the benchmark tree once into a temp database so both arms see the same repository, and let the plugin arm find it (for example with `CODE_INDEX_DB` and `CODE_INDEX_CONFIG`, as this harness does).
3. For every question, ask the same prompt in both arms through the non-interactive mode: `claude -p "<question>" --output-format json` (the smoke test uses `claude -p ... --output-format stream-json --verbose --allowedTools ...`, so those flags exist; the exact set of allowed tool names for the grep arm, for example `Grep`, `Read` and `Glob`, and for the index arm, `mcp__code-index__search`, `__show`, `__callers`, `__impact`, is to be taken from the plugin's `register.ts`). Run each question several times per arm, because a model's answers vary.
4. Read from the JSON result the number of turns, the tool calls and the token usage. The field names (a `usage` object with input, output and cache token counts, a cost field, a turn count) must be verified against the output of the installed CLI before they are relied on; they are not asserted here.
5. Score the final answer text against the same `expected` items: extract `path:line` tokens and apply the same matching rule. Report per-kind medians of tokens, turns and tool calls, and recall and precision, with the spread over repeats.
6. Keep the question file, the scoring code and the report format of this harness, so the two benchmarks answer the same questions.

Open issues for a live run: prompt wording is itself a variable, a model may ignore the index tools unless told to use them (the plugin adds guidance to the system prompt when an index exists), cached tokens complicate cost comparisons, and a live run costs money and needs network access, which is why it is a design note here.
