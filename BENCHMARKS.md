# Benchmarks: code-index versus grep

Question: for what a coding assistant asks of a repository, does the index give the right answer with less output (fewer tokens, fewer tool calls) than grep plus reading files?

Short answer, on this repository and these 31 questions: for **definition, callers and impact** questions the index returns the same items (all of them) in between 6 times (against grep's first command alone) and 17 times (against grep plus reads) fewer total bytes, with one command (two for an ambiguous name) instead of a median of four or five, and with far less noise. For **concept** questions grep finds more: the index found 5 of 17 expected locations (embedder off) against 15 for grep, and returned nothing relevant for three of eight questions. The index is also about three times slower per command than `rg` (about 35 ms against 11 ms here).

This is a benchmark of fixed command sequences, not of a live model. Read the limits in [bench/README.md](bench/README.md) before quoting a number: tokens are estimated as bytes/4, the callers and impact ground truth is derived from `rg` so grep recall there is 100% by construction, and the question set is small and from one repository.

## Setup

| | |
|---|---|
| date | 2026-11-28 |
| corpus | the tracked files of commit `e5d7e6c` (`git archive e5d7e6c` into an empty directory; `bench/` and this file are not in it): 181 indexed files, 2609 symbols, 2395 chunks, 5409 call edges |
| binary under test | built from this worktree (module version string `v0.6.1-0.20261128211754-aa5b29542468`; its non-`bench/` sources are those of `e5d7e6c`) |
| harness | `bench/indexvsgrep`, commit `aa5b295` (this file was added after it) |
| machine | Apple M1 Ultra (20 CPUs), 128 GiB, macOS 26.5.1, arm64; Go 1.27.4 |
| grep tool | `rg` (ripgrep 15.1.0); a run with BSD `grep -rn` is summarised below |
| language servers found by `code-index doctor` | `gopls` v0.24.0 (Go, 156 files indexed), `bash-language-server` 5.6.0 (bash, 18 files), `pwsh` 7.4.5 (PowerShell, with the built-in `powershell-ast` extractor, 7 files), `clangd` (Apple 21.0.0; C, 0 files). The Go call graph comes from `gopls` call hierarchy (edge confidence `exact`) |
| embedder | **off in the baseline** (`doctor`: "not configured: search uses names and full text only"). An Ollama server with `embeddinggemma` (the default embedding model) and several other embedding models was installed; a supplementary run with it on is reported below |
| index build | about 19 s for the fresh copy, embedder off; about 51 s with `embeddinggemma` on |
| config | `CODE_INDEX_CONFIG` pointed at a file that does not exist (languages discovered from `PATH`), `CODE_INDEX_DB` in a temp directory, `CODE_INDEX_AUTO=off`; the user's config was not read or written and no `.index/` was created |
| read model for grep | top 3 files, 50-line windows (10 above the anchor, 39 below), at most 200 lines per grep command (see bench/README.md for the reasons) |

Re-run:

```sh
GOTOOLCHAIN=auto go build -o /private/tmp/code-index/bench-bin/code-index ./cmd/code-index
mkdir -p /private/tmp/code-index/bench-src && git archive e5d7e6c | tar -x -C /private/tmp/code-index/bench-src
GOTOOLCHAIN=auto go run ./bench/indexvsgrep --repo /private/tmp/code-index/bench-src --binary /private/tmp/code-index/bench-bin/code-index --md
```

Byte counts and recall are identical between runs; wall times vary by a few milliseconds. The tables below come from the `--md` output of one run, apart from the two supplementary sections.

## Reading the numbers

Four rows per kind: `grep + reads` is the full modelled grep assistant, `grep output only` is its first command alone (no reads), `index` is the index commands alone, `index + reads` gives the index the same confirming reads (definition and concept only). The fairest pairs are `grep output only` against `index` (same stage: what a first command shows) and `grep + reads` against `index + reads` (both confirmed by reading). In this model the reads never raise grep's recall on any of the 31 questions (grep recall with and without reads is identical), so for grep they are pure cost; they exist to confirm, as an assistant would.

### Results per kind

Bytes and tokens are the output the assistant would have to read: grep output plus the lines read for the grep strategy, command output for the index. Tokens are estimated as bytes/4. Recall and precision are macro means over the questions of the kind; precision averages over the questions where the strategy printed at least one location (the count is in brackets).

| kind | n | strategy | median bytes | total bytes | median est. tokens | total est. tokens | median calls | total calls | median ms | recall | precision |
|---|---|---|---|---|---|---|---|---|---|---|---|
| definition | 8 | grep + reads | 5749 | 79313 | 1438 | 19832 | 4 | 29 | 11 | 100% | 19% (8/8) |
| definition | 8 | grep output only | 883 | 43084 | 221 | 10773 | 1 | 8 | 11 | 100% | 19% (8/8) |
| definition | 8 | index | 255 | 4643 | 64 | 1163 | 1 | 8 | 36 | 100% | 68% (8/8) |
| definition | 8 | index + reads | 2228 | 26365 | 557 | 6594 | 3 | 24 | 36 | 100% | 68% (8/8) |
| callers | 9 | grep + reads | 7286 | 108573 | 1822 | 27146 | 5 | 48 | 11 | 100% | 50% (9/9) |
| callers | 9 | grep output only | 1006 | 36178 | 252 | 9048 | 1 | 9 | 11 | 100% | 50% (9/9) |
| callers | 9 | index | 506 | 6290 | 127 | 1577 | 1 | 10 | 32 | 100% | 97% (9/9) |
| callers | 9 | index + reads | 506 | 6290 | 127 | 1577 | 1 | 10 | 32 | 100% | 97% (9/9) |
| impact | 6 | grep + reads | 9008 | 78397 | 2252 | 19601 | 5 | 39 | 31 | 100% | 56% (6/6) |
| impact | 6 | grep output only | 1396 | 36677 | 349 | 9171 | 3 | 17 | 31 | 100% | 56% (6/6) |
| impact | 6 | index | 766 | 5621 | 192 | 1407 | 1 | 6 | 33 | 100% | 100% (6/6) |
| impact | 6 | index + reads | 766 | 5621 | 192 | 1407 | 1 | 6 | 33 | 100% | 100% (6/6) |
| concept | 8 | grep + reads | 13544 | 112657 | 3386 | 28167 | 4 | 32 | 11 | 90% | 14% (8/8) |
| concept | 8 | grep output only | 7491 | 67019 | 1873 | 16758 | 1 | 8 | 11 | 90% | 14% (8/8) |
| concept | 8 | index | 1357 | 10735 | 340 | 2688 | 1 | 8 | 39 | 35% | 8% (8/8) |
| concept | 8 | index + reads | 5949 | 47144 | 1488 | 11790 | 4 | 31 | 39 | 35% | 8% (8/8) |
| all | 31 | grep + reads | 9008 | 378940 | 2252 | 94746 | 4 | 148 | 11 | 97% | 34% (31/31) |
| all | 31 | grep output only | 1830 | 182958 | 458 | 45750 | 1 | 42 | 11 | 97% | 34% (31/31) |
| all | 31 | index | 947 | 27289 | 237 | 6835 | 1 | 32 | 36 | 83% | 67% (31/31) |
| all | 31 | index + reads | 1647 | 85420 | 412 | 21368 | 2 | 71 | 36 | 83% | 67% (31/31) |

### Head to head, per kind

| kind | n | index output smaller than grep + reads | index output smaller than grep output only | index recall >= grep | grep recall > index | items found grep / index / expected | questions with recall 0: grep / index |
|---|---|---|---|---|---|---|---|
| definition | 8 | 8 | 7 | 8 | 0 | 15 / 15 / 15 | 0 / 0 |
| callers | 9 | 9 | 9 | 9 | 0 | 59 / 59 / 59 | 0 / 0 |
| impact | 6 | 6 | 6 | 6 | 0 | 45 / 45 / 45 | 0 / 0 |
| concept | 8 | 8 | 7 | 2 | 6 | 15 / 5 / 17 | 0 / 3 |
| all | 31 | 31 | 29 | 25 | 6 | 134 / 124 / 136 | 0 / 3 |

### Results per question

`calls` counts commands plus file reads. `rec` is recall, `prec` precision (n/a: nothing cited). `grep-only` is the grep strategy without its read steps; `index+reads` adds the same confirming reads to the index strategy (definition and concept questions; identical to `index` for callers and impact).

| id | kind | question | expected | grep calls | grep bytes | grep rec | grep prec | grep-only bytes | grep-only rec | index calls | index bytes | index rec | index prec | index+reads bytes | index+reads rec |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| D01 | definition | globToRegexp | 1 | 2 | 1162 | 100% | 50% | 133 | 100% | 1 | 116 | 100% | 100% | 1145 | 100% |
| D02 | definition | LooksLikeIdentifier | 1 | 4 | 3511 | 100% | 20% | 376 | 100% | 1 | 255 | 100% | 50% | 2228 | 100% |
| D03 | definition | cmdImpact | 1 | 3 | 4729 | 100% | 50% | 212 | 100% | 1 | 146 | 100% | 100% | 1692 | 100% |
| D04 | definition | Hit | 1 | 4 | 6544 | 100% | 9% | 883 | 100% | 1 | 1038 | 100% | 60% | 7293 | 100% |
| D05 | definition | ErrDailyCap | 2 | 4 | 5749 | 100% | 15% | 1120 | 100% | 1 | 796 | 100% | 50% | 3735 | 100% |
| D06 | definition | Run | 3 | 4 | 19566 | 100% | 2% | 13882 | 100% | 1 | 1229 | 100% | 30% | 5470 | 100% |
| D07 | definition | Close | 5 | 4 | 16901 | 100% | 4% | 11120 | 100% | 1 | 947 | 100% | 50% | 4091 | 100% |
| D08 | definition | Get-Widget | 1 | 4 | 21151 | 100% | 1% | 15358 | 100% | 1 | 116 | 100% | 100% | 711 | 100% |
| C01 | callers | Staleness | 4 | 5 | 6587 | 100% | 67% | 577 | 100% | 1 | 278 | 100% | 100% | 278 | 100% |
| C02 | callers | EnsureExcluded | 5 | 5 | 8491 | 100% | 73% | 1006 | 100% | 1 | 600 | 100% | 100% | 600 | 100% |
| C03 | callers | LooksLikeIdentifier | 2 | 3 | 2728 | 100% | 60% | 376 | 100% | 1 | 237 | 100% | 100% | 237 | 100% |
| C04 | callers | resolveSymbol | 4 | 5 | 6784 | 100% | 67% | 574 | 100% | 1 | 285 | 100% | 100% | 285 | 100% |
| C05 | callers | newEmbedder | 3 | 5 | 7286 | 100% | 67% | 520 | 100% | 1 | 283 | 100% | 100% | 283 | 100% |
| C06 | callers | Open | 25 | 7 | 19814 | 100% | 44% | 7447 | 100% | 1 | 2501 | 100% | 100% | 2501 | 100% |
| C07 | callers | Parse | 4 | 5 | 6283 | 100% | 54% | 1122 | 100% | 1 | 506 | 100% | 100% | 506 | 100% |
| C08 | callers | Start | 6 | 5 | 20139 | 100% | 9% | 10674 | 100% | 1 | 570 | 100% | 100% | 570 | 100% |
| C09 | callers | Run | 6 | 8 | 30461 | 100% | 7% | 13882 | 100% | 2 | 1030 | 100% | 75% | 1030 | 100% |
| I01 | impact | noEdgesNote | 5 | 7 | 9008 | 100% | 92% | 1217 | 100% | 1 | 600 | 100% | 100% | 600 | 100% |
| I02 | impact | globToRegexp | 6 | 5 | 3628 | 100% | 65% | 1396 | 100% | 1 | 766 | 100% | 100% | 766 | 100% |
| I03 | impact | adoptable | 8 | 8 | 12239 | 100% | 67% | 2972 | 100% | 1 | 1304 | 100% | 100% | 1304 | 100% |
| I04 | impact | runIndex | 3 | 4 | 6835 | 100% | 86% | 942 | 100% | 1 | 323 | 100% | 100% | 323 | 100% |
| I05 | impact | WithLinks | 10 | 5 | 17754 | 100% | 10% | 14623 | 100% | 1 | 981 | 100% | 100% | 981 | 100% |
| I06 | impact | Staleness | 13 | 10 | 28933 | 100% | 17% | 15527 | 100% | 1 | 1647 | 100% | 100% | 1647 | 100% |
| K01 | concept | how a search query is routed between name searc… | 2 | 4 | 13694 | 50% | 4% | 8050 | 50% | 1 | 1414 | 50% | 10% | 5949 | 50% |
| K02 | concept | query embedding timeout falls back to full-text… | 2 | 4 | 13544 | 100% | 26% | 7491 | 100% | 1 | 1518 | 50% | 20% | 7140 | 50% |
| K03 | concept | ask the language server who calls a function us… | 2 | 4 | 15407 | 100% | 17% | 10341 | 100% | 1 | 1651 | 50% | 10% | 6159 | 50% |
| K04 | concept | skip binary files when indexing | 2 | 4 | 26526 | 100% | 2% | 21153 | 100% | 1 | 1357 | 0% | 0% | 6173 | 0% |
| K05 | concept | daily cap on summaries per day | 3 | 4 | 16912 | 67% | 9% | 11068 | 67% | 1 | 1329 | 33% | 12% | 6471 | 33% |
| K06 | concept | no symbol matches error message | 2 | 4 | 7566 | 100% | 33% | 834 | 100% | 1 | 1409 | 0% | 0% | 5158 | 0% |
| K07 | concept | reciprocal rank fusion of search legs | 1 | 4 | 11609 | 100% | 9% | 6252 | 100% | 1 | 978 | 100% | 10% | 4789 | 100% |
| K08 | concept | create the index directory with private permiss… | 3 | 4 | 7399 | 100% | 15% | 1830 | 100% | 1 | 1079 | 0% | 0% | 5305 | 0% |

## Supplementary runs

**Embedder on** (`--embed-model embeddinggemma`, local Ollama, 2396 chunks embedded). Only concept questions change, because the others are identifier-shaped and go to the name index. Concept, index: recall 35% to 42% (6 of 17 expected items against 5), precision 8% to 12%, median output 1335 bytes; with the confirming reads recall is 48% at a median of 6373 bytes. Query embedding raised the median wall time of a `search` from about 39 ms to about 102 ms. Per question, K06 (the unique error string) and K08 (the `0700` literal) stay at zero for `search` alone. Concept grep recall stays at 90%. The vector leg helps a little and does not close the gap on this set.

**Sensitivity of the grep model.**

| variant | grep + reads, total bytes (definition / callers / impact / concept) | grep recall |
|---|---|---|
| baseline: 50-line windows, `rg` | 79,313 / 108,573 / 78,397 / 112,657 | 97% overall |
| whole files read instead of windows (`--read file`) | 342,522 / 415,782 / 274,736 / 486,929 | 97% overall |
| grep output only (no reads) | 43,084 / 36,178 / 36,677 / 67,019 | 97% overall |
| BSD `grep -rn` instead of `rg` | 79,720 / 108,980 / 79,211 / 112,429 | 97% overall; median wall time per command about twice that of `rg` (about 21 ms against 11 ms for definition questions, 69 ms against 31 ms for impact) |

The index's total over all 31 questions is 27,289 bytes in every variant. Even the most generous variant for grep (its first command alone, no reads) is 6.7 times the index's total (182,958 against 27,289) and the index needs fewer calls (32 against 42).


### Re-run with edge provenance in the output

The tables above were measured with a binary built from `aa5b295`, before `callers`, `impact` and
`path` printed a provenance tag on every edge. The same corpus (`e5d7e6c`), questions and strategy
were re-run with a binary built from `8f38ca1`, embedder off:

| kind | index total bytes before | index total bytes after | recall | precision |
| --- | --- | --- | --- | --- |
| definition | 4,643 | 4,643 | 100% | 68% |
| callers | 6,290 | 6,866 | 100% | 97% |
| impact | 5,621 | 6,117 | 100% | 100% |
| concept | 10,735 | 10,735 | 35% | 8% |
| all | 27,289 | 28,361 | | |

The tag adds about 4% to the index's output. Recall and precision are unchanged, and the grep
strategy is unaffected (378,940 bytes), so the ratio moves from 13.9 to 13.4.

## An honest reading

**Where the index wins.**
- Callers and impact: the index returned all 59 expected caller functions and all 45 impact nodes, in one command (two for the ambiguous `Run`). Its precision is 97% and 100% (the 97% is the candidate list printed for `Run`). Grep's precision is 50% and 56%: declarations, comments, strings, `os.Open`-style lookalikes. The widest gaps are the common names: `Open`, `Start`, `Parse`, `Run`, `Close`, where grep prints 10 to 30 KB for an answer of 0.5 to 2.5 KB.
- Impact needs three greps and enclosing-function lookups; the index's `impact` returned the three levels in 0.3 to 1.6 KB. Per question, `impact Staleness` is 1647 bytes against 28,933 for the grep sequence.
- Definition: all 8 found by both; the index is smaller in 8 of 8 against grep with reads and in 7 of 8 against grep's first command. Precision 68% against 19%.
- Ground truth for callers and impact was built by reading and `rg`, then the index agreed with it exactly, including a function used as a value (`open = lsp.Start`) and the command-table references.

**Where grep wins.**
- Concept questions that rest on words or literals. K06 (a unique error string), K08 (a `0700` mode literal) and K04 ("binary files") returned nothing relevant from the index (recall 0 of 3 questions with `search` alone); grep found them all, at 0.8 to 21 KB. The index searches names, signatures and doc comments, not string literals or function bodies, so a question about a literal is outside what it can answer.
- Concept recall overall: grep 15 of 17 expected items (90% mean), index 5 of 17 (35%).
- Concept hits the index did return are mostly the right neighbourhood, not the answer: for K01 it returned `LooksLikeIdentifier` but not the `ModeAuto` branch of `Run`; for K02 the timeout type but not `vectorLeg`. No mid-function range was reached through its enclosing function in any of the eight concept questions (the output of `search` was inspected for all eight), so reporting a hit as its start line does not change the scores.
- Raw speed per command: `rg` about 11 ms, an index command about 35 ms (a process start and a database open each time). Read time is not timed, so grep's wall time is understated.
- D04 (`Hit`) and K06: the index output (1038 and 1409 bytes) is larger than grep's first command (883 and 834 bytes).

**Where the index is wrong or empty.**
- Concept: empty or irrelevant on 3 of 8 questions (K04, K06, K08), precision 8% (12% with the embedder).
- It never reported something false on callers or impact in this set. That is not a general claim: the call graph is whatever `gopls` reports; a machine without `gopls`, or a language with only a references-based server, would give empty or `candidate`-level results.
- `show Close` finds only the interface method `Session.Close`, because the concrete methods are named `(*Store).Close` and so on (observed while building the questions; the benchmark uses `search` for definitions, which does list them). A bare method name can silently match fewer symbols than expected.

**What to tell someone.** For "who calls it", "what breaks", and "where is this named thing defined", use the index first: same answer, an order of magnitude less to read, one tool call. For "where is this behaviour or this literal handled", start with grep (or read), and treat index hits as leads. The index adds the most where names are common and the repository is large; on this 30-question set from a small, well-named Go program the median grep answer was already under 10 KB, so the absolute saving per question is a few thousand tokens, not a transformation.

## Caveats specific to this run

- Tokens are bytes/4, an estimate. No tokenizer, billing or cache effects.
- Fixed strategies: the grep assistant is modelled as competent, the index assistant as passive. A live model may do better or worse with either tool.
- The ground truth was written by the same person who designed the strategies. Disclosures are in the `method` field of `bench/indexvsgrep/questions.json`: the author saw some index output (for `globToRegexp`, `ignore.Parse`, `store.Open`, `lsp.Start`) before writing those answers and rebuilt them from `rg`; the concept grep patterns were written after reading the code; C09 was added after the first run. No question was dropped and no ground truth was changed after results were seen.
- One repository, 31 questions, 8/9/6/8 per kind, no confidence intervals.
- The corpus includes test files (22 of the 25 callers of `store.Open` are tests). A set of questions about production code only would shrink the grep noise for those.
- A live-mode comparison (`claude -p` with and without the plugin) is designed in `bench/README.md` and was not run.
