# Behaviour of the machine-wide summary cache; run by the Go tests beside
# testdata (test/summarycache), against real processes and a stub summarizer.
#
# Decisions (OQ-n of the design): 1 the key is (content key, fingerprint), no
# eviction. 2 the first run with a row to insert creates the file. 3 folder db
# first; the next run copies what the cache lacks. 4 failures are not cached.
# 5 the loser keeps its own text. 6 a damaged file is renamed aside and a new
# one started; a directory or another database is left alone. 7 busy timeout
# 5 s; after one failed insert the run writes no more and warns. 8 a newer
# schema is skipped with a warning. 9 the location is not checked. 10 hits are
# served when SQLite can read the file. 11 a full disk costs inserts only.
# 12 backfill is a step of index and summarize and never changes the exit code.
# 13 hits do not count against caps. 14 only the configured fingerprint is
# applied. 15 synchronous NORMAL, no explicit checkpoint. 16 no run fails over
# the cache. 17 --force skips the lookup and cannot replace a row. 18 text only.
#
# "stub|m1|p1" stands for the configured fingerprint, ollama|m1|p1.
# Tags: @p0 core  @p1 degraded  @kill  @slow (CODE_INDEX_BDD_SLOW=1)
# @manual (cannot be automated, counted as skipped)  @matrix
# "untouched": version and rows of the cache are what they were before the run.

Feature: Machine-wide summary cache shared by every indexed folder
  Summaries are paid for once per content key and summarizer fingerprint on a
  machine. Every folder keeps its own index database (the "folder db"); the
  shared cache.db is looked up before a summarizer call, filled after one, and
  applied to a folder db while that folder is indexed. A cache that is busy,
  broken or missing never fails indexing.

  Background:
    Given a scratch home folder with no code-index state
    And the cache path is set to "cache.db" in a scratch folder on local disk
    And a summarizer stub that counts the requests it receives, can hold a request open and answers as each scenario says
    And the configured summarizer fingerprint is "stub|m1|p1"
    And summarize.enabled is true with no daily cap, no per-run limit and no time budget
    And embedding is off, so no chunk is waiting to be embedded
    And every database check opens a fresh connection

  # ---------------------------------------------------------------------------
  # Core behaviour
  # ---------------------------------------------------------------------------

  @p0
  Scenario Outline: F01 A cache hit is used without a summarizer call
    Given folder "F" is indexed and holds 1 pending item of kind "<kind>" with no summary
    And cache.db holds 1 row for that item's content key under "stub|m1|p1" with text "T-cache"
    When "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received 0 requests in total
    And the folder db of "F" holds 1 ok summaries
    And the summary of the item in the folder db of "F" has text "T-cache" and fingerprint "stub|m1|p1"
    And cache.db holds 1 rows for the configured fingerprint

    Examples: kinds summarized as a function summary
      | kind        |
      | function    |
      | method      |
      | constructor |
      | operator    |
      | class       |
      | interface   |
      | struct      |
      | enum        |
      | module      |
      | namespace   |
      | package     |

    Examples: kinds summarized as a chunk summary
      | kind              |
      | file chunk        |
      | property chunk    |

  @p0
  Scenario Outline: F02 A miss calls the summarizer once and fills the cache
    Given folder "F" is indexed and holds 1 pending item of kind "<kind>" with no summary
    And cache.db is in state "<cache>"
    And the summarizer stub answers every request with text "T-new"
    When "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received 1 requests in total
    And the summary of the item in the folder db of "F" has text "T-new" and fingerprint "stub|m1|p1"
    And cache.db holds 1 rows for the configured fingerprint
    And the cache row of the item has the same content key, text "T-new" and fingerprint "stub|m1|p1"
    And the cache integrity check on a fresh connection is "ok"

    Examples:
      | kind       | cache   |
      | function   | empty   |
      | class      | empty   |
      | file chunk | empty   |
      | function   | missing |

  @p0
  Scenario Outline: F03 Only a change to the content key causes a new call
    # The 4 items are three methods and one struct of one C# namespace
    # (qualified names do not include the file path) and summarize.kinds is
    # "function", so file chunks are not summarized here.
    Given folder "F" holds 4 items summarized through the cache under "stub|m1|p1"
    And the summarizer stub request count is reset to 0
    When the source in "F" is changed by "<change>"
    And "code-index index" runs in folder "F" until it exits
    And "code-index summarize" runs in folder "F" until it exits
    Then the summarizer stub received <calls> requests in total
    And the folder db of "F" holds 4 ok summaries
    And cache.db holds <cache_rows> rows for the configured fingerprint

    Examples: the key is unchanged
      | change                                         | calls | cache_rows |
      | moving one method to another file              | 0     | 4          |
      | inserting blank lines above one method         | 0     | 4          |
      | renaming the file that holds one method        | 0     | 4          |

    Examples: one part of the key changed
      | change                                         | calls | cache_rows |
      | editing the body of one method                 | 1     | 5          |
      | changing the signature of one method           | 1     | 5          |
      | changing the doc comment of one method         | 1     | 5          |
      | renaming one method (its qualified name)       | 1     | 5          |
      | turning one struct into a class (its kind)     | 1     | 5          |

  @p0
  Scenario Outline: F04 A changed fingerprint misses and the earlier rows stay
    # A-1: the unique key is (content key, fingerprint); see OQ-1.
    Given folder "F" holds 4 items summarized through the cache under "stub|m1|p1"
    And the summarizer stub request count is reset to 0
    When the configured summarizer fingerprint becomes "<fingerprint>"
    And "code-index summarize" runs in folder "F" until it exits
    Then the summarizer stub received 4 requests in total
    And cache.db holds 4 rows under fingerprint "stub|m1|p1"
    And cache.db holds 4 rows under fingerprint "<fingerprint>"
    And the folder db of "F" holds 4 ok summaries with fingerprint "<fingerprint>"
    When the configured summarizer fingerprint becomes "stub|m1|p1"
    And "code-index summarize" runs in folder "F" until it exits
    Then the summarizer stub received 4 requests in total
    And the folder db of "F" holds 4 ok summaries with fingerprint "stub|m1|p1"

    Examples:
      | fingerprint   |
      | other\|m1\|p1 |
      | stub\|m2\|p1  |
      | stub\|m1\|p2  |

  @p0
  Scenario Outline: F05 A worktree and the merge back reuse what was already paid
    Given folder "main" is a git checkout with 4 items summarized through the cache under "stub|m1|p1"
    And the summarizer stub request count is reset to 0
    When a git worktree "wt" of "main" is added at the same commit
    And <edited> of the 4 items are edited in "wt"
    And "code-index index" runs in folder "wt" until it exits
    Then the exit code of the run in "wt" is 0
    And the summarizer stub received 0 requests in total
    And the folder db of "wt" holds <applied> ok summaries
    When "code-index summarize" runs in folder "wt" until it exits
    Then the summarizer stub received <edited> requests in total
    And the folder db of "wt" holds 4 ok summaries
    And cache.db holds <cache_rows> rows for the configured fingerprint
    When the branch of "wt" is rebased onto and fast-forwarded into "main"
    And "code-index index" runs in folder "main" until it exits
    And "code-index summarize" runs in folder "main" until it exits
    Then the summarizer stub received <edited> requests in total
    And the folder db of "main" holds 4 ok summaries
    And the folder db of "main" holds 4 summaries in any status
    And cache.db holds <cache_rows> rows for the configured fingerprint

    Examples:
      | edited | applied | cache_rows |
      | 0      | 4       | 4          |
      | 1      | 3       | 5          |
      | 4      | 0       | 8          |

  @p0
  Scenario Outline: F06 Two or more concurrent misses for one key all pay and one row is kept
    # No claim and no lease: the stub releases only after every process has asked.
    Given <n> folders "G1".."G<n>" are indexed and each holds the same 1 pending item
    And cache.db is in state "empty"
    And the summarizer stub holds every request until it has received <n> requests, then answers request i with text "T-i"
    When "code-index summarize" runs in all <n> folders at the same time until every run exits
    Then the exit code of every run is 0
    And the summarizer stub received <n> requests in total
    And cache.db holds 1 rows for the configured fingerprint
    And the text of that cache row is one of "T-1".."T-<n>"
    And the folder db of every folder holds 1 ok summaries
    And the cache integrity check on a fresh connection is "ok"
    And the folder db integrity check on a fresh connection returns "ok" for every folder

    @macos @linux @windows
    Examples:
      | n |
      | 2 |
      | 8 |

  Scenario Outline: F07 No database transaction is held while the summarizer is being called
    Given folder "F" is indexed and holds 1 pending item with no summary
    And cache.db is in state "empty"
    And the summarizer stub holds the request from "F" for <held> seconds
    When "code-index summarize" starts in folder "F"
    And the stub reports that it holds the request from "F"
    And a probe process runs "<probe>"
    Then the probe finishes within 2 seconds with no SQLITE_BUSY error
    And the probe result is "<result>"
    When the stub releases the request
    Then the exit code of the run in "F" is 0
    And cache.db holds <rows> rows in total

    @p0
    Examples: shorter than the busy timeout of the folder db (30 s)
      | held | probe                                                      | result             | rows |
      | 5    | BEGIN IMMEDIATE, insert one other row, COMMIT on cache.db  | committed          | 2    |
      | 5    | PRAGMA wal_checkpoint(TRUNCATE) on cache.db                | busy=0             | 1    |
      | 5    | BEGIN IMMEDIATE, insert one meta row, COMMIT on the folder db of F | committed  | 1    |
      | 5    | PRAGMA wal_checkpoint(TRUNCATE) on the folder db of F      | busy=0             | 1    |

    @p1 @slow
    Examples: longer than the busy timeout
      | held | probe                                                      | result             | rows |
      | 35   | BEGIN IMMEDIATE, insert one other row, COMMIT on cache.db  | committed          | 2    |

  @p0
  Scenario Outline: F08 Pruning orphans in a folder db never deletes cache rows
    Given folder "F" holds 4 items summarized through the cache under "stub|m1|p1"
    And the summarizer stub request count is reset to 0
    When the code of <deleted> of the 4 items is deleted in "F"
    And "code-index index" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the folder db of "F" holds <left> summaries in any status
    And cache.db holds 4 rows for the configured fingerprint
    And the cache rows that existed before the run are "kept"
    When the deleted code is restored in "F"
    And "code-index index" runs in folder "F" until it exits
    Then the summarizer stub received 0 requests in total
    And the folder db of "F" holds 4 ok summaries

    Examples:
      | deleted | left |
      | 1       | 3    |
      | 4       | 0    |

  @p0
  Scenario Outline: F09 Backfill copies existing folder summaries into the cache once
    # The trigger of a backfill (a command or an automatic step) is OQ-12.
    Given <folders> folders each hold 4 ok summaries under "stub|m1|p1" made before the cache existed
    And the folders share <shared> of their content keys
    And cache.db is in state "<cache>"
    When the cache backfill runs over those folders until it exits
    Then the exit code of the backfill is 0
    And the summarizer stub received 0 requests in total
    And cache.db holds <rows> rows for the configured fingerprint
    And every folder db holds 4 ok summaries
    And the folder db integrity check on a fresh connection returns "ok" for every folder
    When the cache backfill runs over those folders until it exits
    Then cache.db holds <rows> rows for the configured fingerprint
    And the cache rows that existed before the run are "kept"

    Examples:
      | folders | shared | cache   | rows |
      | 1       | 0      | missing | 4    |
      | 1       | 0      | empty   | 4    |
      | 2       | 4      | empty   | 4    |
      | 2       | 0      | empty   | 8    |
      | 2       | 2      | empty   | 6    |

  @p0
  Scenario Outline: F10 A busy cache never fails indexing
    Given folder "F" <state>
    And cache.db holds 2 rows for 2 of the 4 items of "F" under "stub|m1|p1"
    And a holder process keeps a write transaction open on cache.db until the scenario ends
    And the summarizer stub answers every request with "ok"
    When "<command>" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received <calls> requests in total
    And the folder db of "F" holds <folder_ok> ok summaries
    And cache.db holds 2 rows for the configured fingerprint after the holder rolls back
    And the folder db integrity check on a fresh connection returns "ok"

    @macos @linux @windows
    Examples:
      | state                                      | command              | calls | folder_ok |
      | is not indexed yet and holds 4 items       | code-index index     | 0     | 2         |
      | is indexed and holds 4 pending items       | code-index summarize | 2     | 4         |

  @p0
  Scenario Outline: F11 A broken cache never fails indexing
    Given folder "F" is not indexed yet and holds 4 items
    And cache.db held 4 rows for the items of "F" before it was broken by "<damage>"
    And the summarizer stub answers every request with "ok"
    When "code-index index" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    When "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received <calls> requests in total
    And the folder db of "F" holds 4 ok summaries
    And the folder db integrity check on a fresh connection returns "ok"
    And the broken cache file is "<state>"

    @macos @linux @windows
    Examples:
      | damage                                             | calls | state                      |
      | replacing the file with 4096 bytes of text         | 4     | renamed aside and replaced |
      | truncating it to 0 bytes and deleting its -wal     | 4     | in use |
      | overwriting the page that holds the summary rows   | 0..4  | renamed aside and replaced |
      | truncating cache.db-wal in the middle of a frame   | 0..4  | in use |
      | deleting cache.db-shm while no process has it open | 0     | in use |
      | replacing the file with a directory of that name   | 4     | left where it is |

  @p0
  Scenario Outline: F12 A missing or unwritable cache never fails indexing
    Given folder "F" is not indexed yet and holds 4 items
    And the cache location is "<location>"
    And the summarizer stub answers every request with "ok"
    When "code-index index" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    When "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received 4 requests in total
    And the folder db of "F" holds 4 ok summaries
    And cache.db holds <cache_rows> rows for the configured fingerprint

    # A-3: a missing cache.db is created by the first run that needs it (OQ-2).
    Examples:
      | location                                      | cache_rows |
      | an existing folder with no cache.db           | 4          |
      | a folder path that does not exist yet         | 4          |
      | a folder the user cannot write to             | absent     |

  @p0
  Scenario: F13 Many processes create the cache at the same moment
    Given 12 folders "G1".."G12" are indexed and each holds the same 4 pending items
    And cache.db is in state "missing"
    And the summarizer stub answers every request with "ok"
    When "code-index summarize" runs in all 12 folders at the same time until every run exits
    Then the exit code of every run is 0
    And cache.db holds 4 rows for the configured fingerprint
    And "PRAGMA journal_mode" on cache.db returns "wal"
    And the cache integrity check on a fresh connection is "ok"
    And the folder db of every folder holds 4 ok summaries
    And the summarizer stub received 4..48 requests in total

  @p1 @kill @macos @linux @windows
  Scenario: F14 A holder killed inside a cache write does not block or damage the cache
    Given folder "F" is indexed and holds 4 pending items with no summary
    And cache.db holds 2 rows for 2 of the 4 items of "F" under "stub|m1|p1"
    And a holder process has inserted 1 more row inside an open write transaction on cache.db
    And the summarizer stub answers every request with "ok"
    When the holder process is killed
    And "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the run in "F" finishes within 10 seconds
    And the summarizer stub received 2 requests in total
    And the row the holder did not commit is absent from cache.db
    And cache.db holds 4 rows for the configured fingerprint
    And the cache integrity check on a fresh connection is "ok"

  @p1 @kill @stress
  Scenario Outline: F15 Random kills under load leave a sound cache with one row per key
    Given <folders> folders each hold the same <items> items and are indexed
    And cache.db is in state "empty"
    And the summarizer stub answers every request with "ok" after 20 ms
    When <workers> worker processes run "code-index index" and "code-index summarize" over the folders for <seconds> seconds
    And a killer kills a random worker about every <kill_ms> ms
    And after the window "code-index index" then "code-index summarize" run once in every folder with no kills
    Then at least <min_kills> workers were killed
    And the exit code of every catch-up run is 0
    And the cache integrity check on a fresh connection is "ok"
    And the folder db integrity check on a fresh connection returns "ok" for every folder
    And cache.db holds <items> rows for the configured fingerprint
    And no content key appears twice under one fingerprint in cache.db
    And no cache row has an empty text
    And the folder db of every folder holds <items> ok summaries
    And the summarizer stub received at least <items> requests in total
    And no code-index process is left running
    And no "cache.db-journal" file is left

    @macos @linux
    Examples: short window
      | folders | items | workers | seconds | kill_ms | min_kills |
      | 6       | 40    | 6       | 10      | 150     | 10        |

    @windows
    Examples: short window, TerminateProcess
      | folders | items | workers | seconds | kill_ms | min_kills |
      | 6       | 40    | 6       | 10      | 150     | 10        |

    @slow @macos @linux @windows
    Examples: long window
      | folders | items | workers | seconds | kill_ms | min_kills |
      | 16      | 200   | 16      | 300     | 100     | 300       |

  @p1 @macos @linux @windows
  Scenario: F16 Backfill, indexing and summarizing at the same time
    # In the matrix a companion only summarizes; this scenario mixes the operations.
    Given folders "A" and "B" each hold 4 ok summaries under "stub|m1|p1" made before the cache existed, with no shared content key
    And folder "C" is not indexed yet and holds the 4 items of "A"
    And folder "D" is indexed and holds the 4 items of "B" as pending items with no summary
    And cache.db is in state "empty"
    And the summarizer stub answers every request with "ok"
    When these run at the same time until every run exits:
      | run                                   |
      | the cache backfill over folder "A"    |
      | the cache backfill over folder "B"    |
      | "code-index index" in folder "C"      |
      | "code-index summarize" in folder "D"  |
    Then the exit code of every run is 0
    And the summarizer stub received 0..4 requests in total
    And cache.db holds 8 rows for the configured fingerprint
    And no content key appears twice under one fingerprint in cache.db
    And the folder db of "D" holds 4 ok summaries
    And the folder db of "C" holds 0..4 ok summaries
    And the cache integrity check on a fresh connection is "ok"
    And the folder db integrity check on a fresh connection returns "ok" for every folder
    When "code-index index" runs in folder "C" until it exits
    Then the folder db of "C" holds 4 ok summaries
    And the summarizer stub received 0..4 requests in total

  # ---------------------------------------------------------------------------
  # Factor matrix (generated; do not edit the tables by hand, edit model.py)
  # ---------------------------------------------------------------------------
  #
  # Fixture of every matrix row: folder "F" and each companion folder hold the
  # same 4 items K1..K4. Cache state "partial" holds K1 and K2, "full" holds all
  # four, under the configured fingerprint when fingerprint is "same" and under
  # another one otherwise. A summarize run takes the items in the order K1 to
  # K4, so the hits of "partial" come before the first call. Companions run "code-index summarize" in their own
  # folders against the same stub and cache. The lock state is produced by a
  # fixture connection, not by a companion.

  @matrix
  Scenario Outline: M1 Summarize run that completes
    Given cache.db is in state "<cache>" on "<fs>" with rows under fingerprint "<fingerprint>"
    And the cache file damage is "<corruption>" and the cache volume is "<disk>"
    And the cache schema skew is "<skew>"
    And the cache lock state is "<lock>"
    And folder "F" is indexed and holds 4 pending items with no summary
    And <companions> companion folders run summarize at the same time
    And the summarizer stub answers every request with "<model>"
    When "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is <exit>
    And the summarizer stub received <calls> requests in total
    And the folder db of "F" holds <folder_ok> ok summaries
    And cache.db holds <cache_rows> rows for the configured fingerprint
    And the cache rows that existed before the run are "<prior_rows>"
    And the cache integrity check on a fresh connection is "<cache_check>"
    And the folder db integrity check on a fresh connection returns "ok" for every folder
    And no code-index process is left running

    @p0 @windows
    Examples: M1, p0, windows
      | row  | companions | cache   | lock          | model         | fingerprint  | fs    | skew | disk | corruption | exit | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R001 | 0          | partial | writer-short  | provider-down | same         | local | same | free | none       | 1    | 1     | 2         | 2          | kept       | ok          |
      | R002 | 7          | partial | holder-killed | timeout       | other-prompt | local | same | free | none       | 0    | 32    | 0         | 0          | kept       | ok          |

    @p1 @linux
    Examples: M1, p1, linux
      | row  | companions | cache | lock          | model        | fingerprint | fs           | skew | disk           | corruption   | exit | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R003 | 7          | empty | holder-killed | timeout      | same        | local        | same | full-on-insert | damaged-page | 0    | 32    | 0         | open(OQ-6) | open(OQ-6) | open(OQ-6)  |
      | R004 | 7          | full  | free          | item-failure | same        | readonly-dir | same | free           | damaged-page | 0    | 0..32 | 0..4      | untouched  | untouched  | untouched   |

    @p1 @windows
    Examples: M1, p1, windows
      | row  | companions | cache | lock | model        | fingerprint  | fs           | skew | disk | corruption | exit | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R005 | 0          | full  | free | item-failure | other-prompt | readonly-dir | same | free | not-a-db   | 0    | 4     | 0         | untouched  | untouched  | untouched   |

  @matrix @kill
  Scenario Outline: M2 Summarize run killed, then run again
    Given cache.db is in state "<cache>" on "<fs>" with rows under fingerprint "<fingerprint>"
    And the cache file damage is "<corruption>" and the cache volume is "<disk>"
    And the cache schema skew is "<skew>"
    And the cache lock state is "<lock>"
    And folder "F" is indexed and holds 4 pending items with no summary
    And <companions> companion folders run summarize at the same time
    And the summarizer stub answers every request with "<model>"
    When "code-index summarize" starts in folder "F"
    And the process in "F" is killed at "<death>"
    Then the folder db integrity check on a fresh connection returns "ok" for every folder
    And no cache row has an empty text
    When "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is <exit>
    And the summarizer stub received <calls> requests in total
    And the folder db of "F" holds <folder_ok> ok summaries
    And cache.db holds <cache_rows> rows for the configured fingerprint
    And the cache rows that existed before the run are "<prior_rows>"
    And the cache integrity check on a fresh connection is "<cache_check>"
    And the folder db integrity check on a fresh connection returns "ok" for every folder
    And no code-index process is left running

    @p0 @macos
    Examples: M2, p0, macos
      | row  | companions | cache   | lock                | death                | model         | fingerprint  | fs    | skew | disk | corruption | exit | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R006 | 0          | partial | writer-short        | during-call          | provider-down | other-prompt | local | same | free | none       | 1    | 2     | 0         | 0          | kept       | ok          |
      | R007 | 0          | partial | writer-short        | after-reply          | ok            | other-model  | local | same | free | none       | 0    | 5     | 4         | 4          | kept       | ok          |
      | R008 | 0          | partial | writer-past-timeout | during-folder-commit | item-failure  | same         | local | same | free | none       | 0    | 2..3  | 2         | 2          | kept       | ok          |
      | R009 | 0          | full    | free                | during-call          | timeout       | other-model  | local | same | free | none       | 0    | 5     | 0         | 0          | kept       | ok          |
      | R010 | 0          | full    | long-reader         | after-reply          | ok            | other-model  | local | same | free | none       | 0    | 5     | 4         | 4          | kept       | ok          |
      | R011 | 1          | missing | free                | after-reply          | ok            | same         | local | same | free | none       | 0    | 5..9  | 4         | 4          | none       | ok          |
      | R012 | 1          | partial | writer-past-timeout | after-reply          | ok            | same         | local | same | free | none       | 0    | 5     | 4         | 2          | kept       | ok          |
      | R013 | 1          | full    | writer-past-timeout | during-call          | provider-down | other-model  | local | same | free | none       | 1    | 3     | 0         | 0          | kept       | ok          |
      | R014 | 7          | empty   | holder-killed       | during-call          | ok            | same         | local | same | free | none       | 0    | 5..33 | 4         | 4          | kept       | ok          |
      | R015 | 7          | empty   | holder-killed       | after-reply          | ok            | same         | local | same | free | none       | 0    | 5..33 | 4         | 4          | kept       | ok          |
      | R016 | 7          | partial | writer-past-timeout | during-call          | item-failure  | same         | local | same | free | none       | 0    | 3..17 | 2         | 2          | kept       | ok          |
      | R017 | 7          | full    | long-reader         | during-call          | ok            | other-model  | local | same | free | none       | 0    | 5..33 | 4         | 4          | kept       | ok          |

    @p0 @linux
    Examples: M2, p0, linux
      | row  | companions | cache   | lock                | death                | model        | fingerprint  | fs    | skew | disk | corruption | exit | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R018 | 0          | missing | free                | after-reply          | ok           | same         | local | same | free | none       | 0    | 5     | 4         | 4          | none       | ok          |
      | R019 | 0          | empty   | long-reader         | during-call          | timeout      | same         | local | same | free | none       | 0    | 5     | 0         | 0          | kept       | ok          |
      | R020 | 0          | partial | long-reader         | during-folder-commit | ok           | same         | local | same | free | none       | 0    | 2..3  | 4         | 4          | kept       | ok          |
      | R021 | 0          | full    | writer-past-timeout | during-call          | timeout      | other-model  | local | same | free | none       | 0    | 5     | 0         | 0          | kept       | ok          |
      | R022 | 1          | partial | free                | during-call          | item-failure | other-model  | local | same | free | none       | 0    | 5..9  | 0         | 0          | kept       | ok          |
      | R023 | 1          | partial | writer-short        | after-reply          | ok           | same         | local | same | free | none       | 0    | 3..5  | 4         | 4          | kept       | ok          |
      | R024 | 1          | partial | holder-killed       | during-call          | ok           | other-prompt | local | same | free | none       | 0    | 5..9  | 4         | 4          | kept       | ok          |
      | R025 | 1          | full    | free                | during-cache-commit  | ok           | other-prompt | local | same | free | none       | 0    | 4..9  | 4         | 4          | kept       | ok          |
      | R026 | 1          | full    | holder-killed       | after-reply          | ok           | other-model  | local | same | free | none       | 0    | 5..9  | 4         | 4          | kept       | ok          |
      | R027 | 7          | partial | writer-short        | during-call          | item-failure | other-prompt | local | same | free | none       | 0    | 5..33 | 0         | 0          | kept       | ok          |
      | R028 | 7          | partial | long-reader         | after-reply          | ok           | other-prompt | local | same | free | none       | 0    | 5..33 | 4         | 4          | kept       | ok          |
      | R029 | 7          | full    | writer-past-timeout | after-reply          | ok           | other-model  | local | same | free | none       | 0    | 33    | 4         | 0          | kept       | ok          |

    @p0 @windows
    Examples: M2, p0, windows
      | row  | companions | cache   | lock                | death               | model         | fingerprint  | fs    | skew | disk | corruption | exit | calls | folder_ok | cache_rows  | prior_rows | cache_check  |
      | R030 | 0          | partial | writer-past-timeout | after-reply         | ok            | same         | local | same | free | none       | 0    | 3     | 4         | 2           | kept       | ok           |
      | R031 | 0          | partial | holder-killed       | after-reply         | ok            | same         | local | same | free | none       | 0    | 3     | 4         | 4           | kept       | ok           |
      | R032 | 0          | full    | free                | after-reply         | ok            | other-prompt | local | same | free | none       | 0    | 5     | 4         | 4           | kept       | ok           |
      | R033 | 0          | full    | writer-past-timeout | during-cache-commit | ok            | other-prompt | local | same | free | none       | 0    | 4..5  | 4         | 0           | kept       | ok           |
      | R034 | 0          | full    | holder-killed       | during-call         | provider-down | other-prompt | local | same | free | none       | 1    | 2     | 0         | 0           | kept       | ok           |
      | R035 | 1          | empty   | writer-past-timeout | during-call         | provider-down | same         | local | same | free | none       | 1    | 3     | 0         | 0           | kept       | ok           |
      | R036 | 1          | partial | writer-short        | during-call         | ok            | same         | local | same | free | none       | 0    | 3..5  | 4         | 4           | kept       | ok           |
      | R037 | 1          | partial | long-reader         | after-reply         | ok            | same         | local | same | free | none       | 0    | 3..5  | 4         | 4           | kept       | ok           |
      | R038 | 1          | full    | long-reader         | during-call         | timeout       | other-model  | local | same | free | none       | 0    | 9     | 0         | 0           | kept       | ok           |
      | R039 | 7          | missing | free                | during-call         | item-failure  | same         | local | same | free | none       | 0    | 5..33 | 0         | 0-or-absent | none       | ok-or-absent |
      | R040 | 7          | missing | free                | after-reply         | ok            | same         | local | same | free | none       | 0    | 5..33 | 4         | 4           | none       | ok           |
      | R041 | 7          | partial | writer-short        | after-reply         | ok            | other-model  | local | same | free | none       | 0    | 5..33 | 4         | 4           | kept       | ok           |

    @p1 @macos
    Examples: M2, p1, macos
      | row  | companions | cache   | lock          | death       | model         | fingerprint | fs           | skew        | disk | corruption   | exit | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R042 | 1          | partial | free          | after-reply | ok            | other-model | readonly-dir | mixed-live  | free | none         | 0    | 5..9  | 4         | open(OQ-8) | open(OQ-8) | ok          |
      | R043 | 1          | partial | holder-killed | during-call | provider-down | same        | local        | cache-newer | free | damaged-page | 1    | 3     | 0..2      | untouched  | untouched  | untouched   |
      | R044 | 7          | full    | writer-short  | during-call | item-failure  | other-model | network      | cache-older | free | none         | 0    | 5..33 | 0         | open(OQ-8) | open(OQ-9) | open(OQ-9)  |
      | R045 | 7          | full    | holder-killed | after-reply | ok            | other-model | local        | cache-older | free | damaged-wal  | 0    | 5..33 | 4         | open(OQ-6) | open(OQ-6) | open(OQ-6)  |

    @p1 @linux
    Examples: M2, p1, linux
      | row  | companions | cache   | lock          | death       | model         | fingerprint  | fs           | skew        | disk           | corruption  | exit | calls | folder_ok | cache_rows  | prior_rows | cache_check  |
      | R046 | 0          | missing | free          | after-reply | ok            | same         | local        | same        | full-on-create | none        | 0    | 5     | 4         | open(OQ-11) | none       | ok-or-absent |
      | R047 | 1          | partial | holder-killed | during-call | provider-down | other-prompt | synced       | same        | free           | damaged-wal | 1    | 3     | 0         | open(OQ-6)  | open(OQ-6) | open(OQ-6)   |
      | R048 | 7          | partial | free          | during-call | timeout       | other-prompt | readonly-dir | same        | free           | not-a-db    | 0    | 33    | 0         | untouched   | untouched  | untouched    |
      | R049 | 7          | partial | writer-short  | after-reply | ok            | same         | local        | cache-newer | free           | damaged-wal | 0    | 3..33 | 4         | untouched   | untouched  | untouched    |

    @p1 @windows
    Examples: M2, p1, windows
      | row  | companions | cache   | lock          | death       | model        | fingerprint  | fs      | skew        | disk           | corruption   | exit | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R050 | 0          | full    | long-reader   | during-call | item-failure | other-prompt | local   | cache-newer | full-on-insert | none         | 0    | 5     | 0         | open(OQ-8) | open(OQ-8) | ok          |
      | R051 | 1          | partial | free          | after-reply | ok           | other-prompt | local   | mixed-live  | free           | not-a-db     | 0    | 5..9  | 4         | open(OQ-6) | open(OQ-6) | open(OQ-6)  |
      | R052 | 1          | partial | holder-killed | after-reply | ok           | other-prompt | network | same        | full-on-insert | none         | 0    | 5..9  | 4         | open(OQ-9) | open(OQ-9) | open(OQ-9)  |
      | R053 | 7          | missing | free          | during-call | timeout      | same         | network | same        | full-on-create | none         | 0    | 33    | 0         | open(OQ-9) | open(OQ-9) | open(OQ-9)  |
      | R054 | 7          | partial | holder-killed | during-call | timeout      | other-prompt | network | mixed-live  | free           | none         | 0    | 33    | 0         | open(OQ-8) | open(OQ-9) | open(OQ-9)  |
      | R055 | 7          | full    | free          | after-reply | ok           | other-model  | synced  | same        | free           | damaged-page | 0    | 5..33 | 4         | open(OQ-6) | open(OQ-6) | open(OQ-6)  |

  @matrix
  Scenario Outline: M3 Indexing applies cache hits to a new folder db
    Given cache.db is in state "<cache>" on "<fs>" with rows under fingerprint "<fingerprint>"
    And the cache file damage is "<corruption>" and the cache volume is "<disk>"
    And the cache schema skew is "<skew>"
    And the cache lock state is "<lock>"
    And folder "F" is not indexed yet and holds 4 items
    And <companions> companion folders run summarize at the same time
    And the summarizer stub answers every request with "<model>"
    When "code-index index" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received 0 requests from the run in "F"
    And the summarizer stub received <calls> requests in total
    And the folder db of "F" holds <folder_ok> ok summaries
    And cache.db holds <cache_rows> rows for the configured fingerprint
    And the cache rows that existed before the run are "<prior_rows>"
    And the cache integrity check on a fresh connection is "<cache_check>"
    And the folder db integrity check on a fresh connection returns "ok" for every folder
    And no code-index process is left running

    @p0 @macos
    Examples: M3, p0, macos
      | row  | companions | cache | lock          | model   | fingerprint | fs    | skew | disk | corruption | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R056 | 1          | full  | holder-killed | timeout | same        | local | same | free | none       | 0     | 4         | 4          | kept       | ok          |

    @p0 @linux
    Examples: M3, p0, linux
      | row  | companions | cache | lock                | model        | fingerprint  | fs    | skew | disk | corruption | calls | folder_ok   | cache_rows | prior_rows | cache_check |
      | R057 | 0          | full  | writer-past-timeout | item-failure | other-prompt | local | same | free | none       | 0     | 0           | 0          | kept       | ok          |

    @p0 @windows
    Examples: M3, p0, windows
      | row  | companions | cache   | lock          | model         | fingerprint | fs    | skew | disk | corruption | calls | folder_ok   | cache_rows | prior_rows | cache_check |
      | R058 | 0          | partial | long-reader   | provider-down | other-model | local | same | free | none       | 0     | 0           | 0          | kept       | ok          |
      | R059 | 1          | full    | holder-killed | provider-down | same        | local | same | free | none       | 0     | 4           | 4          | kept       | ok          |

    @p1 @macos
    Examples: M3, p1, macos
      | row  | companions | cache   | lock                | model         | fingerprint | fs     | skew       | disk           | corruption | calls | folder_ok   | cache_rows | prior_rows | cache_check |
      | R060 | 1          | partial | free                | provider-down | other-model | local  | same       | full-on-insert | not-a-db   | 1     | open(OQ-14) | open(OQ-6) | open(OQ-6) | open(OQ-6)  |
      | R061 | 7          | partial | writer-past-timeout | ok            | other-model | synced | mixed-live | free           | none       | 4..28 | open(OQ-14) | open(OQ-8) | open(OQ-9) | open(OQ-9)  |

    @p1 @windows
    Examples: M3, p1, windows
      | row  | companions | cache | lock        | model         | fingerprint | fs    | skew       | disk | corruption  | calls | folder_ok   | cache_rows | prior_rows | cache_check |
      | R062 | 1          | full  | long-reader | provider-down | other-model | local | mixed-live | free | damaged-wal | 1     | open(OQ-14) | open(OQ-6) | open(OQ-6) | open(OQ-6)  |

  @matrix
  Scenario Outline: M4 Indexing prunes folder orphans and leaves the cache alone
    Given cache.db is in state "<cache>" on "<fs>" with rows under fingerprint "<fingerprint>"
    And the cache file damage is "<corruption>" and the cache volume is "<disk>"
    And the cache schema skew is "<skew>"
    And the cache lock state is "<lock>"
    And folder "F" is indexed and its folder db holds 4 ok summaries for K1..K4
    And the code of K3 and K4 is deleted in "F"
    And <companions> companion folders run summarize at the same time
    And the summarizer stub answers every request with "<model>"
    When "code-index index" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received 0 requests from the run in "F"
    And the summarizer stub received <calls> requests in total
    And the folder db of "F" holds 2 summaries in any status
    And cache.db holds <cache_rows> rows for the configured fingerprint
    And the cache rows that existed before the run are "<prior_rows>"
    And the cache integrity check on a fresh connection is "<cache_check>"
    And the folder db integrity check on a fresh connection returns "ok" for every folder
    And no code-index process is left running

    @p0 @macos
    Examples: M4, p0, macos
      | row  | companions | cache   | lock                | model         | fingerprint | fs    | skew | disk | corruption | calls | cache_rows  | prior_rows | cache_check  |
      | R063 | 0          | full    | writer-past-timeout | provider-down | other-model | local | same | free | none       | 0     | 0           | kept       | ok           |
      | R064 | 7          | missing | free                | provider-down | same        | local | same | free | none       | 7     | 2           | none       | ok           |

    @p0 @linux
    Examples: M4, p0, linux
      | row  | companions | cache   | lock          | model        | fingerprint  | fs    | skew | disk | corruption | calls | cache_rows | prior_rows | cache_check |
      | R065 | 0          | full    | holder-killed | item-failure | same         | local | same | free | none       | 0     | 4          | kept       | ok          |
      | R066 | 1          | empty   | writer-short  | ok           | same         | local | same | free | none       | 2..4  | 4          | kept       | ok          |
      | R067 | 1          | full    | free          | ok           | other-model  | local | same | free | none       | 2..4  | 4          | kept       | ok          |
      | R068 | 7          | partial | long-reader   | item-failure | other-prompt | local | same | free | none       | 4..28 | 2          | kept       | ok          |

    @p1 @linux
    Examples: M4, p1, linux
      | row  | companions | cache | lock        | model   | fingerprint | fs     | skew | disk           | corruption | calls | cache_rows | prior_rows | cache_check |
      | R069 | 1          | empty | long-reader | timeout | same        | synced | same | full-on-insert | none       | 4     | open(OQ-9) | open(OQ-9) | open(OQ-9)  |

    @p1 @windows
    Examples: M4, p1, windows
      | row  | companions | cache   | lock         | model         | fingerprint  | fs           | skew        | disk | corruption   | calls | cache_rows | prior_rows | cache_check |
      | R070 | 0          | empty   | long-reader  | item-failure  | same         | network      | same        | free | damaged-page | 0     | open(OQ-6) | open(OQ-6) | open(OQ-6)  |
      | R071 | 7          | partial | free         | provider-down | other-model  | readonly-dir | same        | free | damaged-wal  | 7     | untouched  | untouched  | untouched   |
      | R072 | 7          | full    | writer-short | provider-down | other-prompt | synced       | cache-older | free | none         | 7     | open(OQ-8) | open(OQ-9) | open(OQ-9)  |

  @matrix @kill
  Scenario Outline: M5 Indexing killed while it commits to the folder db, then run again
    # op index-apply uses the fixture of M3, op index-prune the fixture of M4.
    Given cache.db is in state "<cache>" on "<fs>" with rows under fingerprint "<fingerprint>"
    And the cache file damage is "<corruption>" and the cache volume is "<disk>"
    And the cache schema skew is "<skew>"
    And the cache lock state is "<lock>"
    And folder "F" is prepared for "<op>"
    And <companions> companion folders run summarize at the same time
    And the summarizer stub answers every request with "<model>"
    When "code-index index" starts in folder "F"
    And the process in "F" is killed at "during-folder-commit"
    Then the folder db integrity check on a fresh connection returns "ok" for every folder
    When "code-index index" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received 0 requests from the run in "F"
    And the summarizer stub received <calls> requests in total
    And the folder db of "F" holds <folder_ok> ok summaries
    And cache.db holds <cache_rows> rows for the configured fingerprint
    And the cache rows that existed before the run are "<prior_rows>"
    And the cache integrity check on a fresh connection is "<cache_check>"
    And the folder db integrity check on a fresh connection returns "ok" for every folder
    And no code-index process is left running

    @p0 @macos
    Examples: M5, p0, macos
      | row  | op          | companions | cache   | lock          | model         | fingerprint  | fs    | skew | disk | corruption | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R073 | index-prune | 0          | full    | free          | item-failure  | same         | local | same | free | none       | 0     | 2         | 4          | kept       | ok          |
      | R074 | index-prune | 1          | partial | long-reader   | ok            | other-prompt | local | same | free | none       | 2..4  | 2         | 4          | kept       | ok          |
      | R075 | index-prune | 1          | full    | holder-killed | provider-down | same         | local | same | free | none       | 0     | 2         | 4          | kept       | ok          |
      | R076 | index-apply | 7          | full    | writer-short  | item-failure  | same         | local | same | free | none       | 0     | 4         | 4          | kept       | ok          |

    @p0 @linux
    Examples: M5, p0, linux
      | row  | op          | companions | cache   | lock                | model         | fingerprint  | fs    | skew | disk | corruption | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R077 | index-prune | 0          | partial | writer-short        | timeout       | same         | local | same | free | none       | 0     | 2         | 2          | kept       | ok          |
      | R078 | index-prune | 0          | partial | holder-killed       | item-failure  | other-prompt | local | same | free | none       | 0     | 2         | 2          | kept       | ok          |
      | R079 | index-apply | 1          | full    | writer-past-timeout | ok            | same         | local | same | free | none       | 0     | 4         | 4          | kept       | ok          |
      | R080 | index-apply | 7          | empty   | free                | provider-down | same         | local | same | free | none       | 7     | 0         | 0          | kept       | ok          |

    @p0 @windows
    Examples: M5, p0, windows
      | row  | op          | companions | cache   | lock                | model        | fingerprint  | fs    | skew | disk | corruption | calls | folder_ok   | cache_rows  | prior_rows | cache_check  |
      | R081 | index-prune | 0          | full    | holder-killed       | item-failure | other-model  | local | same | free | none       | 0     | 2           | 2           | kept       | ok           |
      | R082 | index-apply | 1          | missing | free                | timeout      | same         | local | same | free | none       | 4     | 0           | 0-or-absent | none       | ok-or-absent |
      | R083 | index-prune | 1          | partial | writer-short        | timeout      | other-model  | local | same | free | none       | 2..4  | 2           | 2           | kept       | ok           |
      | R084 | index-apply | 7          | full    | writer-past-timeout | timeout      | other-prompt | local | same | free | none       | 28    | 0           | 0           | kept       | ok           |
      | R085 | index-apply | 7          | full    | holder-killed       | timeout      | same         | local | same | free | none       | 0     | 4           | 4           | kept       | ok           |
      | R086 | index-prune | 7          | partial | long-reader         | timeout      | other-model  | local | same | free | none       | 14..28 | 2           | 2           | kept       | ok           |

    @p1 @macos
    Examples: M5, p1, macos
      | row  | op          | companions | cache   | lock                | model         | fingerprint  | fs           | skew        | disk           | corruption   | calls | folder_ok   | cache_rows | prior_rows | cache_check |
      | R087 | index-apply | 0          | empty   | free                | timeout       | same         | readonly-dir | cache-older | free           | none         | 0     | 0           | open(OQ-8) | open(OQ-8) | ok          |
      | R088 | index-apply | 0          | empty   | writer-past-timeout | item-failure  | same         | network      | same        | free           | damaged-wal  | 0     | 0           | open(OQ-6) | open(OQ-6) | open(OQ-6)  |
      | R089 | index-apply | 0          | partial | writer-past-timeout | ok            | other-prompt | local        | cache-newer | free           | damaged-page | 0     | 0           | untouched  | untouched  | untouched   |
      | R090 | index-prune | 1          | missing | free                | provider-down | same         | local        | mixed-live  | full-on-create | none         | 1     | 2           | open(OQ-8) | open(OQ-8) | ok          |
      | R091 | index-prune | 7          | missing | free                | timeout       | same         | local        | mixed-live  | full-on-insert | none         | 28    | 2           | open(OQ-8) | open(OQ-8) | ok          |

    @p1 @linux
    Examples: M5, p1, linux
      | row  | op          | companions | cache | lock         | model   | fingerprint | fs     | skew | disk           | corruption  | calls | folder_ok | cache_rows | prior_rows | cache_check |
      | R092 | index-prune | 0          | full  | writer-short | timeout | other-model | local  | same | full-on-insert | damaged-wal | 0     | 2         | open(OQ-6) | open(OQ-6) | open(OQ-6)  |
      | R093 | index-prune | 7          | empty | free         | ok      | same        | synced | same | free           | not-a-db    | 4..28 | 2         | open(OQ-6) | open(OQ-6) | open(OQ-6)  |

    @p1 @windows
    Examples: M5, p1, windows
      | row  | op          | companions | cache   | lock        | model        | fingerprint | fs           | skew        | disk           | corruption   | calls | folder_ok | cache_rows  | prior_rows | cache_check  |
      | R094 | index-apply | 0          | missing | free        | item-failure | same        | local        | same        | full-on-create | none         | 0     | 0         | open(OQ-11) | none       | ok-or-absent |
      | R095 | index-apply | 0          | empty   | long-reader | timeout      | same        | synced       | cache-newer | free           | none         | 0     | 0         | open(OQ-8)  | open(OQ-9) | open(OQ-9)   |
      | R096 | index-prune | 1          | partial | free        | timeout      | other-model | readonly-dir | cache-newer | free           | none         | 4     | 2         | untouched   | untouched  | untouched    |
      | R097 | index-prune | 1          | full    | long-reader | ok           | other-model | local        | cache-older | free           | damaged-page | 4     | 2         | open(OQ-6)  | open(OQ-6) | open(OQ-6)   |

  @matrix
  Scenario Outline: M6 Backfill that completes
    Given cache.db is in state "<cache>" on "<fs>" with rows under fingerprint "<fingerprint>"
    And the cache file damage is "<corruption>" and the cache volume is "<disk>"
    And the cache schema skew is "<skew>"
    And the cache lock state is "<lock>"
    And folder "F" is indexed and its folder db holds 4 ok summaries for K1..K4 under "stub|m1|p1"
    And <companions> companion folders run summarize at the same time
    And the summarizer stub answers every request with "<model>"
    When the cache backfill runs over folder "F" until it exits
    Then the exit code of the backfill is <exit>
    And the summarizer stub received 0 requests from the run in "F"
    And the summarizer stub received <calls> requests in total
    And the folder db of "F" holds 4 ok summaries
    And cache.db holds <cache_rows> rows for the configured fingerprint
    And the cache rows that existed before the run are "<prior_rows>"
    And the cache integrity check on a fresh connection is "<cache_check>"
    And the folder db integrity check on a fresh connection returns "ok" for every folder
    And no code-index process is left running

    @p0 @macos
    Examples: M6, p0, macos
      | row  | companions | cache   | lock                | model         | fingerprint  | fs    | skew | disk | corruption | exit        | calls | cache_rows | prior_rows | cache_check |
      | R098 | 1          | partial | writer-past-timeout | provider-down | same         | local | same | free | none       | 0           | 1     | 2          | kept       | ok          |
      | R099 | 1          | full    | long-reader         | provider-down | other-prompt | local | same | free | none       | 0           | 0..1  | 4          | kept       | ok          |
      | R100 | 7          | partial | writer-short        | timeout       | other-model  | local | same | free | none       | 0           | 0..28 | 4          | kept       | ok          |

    @p0 @windows
    Examples: M6, p0, windows
      | row  | companions | cache | lock                | model         | fingerprint  | fs    | skew | disk | corruption | exit        | calls | cache_rows | prior_rows | cache_check |
      | R101 | 0          | full  | free                | provider-down | same         | local | same | free | none       | 0           | 0     | 4          | kept       | ok          |
      | R102 | 7          | full  | writer-past-timeout | timeout       | other-prompt | local | same | free | none       | 0           | 28    | 0          | kept       | ok          |

    @p1 @macos
    Examples: M6, p1, macos
      | row  | companions | cache | lock                | model        | fingerprint | fs      | skew        | disk | corruption   | exit        | calls | cache_rows | prior_rows | cache_check |
      | R103 | 0          | full  | free                | timeout      | other-model | network | same        | free | not-a-db     | open(OQ-12) | 0     | open(OQ-6) | open(OQ-6) | open(OQ-6)  |
      | R104 | 1          | empty | writer-short        | item-failure | same        | local   | mixed-live  | free | damaged-page | open(OQ-12) | 0..4  | open(OQ-6) | open(OQ-6) | open(OQ-6)  |
      | R105 | 7          | full  | writer-past-timeout | item-failure | same        | local   | cache-newer | free | damaged-wal  | 0           | 0..28 | untouched  | untouched  | untouched   |

    @p1 @linux
    Examples: M6, p1, linux
      | row  | companions | cache   | lock | model         | fingerprint | fs           | skew        | disk           | corruption | exit        | calls | cache_rows | prior_rows | cache_check |
      | R106 | 0          | missing | free | ok            | same        | synced       | same        | full-on-create | none       | open(OQ-12) | 0     | open(OQ-9) | open(OQ-9) | open(OQ-9)  |
      | R107 | 7          | missing | free | ok            | same        | readonly-dir | mixed-live  | free           | none       | open(OQ-12) | 4..28 | open(OQ-8) | open(OQ-8) | ok          |
      | R108 | 7          | full    | free | provider-down | other-model | network      | cache-newer | free           | none       | open(OQ-12) | 0..7  | open(OQ-8) | open(OQ-9) | open(OQ-9)  |

  @matrix @kill
  Scenario Outline: M7 Backfill killed while it commits to the cache, then run again
    Given cache.db is in state "<cache>" on "<fs>" with rows under fingerprint "<fingerprint>"
    And the cache file damage is "<corruption>" and the cache volume is "<disk>"
    And the cache schema skew is "<skew>"
    And the cache lock state is "<lock>"
    And folder "F" is indexed and its folder db holds 4 ok summaries for K1..K4 under "stub|m1|p1"
    And <companions> companion folders run summarize at the same time
    And the summarizer stub answers every request with "<model>"
    When the cache backfill starts over folder "F"
    And the backfill process is killed at "during-cache-commit"
    Then no cache row has an empty text
    And the folder db integrity check on a fresh connection returns "ok" for every folder
    When the cache backfill runs over folder "F" until it exits
    Then the exit code of the backfill is <exit>
    And the summarizer stub received <calls> requests in total
    And the folder db of "F" holds 4 ok summaries
    And cache.db holds <cache_rows> rows for the configured fingerprint
    And the cache rows that existed before the run are "<prior_rows>"
    And the cache integrity check on a fresh connection is "<cache_check>"
    And no code-index process is left running

    @p0 @macos
    Examples: M7, p0, macos
      | row  | companions | cache   | lock                | model         | fingerprint  | fs    | skew | disk | corruption | exit        | calls | cache_rows | prior_rows | cache_check |
      | R109 | 0          | missing | free                | provider-down | same         | local | same | free | none       | 0           | 0     | 4          | none       | ok          |
      | R110 | 0          | partial | holder-killed       | provider-down | other-prompt | local | same | free | none       | 0           | 0     | 4          | kept       | ok          |
      | R111 | 1          | full    | writer-short        | timeout       | other-model  | local | same | free | none       | 0           | 0..4  | 4          | kept       | ok          |
      | R112 | 7          | partial | writer-past-timeout | provider-down | other-prompt | local | same | free | none       | 0           | 7     | 0          | kept       | ok          |
      | R113 | 7          | full    | long-reader         | timeout       | other-model  | local | same | free | none       | 0           | 0..28 | 4          | kept       | ok          |

    @p0 @linux
    Examples: M7, p0, linux
      | row  | companions | cache   | lock                | model         | fingerprint  | fs    | skew | disk | corruption | exit        | calls | cache_rows | prior_rows | cache_check |
      | R114 | 0          | full    | writer-short        | ok            | other-model  | local | same | free | none       | 0           | 0     | 4          | kept       | ok          |
      | R115 | 1          | partial | writer-past-timeout | timeout       | same         | local | same | free | none       | 0           | 2     | 2          | kept       | ok          |
      | R116 | 1          | full    | long-reader         | provider-down | same         | local | same | free | none       | 0           | 0     | 4          | kept       | ok          |
      | R117 | 7          | partial | holder-killed       | timeout       | other-prompt | local | same | free | none       | 0           | 0..28 | 4          | kept       | ok          |

    @p0 @windows
    Examples: M7, p0, windows
      | row  | companions | cache   | lock                | model        | fingerprint  | fs    | skew | disk | corruption | exit        | calls | cache_rows | prior_rows | cache_check |
      | R118 | 0          | partial | long-reader         | item-failure | other-prompt | local | same | free | none       | 0           | 0     | 4          | kept       | ok          |
      | R119 | 1          | empty   | writer-past-timeout | item-failure | same         | local | same | free | none       | 0           | 4     | 0          | kept       | ok          |
      | R120 | 1          | full    | holder-killed       | timeout      | other-model  | local | same | free | none       | 0           | 0..4  | 4          | kept       | ok          |
      | R121 | 7          | full    | free                | timeout      | same         | local | same | free | none       | 0           | 0     | 4          | kept       | ok          |
      | R122 | 7          | full    | writer-short        | ok           | same         | local | same | free | none       | 0           | 0     | 4          | kept       | ok          |

    @p1 @macos
    Examples: M7, p1, macos
      | row  | companions | cache | lock        | model        | fingerprint | fs      | skew        | disk | corruption | exit        | calls | cache_rows | prior_rows | cache_check |
      | R123 | 1          | full  | long-reader | item-failure | same        | network | cache-newer | free | none       | open(OQ-12) | 0..4  | open(OQ-8) | open(OQ-9) | open(OQ-9)  |

    @p1 @linux
    Examples: M7, p1, linux
      | row  | companions | cache   | lock                | model | fingerprint | fs    | skew        | disk           | corruption | exit        | calls | cache_rows | prior_rows | cache_check |
      | R124 | 0          | partial | writer-past-timeout | ok    | same        | local | cache-older | full-on-insert | none       | open(OQ-12) | 0     | open(OQ-8) | open(OQ-8) | ok          |

    @p1 @windows
    Examples: M7, p1, windows
      | row  | companions | cache   | lock        | model        | fingerprint  | fs     | skew        | disk           | corruption | exit        | calls | cache_rows | prior_rows | cache_check |
      | R125 | 1          | full    | long-reader | item-failure | other-prompt | synced | cache-older | free           | none       | open(OQ-12) | 0..4  | open(OQ-8) | open(OQ-9) | open(OQ-9)  |
      | R126 | 7          | missing | free        | item-failure | same         | local  | mixed-live  | full-on-create | none       | open(OQ-12) | 0..28 | open(OQ-8) | open(OQ-8) | ok          |

  # ---------------------------------------------------------------------------
  # Open questions: only the invariants are asserted
  # ---------------------------------------------------------------------------

  @p1 @open-question
  Scenario: Q03 A summary stored in the folder db but not in the cache
    Given folder "F" is indexed and holds 1 pending item with no summary
    And cache.db is in state "empty"
    And the summarizer stub answers every request with "ok"
    When "code-index summarize" starts in folder "F"
    And the process in "F" is killed between its two writes of the summary
    And "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received 1..2 requests in total
    And the folder db of "F" holds 1 ok summaries
    And the cache integrity check on a fresh connection is "ok"
    And cache.db holds 1 rows for the configured fingerprint

  @p1 @open-question
  Scenario Outline: Q04 A failed or timed-out call and the cache
    Given folder "F" is indexed and holds 1 pending item with no summary
    And cache.db is in state "empty"
    And the summarizer stub answers every request with "<model>"
    When "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received 1 requests in total
    And the folder db of "F" holds 0 ok summaries
    And no cache row has an empty text
    And cache.db holds 0 rows for the configured fingerprint

    Examples:
      | model        |
      | item-failure |
      | timeout      |

  @p1 @open-question
  Scenario: Q05 Which text the loser of a double miss keeps
    Given 2 folders "G1".."G2" are indexed and each holds the same 1 pending item
    And cache.db is in state "empty"
    And the summarizer stub holds every request until it has received 2 requests, then answers request i with text "T-i"
    When "code-index summarize" runs in all 2 folders at the same time until every run exits
    Then the exit code of every run is 0
    And cache.db holds 1 rows for the configured fingerprint
    And the folder db of every folder holds 1 ok summaries
    And each folder db holds the reply to its own request and one of them is the text of the kept cache row

  @p1 @open-question
  Scenario: Q07 How long a run waits for a busy cache and what it reports
    Given folder "F" is indexed and holds 4 pending items with no summary
    And a holder process keeps a write transaction open on cache.db until the scenario ends
    And the summarizer stub answers every request with "ok"
    When "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the folder db of "F" holds 4 ok summaries
    And the run takes at most 20 seconds
    And the output of the run warns that the cache was not written

  @p1 @open-question
  Scenario Outline: Q08 Binaries with different cache schema versions
    Given cache.db holds 4 rows written by the "<writer>" binary
    And folder "F" is indexed and holds 4 pending items with no summary
    And the summarizer stub answers every request with "ok"
    When "code-index summarize" of the "<reader>" binary runs in folder "F" until it exits
    Then the folder db of "F" holds 4 ok summaries
    And the folder db integrity check on a fresh connection returns "ok"
    And the cache integrity check on a fresh connection is "ok"
    And the exit code of the run in "F" is 0
    And the summarizer stub received 4 requests in total
    And the cache file is left as it was

    Examples:
      | writer | reader |
      | newer  | current |
      | older  | current |

  @p1 @open-question @manual
  Scenario Outline: Q09 Cache on a synced or network location
    Given the cache path is set to a folder on "<location>"
    And folder "F" is not indexed yet and holds 4 items
    And the summarizer stub answers every request with "ok"
    When "code-index index" runs in folder "F" until it exits
    And "code-index summarize" runs in folder "F" until it exits
    Then the exit code of every run is 0
    And the folder db of "F" holds 4 ok summaries
    And the folder db integrity check on a fresh connection returns "ok"
    And the cache is used as given, the location is not checked

    @macos @windows
    Examples:
      | location                 |
      | a cloud-synced folder    |

    @macos @linux @windows
    Examples:
      | location                 |
      | an SMB share             |

    @linux
    Examples:
      | location                 |
      | an NFS mount             |

  @p1 @open-question
  Scenario Outline: Q13 Cache hits and the cost guards
    Given folder "F" is indexed and holds 4 pending items with no summary
    And cache.db holds 4 rows for the items of "F" under "stub|m1|p1"
    And the summarize guard "<guard>" is set to 2
    When "code-index summarize" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received 0 requests in total
    And the folder db of "F" holds 4 ok summaries
    And the usage counter of the folder db of "F" is 0

    Examples:
      | guard                       |
      | summarize.max_items_per_day |
      | --limit                     |

  @p1 @open-question
  Scenario: Q14 Indexing with rows of another fingerprint only
    Given folder "F" is not indexed yet and holds 4 items
    And cache.db holds 4 rows for the items of "F" under "stub|m0|p1"
    When "code-index index" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And the summarizer stub received 0 requests in total
    And cache.db holds 4 rows under fingerprint "stub|m0|p1"
    And the folder db of "F" holds 0 ok summaries

  @p1 @open-question
  Scenario: Q17 Forced re-summarizing and the cache
    Given folder "F" holds 4 items summarized through the cache under "stub|m1|p1"
    And the summarizer stub request count is reset to 0
    And the summarizer stub answers every request with text "T-forced"
    When "code-index summarize --force" runs in folder "F" until it exits
    Then the exit code of the run in "F" is 0
    And cache.db holds 4 rows for the configured fingerprint
    And the summarizer stub received 4 requests in total
    And the cache rows that existed before the run are "kept"
