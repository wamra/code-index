# Test matrices

Some behaviour depends on several conditions at once. Those tests declare the conditions as a matrix (`internal/matrixtest`) and run one subtest per combination, named `combo:...`. Each matrix has an oracle: a function from the combination to the expected result, written from the documented behaviour and not by calling the code under test. The given, when and then steps are named functions that the matrices and the plain tests of a package share.

The matrix sections below are the files `scripts/coverage.sh` writes to `.git/coverage/matrices/`, with the test file added. Run the script again and regenerate this file after a matrix changes.

A combination whose result contradicts the documentation is not excluded: it is skipped inside the test with `known defect:` and the reason, and does not count as passed. At the time of writing those are three combinations of `request by server condition`: a result of the wrong shape for `documentSymbol`, `prepareCallHierarchy` and `incomingCalls` fails without naming the request.

## Matrices

### chunks by target form

File: `cmd/code-index/target_matrix_test.go`. Oracle: `expectedTarget`.

Test: `TestChunksTargetMatrix`. Strategy: full factorial. Combinations run: 26 of 26 possible (26 after exclusions).

| Dimension | Levels |
|---|---|
| target | file-path, file-dot-slash, file-absolute, file-suffix, file-suffix-twice, directory, directory-slash, whole-index, symbol, symbol-other-case, path-line, symbol-twice, unknown |
| output | text, json |

Combinations:

- target=file-path,output=text
- target=file-path,output=json
- target=file-dot-slash,output=text
- target=file-dot-slash,output=json
- target=file-absolute,output=text
- target=file-absolute,output=json
- target=file-suffix,output=text
- target=file-suffix,output=json
- target=file-suffix-twice,output=text
- target=file-suffix-twice,output=json
- target=directory,output=text
- target=directory,output=json
- target=directory-slash,output=text
- target=directory-slash,output=json
- target=whole-index,output=text
- target=whole-index,output=json
- target=symbol,output=text
- target=symbol,output=json
- target=symbol-other-case,output=text
- target=symbol-other-case,output=json
- target=path-line,output=text
- target=path-line,output=json
- target=symbol-twice,output=text
- target=symbol-twice,output=json
- target=unknown,output=text
- target=unknown,output=json

### drain by embedder behaviour

File: `internal/embed/drain_matrix_test.go`. Oracle: `expectedDrain`.

Test: `TestDrainMatrix`. Strategy: full factorial. Combinations run: 36 of 36 possible (36 after exclusions).

| Dimension | Levels |
|---|---|
| embedder | ok, down, unauthorized, wrong-size, one-bad-item, every-chunk-refused |
| pending | one, one-batch, one-batch-and-one |
| summaries | off, on |

Combinations:

- embedder=ok,pending=one,summaries=off
- embedder=ok,pending=one,summaries=on
- embedder=ok,pending=one-batch,summaries=off
- embedder=ok,pending=one-batch,summaries=on
- embedder=ok,pending=one-batch-and-one,summaries=off
- embedder=ok,pending=one-batch-and-one,summaries=on
- embedder=down,pending=one,summaries=off
- embedder=down,pending=one,summaries=on
- embedder=down,pending=one-batch,summaries=off
- embedder=down,pending=one-batch,summaries=on
- embedder=down,pending=one-batch-and-one,summaries=off
- embedder=down,pending=one-batch-and-one,summaries=on
- embedder=unauthorized,pending=one,summaries=off
- embedder=unauthorized,pending=one,summaries=on
- embedder=unauthorized,pending=one-batch,summaries=off
- embedder=unauthorized,pending=one-batch,summaries=on
- embedder=unauthorized,pending=one-batch-and-one,summaries=off
- embedder=unauthorized,pending=one-batch-and-one,summaries=on
- embedder=wrong-size,pending=one,summaries=off
- embedder=wrong-size,pending=one,summaries=on
- embedder=wrong-size,pending=one-batch,summaries=off
- embedder=wrong-size,pending=one-batch,summaries=on
- embedder=wrong-size,pending=one-batch-and-one,summaries=off
- embedder=wrong-size,pending=one-batch-and-one,summaries=on
- embedder=one-bad-item,pending=one,summaries=off
- embedder=one-bad-item,pending=one,summaries=on
- embedder=one-bad-item,pending=one-batch,summaries=off
- embedder=one-bad-item,pending=one-batch,summaries=on
- embedder=one-bad-item,pending=one-batch-and-one,summaries=off
- embedder=one-bad-item,pending=one-batch-and-one,summaries=on
- embedder=every-chunk-refused,pending=one,summaries=off
- embedder=every-chunk-refused,pending=one,summaries=on
- embedder=every-chunk-refused,pending=one-batch,summaries=off
- embedder=every-chunk-refused,pending=one-batch,summaries=on
- embedder=every-chunk-refused,pending=one-batch-and-one,summaries=off
- embedder=every-chunk-refused,pending=one-batch-and-one,summaries=on

### graph query by edge provenance

File: `cmd/code-index/graph_matrix_test.go`. Oracle: `expectedGraph`.

Test: `TestGraphQueryMatrix`. Strategy: full factorial. Combinations run: 36 of 72 possible (36 after exclusions).

| Dimension | Levels |
|---|---|
| query | callers, callees, impact, path |
| provenance | exact, inferred, unknown |
| exact-flag | off, on |
| depth | default, 1, 2 |

| Excluded | Combinations removed |
|---|---|
| --depth is a flag of impact only | 36 |

Combinations:

- query=callers,provenance=exact,exact-flag=off,depth=default
- query=callers,provenance=exact,exact-flag=on,depth=default
- query=callers,provenance=inferred,exact-flag=off,depth=default
- query=callers,provenance=inferred,exact-flag=on,depth=default
- query=callers,provenance=unknown,exact-flag=off,depth=default
- query=callers,provenance=unknown,exact-flag=on,depth=default
- query=callees,provenance=exact,exact-flag=off,depth=default
- query=callees,provenance=exact,exact-flag=on,depth=default
- query=callees,provenance=inferred,exact-flag=off,depth=default
- query=callees,provenance=inferred,exact-flag=on,depth=default
- query=callees,provenance=unknown,exact-flag=off,depth=default
- query=callees,provenance=unknown,exact-flag=on,depth=default
- query=impact,provenance=exact,exact-flag=off,depth=default
- query=impact,provenance=exact,exact-flag=off,depth=1
- query=impact,provenance=exact,exact-flag=off,depth=2
- query=impact,provenance=exact,exact-flag=on,depth=default
- query=impact,provenance=exact,exact-flag=on,depth=1
- query=impact,provenance=exact,exact-flag=on,depth=2
- query=impact,provenance=inferred,exact-flag=off,depth=default
- query=impact,provenance=inferred,exact-flag=off,depth=1
- query=impact,provenance=inferred,exact-flag=off,depth=2
- query=impact,provenance=inferred,exact-flag=on,depth=default
- query=impact,provenance=inferred,exact-flag=on,depth=1
- query=impact,provenance=inferred,exact-flag=on,depth=2
- query=impact,provenance=unknown,exact-flag=off,depth=default
- query=impact,provenance=unknown,exact-flag=off,depth=1
- query=impact,provenance=unknown,exact-flag=off,depth=2
- query=impact,provenance=unknown,exact-flag=on,depth=default
- query=impact,provenance=unknown,exact-flag=on,depth=1
- query=impact,provenance=unknown,exact-flag=on,depth=2
- query=path,provenance=exact,exact-flag=off,depth=default
- query=path,provenance=exact,exact-flag=on,depth=default
- query=path,provenance=inferred,exact-flag=off,depth=default
- query=path,provenance=inferred,exact-flag=on,depth=default
- query=path,provenance=unknown,exact-flag=off,depth=default
- query=path,provenance=unknown,exact-flag=on,depth=default

### incremental run by file change

File: `internal/indexer/incremental_matrix_test.go`. Oracle: `expectedIncremental`.

Test: `TestIncrementalRunMatrix`. Strategy: full factorial. Combinations run: 12 of 12 possible (12 after exclusions).

| Dimension | Levels |
|---|---|
| change | unchanged, touched, edited, deleted, new, moved |
| ignored | no, yes |

Combinations:

- change=unchanged,ignored=no
- change=unchanged,ignored=yes
- change=touched,ignored=no
- change=touched,ignored=yes
- change=edited,ignored=no
- change=edited,ignored=yes
- change=deleted,ignored=no
- change=deleted,ignored=yes
- change=new,ignored=no
- change=new,ignored=yes
- change=moved,ignored=no
- change=moved,ignored=yes

### index strategy by question kind

File: `bench/indexvsgrep/strategies_test.go`. Oracle: `expectedIndex`.

Test: `TestIndexStrategyMatrix`. Strategy: full factorial. Combinations run: 8 of 12 possible (8 after exclusions).

| Dimension | Levels |
|---|---|
| kind | definition, concept, callers, impact |
| name | unique, ambiguous-resolved, ambiguous-unresolved |

| Excluded | Combinations removed |
|---|---|
| only callers and impact take a symbol that can be ambiguous; definition and concept questions are a search, which lists every match | 4 |

Combinations:

- kind=definition,name=unique
- kind=concept,name=unique
- kind=callers,name=unique
- kind=callers,name=ambiguous-resolved
- kind=callers,name=ambiguous-unresolved
- kind=impact,name=unique
- kind=impact,name=ambiguous-resolved
- kind=impact,name=ambiguous-unresolved

### open mode by index state

File: `internal/store/openmode_matrix_test.go`. Oracle: `expectedOpen`.

Test: `TestOpenModeMatrix`. Strategy: full factorial. Combinations run: 12 of 12 possible (12 after exclusions).

| Dimension | Levels |
|---|---|
| mode | read-write, read-only |
| index | absent, empty-file, populated, schema-being-created, old-schema, not-sqlite |

Combinations:

- mode=read-write,index=absent
- mode=read-write,index=empty-file
- mode=read-write,index=populated
- mode=read-write,index=schema-being-created
- mode=read-write,index=old-schema
- mode=read-write,index=not-sqlite
- mode=read-only,index=absent
- mode=read-only,index=empty-file
- mode=read-only,index=populated
- mode=read-only,index=schema-being-created
- mode=read-only,index=old-schema
- mode=read-only,index=not-sqlite

### request by server condition

File: `internal/lsp/request_matrix_test.go`. Oracle: `expectedRequest`.

Test: `TestRequestMatrix`. Strategy: full factorial. Combinations run: 35 of 35 possible (35 after exclusions).

| Dimension | Levels |
|---|---|
| server | healthy, starting, not-advertised, error, dies, silent, wrong-shape |
| request | documentSymbol, hover, references, prepareCallHierarchy, incomingCalls |

Combinations:

- server=healthy,request=documentSymbol
- server=healthy,request=hover
- server=healthy,request=references
- server=healthy,request=prepareCallHierarchy
- server=healthy,request=incomingCalls
- server=starting,request=documentSymbol
- server=starting,request=hover
- server=starting,request=references
- server=starting,request=prepareCallHierarchy
- server=starting,request=incomingCalls
- server=not-advertised,request=documentSymbol
- server=not-advertised,request=hover
- server=not-advertised,request=references
- server=not-advertised,request=prepareCallHierarchy
- server=not-advertised,request=incomingCalls
- server=error,request=documentSymbol
- server=error,request=hover
- server=error,request=references
- server=error,request=prepareCallHierarchy
- server=error,request=incomingCalls
- server=dies,request=documentSymbol
- server=dies,request=hover
- server=dies,request=references
- server=dies,request=prepareCallHierarchy
- server=dies,request=incomingCalls
- server=silent,request=documentSymbol
- server=silent,request=hover
- server=silent,request=references
- server=silent,request=prepareCallHierarchy
- server=silent,request=incomingCalls
- server=wrong-shape,request=documentSymbol
- server=wrong-shape,request=hover
- server=wrong-shape,request=references
- server=wrong-shape,request=prepareCallHierarchy
- server=wrong-shape,request=incomingCalls

### restore stashed vectors

File: `internal/store/vecstash_matrix_test.go`. Oracle: `expectedRestore`.

Test: `TestRestoreVectorsMatrix`. Strategy: full factorial. Combinations run: 16 of 16 possible (16 after exclusions).

| Dimension | Levels |
|---|---|
| stash | none, matching, other-embedder, wrong-size |
| file | ok, failed |
| keep-all | no, yes |

Combinations:

- stash=none,file=ok,keep-all=no
- stash=none,file=ok,keep-all=yes
- stash=none,file=failed,keep-all=no
- stash=none,file=failed,keep-all=yes
- stash=matching,file=ok,keep-all=no
- stash=matching,file=ok,keep-all=yes
- stash=matching,file=failed,keep-all=no
- stash=matching,file=failed,keep-all=yes
- stash=other-embedder,file=ok,keep-all=no
- stash=other-embedder,file=ok,keep-all=yes
- stash=other-embedder,file=failed,keep-all=no
- stash=other-embedder,file=failed,keep-all=yes
- stash=wrong-size,file=ok,keep-all=no
- stash=wrong-size,file=ok,keep-all=yes
- stash=wrong-size,file=failed,keep-all=no
- stash=wrong-size,file=failed,keep-all=yes

### search fallback by embedder failure

File: `internal/search/fallback_matrix_test.go`. Oracle: `expectedFallback`.

Test: `TestSearchFallbackMatrix`. Strategy: full factorial. Combinations run: 15 of 15 possible (15 after exclusions).

| Dimension | Levels |
|---|---|
| mode | auto, hybrid, vector |
| failure | timeout, remote-model, other-size, other-model, broken |

Combinations:

- mode=auto,failure=timeout
- mode=auto,failure=remote-model
- mode=auto,failure=other-size
- mode=auto,failure=other-model
- mode=auto,failure=broken
- mode=hybrid,failure=timeout
- mode=hybrid,failure=remote-model
- mode=hybrid,failure=other-size
- mode=hybrid,failure=other-model
- mode=hybrid,failure=broken
- mode=vector,failure=timeout
- mode=vector,failure=remote-model
- mode=vector,failure=other-size
- mode=vector,failure=other-model
- mode=vector,failure=broken

### search filters by path form and kind

File: `internal/search/matrix_test.go`. Oracle: `expectedFiltered`.

Test: `TestSearchFilterMatrix`. Strategy: full factorial. Combinations run: 24 of 24 possible (24 after exclusions).

| Dimension | Levels |
|---|---|
| mode | fts, vector |
| kind | none, function, file |
| path | none, substring, glob, regex |

Combinations:

- mode=fts,kind=none,path=none
- mode=fts,kind=none,path=substring
- mode=fts,kind=none,path=glob
- mode=fts,kind=none,path=regex
- mode=fts,kind=function,path=none
- mode=fts,kind=function,path=substring
- mode=fts,kind=function,path=glob
- mode=fts,kind=function,path=regex
- mode=fts,kind=file,path=none
- mode=fts,kind=file,path=substring
- mode=fts,kind=file,path=glob
- mode=fts,kind=file,path=regex
- mode=vector,kind=none,path=none
- mode=vector,kind=none,path=substring
- mode=vector,kind=none,path=glob
- mode=vector,kind=none,path=regex
- mode=vector,kind=function,path=none
- mode=vector,kind=function,path=substring
- mode=vector,kind=function,path=glob
- mode=vector,kind=function,path=regex
- mode=vector,kind=file,path=none
- mode=vector,kind=file,path=substring
- mode=vector,kind=file,path=glob
- mode=vector,kind=file,path=regex

### search route by mode and embeddings

File: `internal/search/matrix_test.go`. Oracle: `expectedRoute`.

Test: `TestSearchRouteMatrix`. Strategy: full factorial. Combinations run: 20 of 32 possible (20 after exclusions).

| Dimension | Levels |
|---|---|
| mode | auto, fts, vector, hybrid |
| embeddings | no-embedder, not-embedded, embedded, server-down |
| query | identifier, plain-language |

| Excluded | Combinations removed |
|---|---|
| only auto looks at the shape of the query; fts, vector and hybrid route an identifier as any other text, so one query shape stands for both | 12 |

Combinations:

- mode=auto,embeddings=no-embedder,query=identifier
- mode=auto,embeddings=no-embedder,query=plain-language
- mode=auto,embeddings=not-embedded,query=identifier
- mode=auto,embeddings=not-embedded,query=plain-language
- mode=auto,embeddings=embedded,query=identifier
- mode=auto,embeddings=embedded,query=plain-language
- mode=auto,embeddings=server-down,query=identifier
- mode=auto,embeddings=server-down,query=plain-language
- mode=fts,embeddings=no-embedder,query=plain-language
- mode=fts,embeddings=not-embedded,query=plain-language
- mode=fts,embeddings=embedded,query=plain-language
- mode=fts,embeddings=server-down,query=plain-language
- mode=vector,embeddings=no-embedder,query=plain-language
- mode=vector,embeddings=not-embedded,query=plain-language
- mode=vector,embeddings=embedded,query=plain-language
- mode=vector,embeddings=server-down,query=plain-language
- mode=hybrid,embeddings=no-embedder,query=plain-language
- mode=hybrid,embeddings=not-embedded,query=plain-language
- mode=hybrid,embeddings=embedded,query=plain-language
- mode=hybrid,embeddings=server-down,query=plain-language

### summarize by provider and server answer

File: `internal/provider/summarize_matrix_test.go`. Oracle: `expectedSummarize`.

Test: `TestSummarizeMatrix`. Strategy: full factorial. Combinations run: 33 of 33 possible (33 after exclusions).

| Dimension | Levels |
|---|---|
| provider | ollama, openai, anthropic |
| answer | reply, empty-reply, no-reply, not-json, 400, 401, 403, 404, 408, 429, 500 |

Combinations:

- provider=ollama,answer=reply
- provider=ollama,answer=empty-reply
- provider=ollama,answer=no-reply
- provider=ollama,answer=not-json
- provider=ollama,answer=400
- provider=ollama,answer=401
- provider=ollama,answer=403
- provider=ollama,answer=404
- provider=ollama,answer=408
- provider=ollama,answer=429
- provider=ollama,answer=500
- provider=openai,answer=reply
- provider=openai,answer=empty-reply
- provider=openai,answer=no-reply
- provider=openai,answer=not-json
- provider=openai,answer=400
- provider=openai,answer=401
- provider=openai,answer=403
- provider=openai,answer=404
- provider=openai,answer=408
- provider=openai,answer=429
- provider=openai,answer=500
- provider=anthropic,answer=reply
- provider=anthropic,answer=empty-reply
- provider=anthropic,answer=no-reply
- provider=anthropic,answer=not-json
- provider=anthropic,answer=400
- provider=anthropic,answer=401
- provider=anthropic,answer=403
- provider=anthropic,answer=404
- provider=anthropic,answer=408
- provider=anthropic,answer=429
- provider=anthropic,answer=500

### summary write by existing row

File: `internal/store/summary_matrix_test.go`. Oracle: `expectedSummary`.

Test: `TestSummaryWriteMatrix`. Strategy: full factorial. Combinations run: 12 of 24 possible (12 after exclusions).

| Dimension | Levels |
|---|---|
| existing | none, ok, failed-same-summarizer, failed-other-summarizer |
| write | ok-new-text, ok-same-text, failed |
| vector | absent, present |

| Excluded | Combinations removed |
|---|---|
| only a finished summary has text, so only an existing ok row can have a vector | 9 |
| the same text can only be written again over a row that has text | 3 |

Combinations:

- existing=none,write=ok-new-text,vector=absent
- existing=none,write=failed,vector=absent
- existing=ok,write=ok-new-text,vector=absent
- existing=ok,write=ok-new-text,vector=present
- existing=ok,write=ok-same-text,vector=absent
- existing=ok,write=ok-same-text,vector=present
- existing=ok,write=failed,vector=absent
- existing=ok,write=failed,vector=present
- existing=failed-same-summarizer,write=ok-new-text,vector=absent
- existing=failed-same-summarizer,write=failed,vector=absent
- existing=failed-other-summarizer,write=ok-new-text,vector=absent
- existing=failed-other-summarizer,write=failed,vector=absent

## Reusable steps

The table lists the steps that are called from more than one place.

| File | Steps |
|---|---|
| `bench/indexvsgrep/report_test.go` | `givenResults`, `givenReport`, `thenHasLines` |
| `bench/indexvsgrep/run_test.go` | `whenBenchRuns`, `givenQuestions` |
| `bench/indexvsgrep/steps_test.go` | `givenRepo`, `givenEnv` |
| `cmd/code-index/cli_more_test.go` | `whenIndexEdited` |
| `cmd/code-index/graph_matrix_test.go` | `givenGraphIndex`, `whenGraphJSON` |
| `cmd/code-index/target_matrix_test.go` | `givenTargetIndex` |
| `internal/embed/steps_test.go` | `givenUsedSummaries`, `thenChunkStates` |
| `internal/indexer/incremental_matrix_test.go` | `givenIndexedWorkspace`, `givenWorkspaceFile`, `givenIgnored`, `whenFileChanges`, `thenIndexedPaths`, `thenIncremental` |
| `internal/lsp/client_more_test.go` | `givenDyingServer` |
| `internal/lsp/steps_test.go` | `givenScriptedServer`, `givenServerProcess` |
| `internal/provider/summarize_matrix_test.go` | `givenChatServer`, `givenSummarizer` |
| `internal/search/matrix_test.go` | `givenEmbeddedWorkspace`, `whenSearching` |
| `internal/store/steps_test.go` | `givenIndexFile`, `givenFile`, `givenChunk`, `givenEmbedded`, `givenVectors`, `thenCount`, `thenIsCurrentIndex` |

Other shared helpers: `scripted`, `refuseTexts` and `fixedDay` in `internal/embed/steps_test.go` (an embedder that answers by script); `script` and `answer` in `internal/lsp/steps_test.go` (a language server that answers by script over a pipe); `fakeCodeIndex` and `needGrep` in `bench/indexvsgrep/steps_test.go` (a stand-in for the code-index binary, and a skip when grep is missing); `replyBody` in `internal/provider/summarize_matrix_test.go` (a reply in each provider's shape).
