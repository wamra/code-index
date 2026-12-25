CREATE TABLE IF NOT EXISTS meta (
  key TEXT PRIMARY KEY,
  value TEXT
);

CREATE TABLE IF NOT EXISTS files (
  id INTEGER PRIMARY KEY,
  path TEXT NOT NULL UNIQUE,      -- relative to the workspace root, '/' separators
  lang TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  mtime INTEGER,                  -- unix nanoseconds
  size INTEGER,
  indexed_at TEXT,
  status TEXT NOT NULL DEFAULT 'ok',  -- ok | failed
  fail_reason TEXT
);

CREATE TABLE IF NOT EXISTS symbols (
  id INTEGER PRIMARY KEY,
  file_id INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  qualified_name TEXT NOT NULL,
  kind TEXT NOT NULL,             -- lowercase LSP SymbolKind name, or 'alias'
  parent_id INTEGER REFERENCES symbols(id) ON DELETE CASCADE,
  start_line INTEGER, start_col INTEGER,
  end_line INTEGER, end_col INTEGER,
  sel_line INTEGER, sel_col INTEGER,
  signature TEXT,
  doc TEXT,
  body_sha256 TEXT,
  source TEXT NOT NULL DEFAULT 'lsp',  -- lsp | ast (alias symbols, rebuilt with the edges) | extract (symbol records of an extractor)
  summary_key TEXT                -- content key of the symbol's summary (store.SymbolKey); NULL until computed
);
CREATE INDEX IF NOT EXISTS symbols_file ON symbols(file_id);
CREATE INDEX IF NOT EXISTS symbols_name ON symbols(name);
CREATE INDEX IF NOT EXISTS symbols_qname ON symbols(qualified_name);

-- Call-graph edges. A column added after the first release needs a migration in store.Open.
CREATE TABLE IF NOT EXISTS edges (
  id INTEGER PRIMARY KEY,
  src_symbol_id INTEGER REFERENCES symbols(id) ON DELETE CASCADE,
  dst_symbol_id INTEGER REFERENCES symbols(id) ON DELETE SET NULL,
  dst_name TEXT,
  kind TEXT NOT NULL,             -- calls | alias_of | imports | dot_sources | invokes | implements | extends (src = implementing type or method, dst = interface or supertype; file_id, line, col = name of src) | uses (a reference that is not a call: src = enclosing symbol or NULL, dst = referenced symbol, file_id, line, col = the site, usage says how). Not 'references': databases of the first release can hold that kind with another meaning, and calls rows with reason 'references' are call candidates
  file_id INTEGER REFERENCES files(id) ON DELETE CASCADE,
  line INTEGER, col INTEGER,
  source TEXT NOT NULL,           -- lsp | ast | lsp+ast
  confidence TEXT NOT NULL,       -- exact | alias | candidate | dynamic | unresolved
  reason TEXT,                    -- why the extractor chose this edge (direct, alias, call-hierarchy, ...); NULL when it said nothing
  provenance TEXT NOT NULL DEFAULT 'unknown',  -- exact | inferred | unknown (an edge written before provenance existed; rewritten when its language's edges are computed again)
  usage TEXT                      -- uses edges only: read | write | type | other; NULL for every other kind
);
CREATE INDEX IF NOT EXISTS edges_src ON edges(src_symbol_id);
CREATE INDEX IF NOT EXISTS edges_dst ON edges(dst_symbol_id);

-- LLM summaries, keyed by the content they describe (symbols.summary_key and
-- chunks.summary_key hold the same key), so rewriting a file's rows keeps the
-- summaries of code that did not change. Rows nothing refers to any more are
-- pruned (store.PruneSummaries). A database made before this layout has an unused
-- summaries table of another shape; store.Open replaces it.
CREATE TABLE IF NOT EXISTS summaries (
  id INTEGER PRIMARY KEY,
  content_key TEXT NOT NULL UNIQUE,
  kind TEXT NOT NULL,             -- function | chunk
  fingerprint TEXT NOT NULL,      -- provider|model|prompt version of the summarizer that made it
  text TEXT,                      -- one line; NULL when failed
  status TEXT NOT NULL DEFAULT 'ok',  -- ok | failed
  fail_reason TEXT,
  attempts INTEGER NOT NULL DEFAULT 0,  -- failed attempts in a row
  run INTEGER NOT NULL DEFAULT 0,       -- summarize run that last tried it (a run tries an item once)
  updated_at TEXT
);

CREATE TABLE IF NOT EXISTS chunks (
  id INTEGER PRIMARY KEY,
  target_kind TEXT NOT NULL,      -- symbol | file | module
  target_id INTEGER NOT NULL,
  file_id INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  text TEXT NOT NULL,
  text_sha256 TEXT NOT NULL,
  embed_fingerprint TEXT,
  embedded_at TEXT,               -- NULL = pending, 'failed' = parked
  summary_key TEXT                -- content key of the summary that describes this chunk; NULL until computed
);
CREATE INDEX IF NOT EXISTS chunks_target ON chunks(target_kind, target_id);
CREATE INDEX IF NOT EXISTS chunks_file ON chunks(file_id);
CREATE INDEX IF NOT EXISTS chunks_pending ON chunks(id) WHERE embedded_at IS NULL;

-- chunk_vec is created by store.EnsureVec once the embedding size is known.

-- Both FTS tables use the chunk / symbol id as rowid.
CREATE VIRTUAL TABLE IF NOT EXISTS chunk_fts USING fts5(
  text,
  tokenize='unicode61'
);

-- Summary text, rowid = summaries.id. Independent of chunk_fts and chunk_vec.
CREATE VIRTUAL TABLE IF NOT EXISTS summary_fts USING fts5(
  text,
  tokenize='unicode61'
);

CREATE VIRTUAL TABLE IF NOT EXISTS name_fts USING fts5(
  name,
  qualified_name,
  path,
  tokenize='trigram'
);

-- Vectors of chunks whose file is being re-indexed. Re-indexing rewrites a file's
-- chunks under new ids; the vector of each embedded chunk waits here, keyed by
-- the file and the hash of the chunk text, until store.RestoreVectors gives it
-- back to the new chunk with the same text. Rows of a file that was indexed
-- successfully are removed at the end of the run; rows of a failed file stay for
-- its retry; deleting the file removes them.
CREATE TABLE IF NOT EXISTS vec_stash (
  file_id INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  text_sha256 TEXT NOT NULL,
  embed_fingerprint TEXT NOT NULL,
  embedded_at TEXT NOT NULL,
  embedding BLOB NOT NULL,
  PRIMARY KEY (file_id, text_sha256)
) WITHOUT ROWID;

-- Which summaries have a vector, and for which embedder. summary_id is
-- summaries.id and the rowid of summary_vec (created by store.EnsureVec once the
-- embedding size is known, like chunk_vec). Summaries are content-addressed and
-- keep their id when a file is re-indexed, so a vector stays valid for as long as
-- the summary text and the embed fingerprint do. embedded_at is 'failed' for a
-- summary the embedder refused (no vector row). The row goes when the summary
-- text changes or the summary is pruned.
CREATE TABLE IF NOT EXISTS summary_embeds (
  summary_id INTEGER PRIMARY KEY,
  content_key TEXT NOT NULL,
  embed_fingerprint TEXT NOT NULL,
  embedded_at TEXT NOT NULL
);

-- Body text: line windows of every indexed file's text, comments and literals
-- included, for full-text search over what chunk_fts does not hold (the code
-- inside functions). body_fts keeps the window text itself, rowid = body_chunks.id,
-- so the text is stored once. files.body_sha is the sha256 of the file content
-- whose windows are stored ('' or NULL = none yet); store.Open adds that column
-- to an index made before this table existed, and the next `index` fills it.
CREATE TABLE IF NOT EXISTS body_chunks (
  id INTEGER PRIMARY KEY,
  file_id INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  start_line INTEGER NOT NULL,    -- 1-based, inclusive
  end_line INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS body_chunks_file ON body_chunks(file_id);

CREATE VIRTUAL TABLE IF NOT EXISTS body_fts USING fts5(
  text,
  words,                          -- sub-words of the camelCase identifiers in text (store.BodyWords)
  tokenize='unicode61'
);
