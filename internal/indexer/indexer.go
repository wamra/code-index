// Package indexer walks a workspace, asks language servers for symbols and
// writes files, symbols and chunks to the store.
package indexer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/extract"
	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/imports"
	"github.com/wamra/code-index/internal/lsp"
	"github.com/wamra/code-index/internal/store"
)

// ErrLocked means another code-index run holds the database lock.
var ErrLocked = errors.New("another code-index run holds the lock for this database")

// Options tunes Run.
type Options struct {
	Root  string // absolute workspace root
	Force bool   // re-index files even when unchanged
	Log   io.Writer
	// Open starts a language server; nil means lsp.Start.
	Open func(lsp.Spec) (*lsp.Client, error)
	// EmptyRetryDelays overrides the waits before an lsp extractor re-asks for
	// symbols after an empty answer (nil = extract.EmptyRetryDelays).
	EmptyRetryDelays []time.Duration
	// NoEdges skips call-graph edges (LSP references and AST extractors).
	NoEdges bool
	// UsageBudget, when not zero, is the longest the usage stage of one language may take
	// (it never takes more than half of what is left of the run's own deadline).
	UsageBudget time.Duration
	// usages is index.usages; Run sets it from the config.
	usages bool
	// bodyMax is the largest file size that gets body text (0 = none); Run sets it from the config.
	bodyMax int64
	// Extract replaces the subprocess of every exec extractor (a test seam, see
	// extract.ExecFunc); nil means each exec extractor runs its configured command.
	Extract ExtractFunc
	// ImportEnv is how the import providers run commands and find tools (a test seam; the zero value
	// runs the real commands). ImportTimeout bounds one provider when set (default DefaultImportTimeout).
	ImportEnv     imports.Env
	ImportTimeout time.Duration
}

// Result summarizes a run.
type Result struct {
	Scanned   int // files of configured languages found
	Indexed   int
	Unchanged int
	Failed    int
	// Changed counts the files that were edited while the run read them: they
	// keep what the index had and the next run reads them again.
	Changed  int
	Deleted  int
	TooLarge int
	// BodyFilled counts the files whose body text was stored without indexing the
	// file again (an index made before body search, or body search turned on).
	BodyFilled int
	Binary     int
	Symbols    int
	Chunks     int
	// LangErrors holds a message per language whose server could not be used.
	LangErrors map[string]string
	// FileErrors lists "path: reason" for files that failed.
	FileErrors []string
	// Edges counts the edges written, Aliases the alias symbols the AST
	// extractor created, in the languages whose edges were recomputed.
	Edges, Aliases, EdgeLangs int
	// Relations counts the type relations (implements, extends) written, not included in Edges.
	Relations int
	// Uses counts the uses rows (references that are not calls) written, not included in Edges.
	Uses int
	// ImportEdges counts the import edges written by the import providers (ImportExternal of them to
	// modules outside the workspace), ImportLangs the languages they ran for.
	ImportEdges, ImportExternal, ImportLangs int
	// Notes are one-line remarks about skipped optional work (no pwsh, ...).
	Notes   []string
	Elapsed time.Duration
}

type fileRow struct {
	id     int64
	sha    string
	mtime  int64
	size   int64
	status string
	lang   string
}

func (o Options) logf(format string, a ...any) {
	if o.Log != nil {
		fmt.Fprintf(o.Log, format+"\n", a...)
	}
}

// Run indexes the workspace: new and changed files (by sha256) are sent to
// their language server, deleted files and files that became ignored are
// dropped. The index is not touched for languages whose server cannot start.
func Run(ctx context.Context, st *store.Store, cfg config.Config, o Options) (Result, error) {
	start := time.Now()
	res := Result{LangErrors: map[string]string{}}
	root := o.Root

	lock, err := filelock.Try(filepath.Join(filepath.Dir(st.Path()), "index.lock"))
	if errors.Is(err, filelock.ErrLocked) {
		return res, ErrLocked
	}
	if err != nil {
		return res, err
	}
	defer lock.Release()

	if prev, err := st.Meta(ctx, "root"); err != nil {
		return res, err
	} else if prev != "" && prev != root {
		return res, fmt.Errorf("this database indexes %s, not %s", prev, root)
	}
	if err := st.SetMeta(ctx, "root", root); err != nil {
		return res, err
	}

	o.bodyMax = bodyLimit(cfg)
	o.usages = cfg.Index.UsagesOn()
	cands, ws, err := walk(root, cfg)
	if err != nil {
		return res, err
	}
	res.TooLarge = ws.TooLarge
	res.Scanned = len(cands)

	existing, err := loadFiles(ctx, st.DB())
	if err != nil {
		return res, err
	}
	hasVec := false
	if d, err := st.VecDims(ctx); err == nil && d > 0 {
		hasVec = true
	}

	// Cache key of each language's edges (extractors/README.md section 5). The
	// stored value is "" (edges only), the current fingerprint (up to date) or
	// anything else (an older fingerprint or the legacy "1"): the language is
	// fully stale and all its files are re-indexed.
	fpMemo := map[string]string{}
	fingerprint := func(lang string) string {
		if _, ok := fpMemo[lang]; !ok {
			fpMemo[lang] = langFingerprint(ctx, cfg, lang, root)
		}
		return fpMemo[lang]
	}
	candLangs := map[string]bool{}
	for _, c := range cands {
		if c.lang != config.TextLang {
			candLangs[c.lang] = true
		}
	}
	storedEdges := map[string]string{}
	relStored := map[string]string{}
	usagesStored := map[string]string{}
	fullStale := map[string]bool{}
	for l := range candLangs {
		stored, err := st.Meta(ctx, edgesMetaKey(l))
		if err != nil {
			return res, err
		}
		storedEdges[l] = stored
		if relStored[l], err = st.Meta(ctx, relationsMetaKey(l)); err != nil {
			return res, err
		}
		if usagesStored[l], err = st.Meta(ctx, usagesMetaKey(l)); err != nil {
			return res, err
		}
		fullStale[l] = stored != "" && stored != fingerprint(l)
	}

	// Decide per file: unchanged, or needs indexing.
	byLang := map[string][]workItem{}
	seen := make(map[string]bool, len(cands))
	for _, c := range cands {
		seen[c.rel] = true
		row, known := existing[c.rel]
		reindex := o.Force || fullStale[c.lang]
		if known && !reindex && row.status == "ok" && row.lang == c.lang && row.size == c.size && row.mtime == c.mtime {
			res.Unchanged++
			continue
		}
		data, err := os.ReadFile(c.abs)
		if err != nil {
			res.Failed++
			res.FileErrors = append(res.FileErrors, c.rel+": "+err.Error())
			continue
		}
		if looksBinary(data) {
			res.Binary++
			continue
		}
		sha := sha256Hex(data)
		if known && !reindex && row.status == "ok" && row.lang == c.lang && row.sha == sha {
			if _, err := st.DB().ExecContext(ctx, `UPDATE files SET mtime=?, size=? WHERE id=?`, c.mtime, c.size, row.id); err != nil {
				return res, err
			}
			res.Unchanged++
			continue
		}
		byLang[c.lang] = append(byLang[c.lang], workItem{c, data, sha})
	}

	// Drop files that vanished, became ignored, or lost their language.
	deletedLangs := map[string]bool{}
	for rel, row := range existing {
		if seen[rel] {
			continue
		}
		if err := dropFile(ctx, st.DB(), row.id, hasVec); err != nil {
			return res, err
		}
		res.Deleted++
		deletedLangs[row.lang] = true
	}

	// Languages whose edges need recomputing: any language with changed or
	// deleted files, every language on --force, and a language whose edges
	// were never computed (or were left stale by a --no-edges run).
	edgeLangs := map[string]bool{}
	for l := range byLang {
		edgeLangs[l] = true
	}
	for l := range deletedLangs {
		edgeLangs[l] = true
	}
	for l := range candLangs {
		if o.Force || storedEdges[l] != fingerprint(l) || relStored[l] != relationsVersion || (o.usages && !usagesCurrent(usagesStored[l])) {
			edgeLangs[l] = true
		}
	}
	for l := range edgeLangs {
		if _, ok := cfg.Languages[l]; !ok || o.NoEdges {
			// A fully stale language is marked after its files are re-indexed (below).
			if o.NoEdges && !fullStale[l] && (len(byLang[l]) > 0 || deletedLangs[l] || o.Force) {
				_ = st.SetMeta(ctx, edgesMetaKey(l), "") // stale now: recompute on the next run
			}
			delete(edgeLangs, l)
		}
	}

	langSet := map[string]bool{}
	for l := range byLang {
		langSet[l] = true
	}
	for l := range edgeLangs {
		langSet[l] = true
	}
	langs := make([]string, 0, len(langSet))
	for l := range langSet {
		langs = append(langs, l)
	}
	sort.Strings(langs)
	// edgesNotDone marks a language whose edges were not computed. A fully stale
	// language keeps its old value, so the next run still finds it stale and
	// re-indexes the files this run did not reach.
	runIncomplete := false
	edgesNotDone := func(lang string) {
		runIncomplete = true
		if !fullStale[lang] {
			_ = st.SetMeta(ctx, edgesMetaKey(lang), "")
		}
	}
	edgesRan := false
	if items := byLang[config.TextLang]; len(items) > 0 {
		indexText(ctx, st, o, items, existing, hasVec, &res)
	}
	for _, lang := range langs {
		if lang == config.TextLang {
			continue // no extractor: written above
		}
		items := byLang[lang]
		lc := cfg.Languages[lang]
		live, notes, serr := startSessions(ctx, o, root, lang, cfg.ExtractorsFor(lang), len(items) > 0, edgeLangs[lang])
		if serr == nil || len(items) == 0 {
			res.Notes = append(res.Notes, notes...) // when the language fails, its error says it all
		}
		if serr != nil {
			closeSessions(live)
			if ctx.Err() != nil {
				break
			}
			if len(items) > 0 {
				res.LangErrors[lang] = serr.Error()
				res.Failed += len(items)
				o.logf("%s: %d file(s) not indexed: %v", lang, len(items), serr)
			} else {
				res.Notes = append(res.Notes, fmt.Sprintf("%s: %v; edges not computed", lang, serr))
			}
			edgesNotDone(lang)
			continue
		}
		if len(items) > 0 {
			sym := symbolSession(live)
			what := sym.ne.Name
			if d, ok := sym.sess.(extract.Describer); ok {
				what = d.Describe()
			}
			o.logf("%s: %s ready, indexing %d file(s)", lang, what, len(items))
			indexItems(ctx, st, o, lang, sym, items, existing, hasVec, &res)
		}
		complete := ctx.Err() == nil && res.LangErrors[lang] == ""
		if edgeLangs[lang] && complete {
			es, err := computeEdges(ctx, st, o, root, lang, live, lc.Extensions)
			res.Notes = append(res.Notes, es.Notes...)
			if err != nil {
				runIncomplete = true
				res.Notes = append(res.Notes, fmt.Sprintf("%s: edges not computed: %v", lang, err))
				_ = st.SetMeta(ctx, edgesMetaKey(lang), "") // the files of this run are current: edges only next time
			} else {
				res.Edges += es.Edges
				res.Aliases += es.Aliases
				res.Relations += es.Relations
				res.Uses += es.Uses
				res.EdgeLangs++
				edgesRan = true
				rel := ""
				if es.Relations > 0 {
					rel = fmt.Sprintf(", %d type relation(s)", es.Relations)
				}
				if es.Uses > 0 {
					rel += fmt.Sprintf(", %d usage(s)", es.Uses)
				}
				o.logf("  %s: %d edge(s)%s, %d alias(es)", lang, es.Edges, rel, es.Aliases)
				_ = st.SetMeta(ctx, edgesMetaKey(lang), fingerprint(lang))
				_ = st.SetMeta(ctx, relationsMetaKey(lang), relationsVersion)
				_ = st.SetMeta(ctx, usagesMetaKey(lang), es.Usage.metaValue(o.usages))
			}
		} else if edgeLangs[lang] {
			edgesNotDone(lang)
		} else if o.NoEdges && fullStale[lang] && complete {
			// --no-edges re-indexed a stale language: the next run rebuilds its edges only.
			_ = st.SetMeta(ctx, edgesMetaKey(lang), "")
		}
		closeSessions(live)
	}
	if res.Changed > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%d file(s) changed while they were indexed; the next run reads them again", res.Changed))
	}
	if err := ctx.Err(); err != nil {
		res.Elapsed = time.Since(start)
		return res, err
	}
	if err := runImports(ctx, st, o, cfg, root, langSet, &res); err != nil {
		return res, err
	}
	if edgesRan {
		n, err := refreshLinks(ctx, st)
		if err != nil {
			return res, err
		}
		o.logf("calls / called by lines changed in %d chunk(s)", n)
	}
	// The chunk texts are final now: chunks whose text equals what was embedded
	// before the rewrite get their vector back instead of waiting for the embedder.
	// The stash is kept when links are still to be computed (their lines change the text).
	if n, err := st.RestoreVectors(ctx, runIncomplete); err != nil {
		return res, err
	} else if n > 0 {
		o.logf("kept the vectors of %d unchanged chunk(s)", n)
	}
	// A file that failed lost its rows, but its code is probably unchanged: its
	// summaries stay until a run without failures, so the next index finds them
	// again instead of paying for them twice.
	if res.Failed == 0 {
		if _, err := store.PruneSummaries(ctx, st.DB()); err != nil {
			return res, err
		}
	}
	// Last, so a cancelled or timed-out fill leaves nothing undone that the next run would not redo:
	// the per-file markers resume it, while the steps above are not repeated once their results are stored.
	if err := syncBody(ctx, st, cfg, root, seen, o, &res); err != nil {
		return res, err
	}
	if err := st.SetMeta(ctx, "last_index_at", time.Now().UTC().Format(time.RFC3339)); err != nil {
		return res, err
	}
	res.Elapsed = time.Since(start)
	return res, nil
}

func edgesMetaKey(lang string) string { return "edges_lang:" + lang }

// relationsVersion is the version of the type-relation (implements, extends) extraction. A
// language whose meta["relations_lang:<lang>"] differs from it has its edges computed
// once more, for the relations only: the files are not indexed again (the language
// fingerprint, which does that, is not changed). Raise it when the extraction changes.
const relationsVersion = "1"

func relationsMetaKey(lang string) string { return "relations_lang:" + lang }

func loadFiles(ctx context.Context, db *sql.DB) (map[string]fileRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, path, sha256, COALESCE(mtime,0), COALESCE(size,0), status, lang FROM files`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]fileRow{}
	for rows.Next() {
		var r fileRow
		var p string
		if err := rows.Scan(&r.id, &p, &r.sha, &r.mtime, &r.size, &r.status, &r.lang); err != nil {
			return nil, err
		}
		out[p] = r
	}
	return out, rows.Err()
}

func dropFile(ctx context.Context, db *sql.DB, id int64, hasVec bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := store.DeleteFileData(ctx, tx, id, hasVec); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM files WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

type fileStats struct{ symbols, chunks int }

func recordFailure(ctx context.Context, st *store.Store, c candidate, sha string, oldID int64, hasVec bool, cause error) error {
	tx, err := st.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := upsertFile(ctx, tx, c, sha, oldID, hasVec, "failed", cause.Error()); err != nil {
		return err
	}
	return tx.Commit()
}

func upsertFile(ctx context.Context, tx *sql.Tx, c candidate, sha string, oldID int64, hasVec bool, status, reason string) (int64, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	if oldID != 0 {
		if hasVec {
			// the new chunks of an unchanged text get their vector back (store.RestoreVectors, at the end of the run)
			if err := store.StashFileVectors(ctx, tx, oldID); err != nil {
				return 0, err
			}
		}
		if err := store.DeleteFileData(ctx, tx, oldID, hasVec); err != nil {
			return 0, err
		}
		_, err := tx.ExecContext(ctx, `UPDATE files SET lang=?, sha256=?, mtime=?, size=?, indexed_at=?, status=?, fail_reason=?, body_sha=NULL WHERE id=?`,
			c.lang, sha, c.mtime, c.size, now, status, nullIf(reason), oldID)
		return oldID, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO files(path, lang, sha256, mtime, size, indexed_at, status, fail_reason) VALUES (?,?,?,?,?,?,?,?)`,
		c.rel, c.lang, sha, c.mtime, c.size, now, status, nullIf(reason))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func nullIf(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Values of symbols.source.
const (
	symSourceLSP     = "lsp"     // only in indexes made before extractors: symbols from a language server's documentSymbol
	symSourceAST     = "ast"     // alias symbols made with the edges; deleteLangEdges removes them on every rebuild
	symSourceExtract = "extract" // from the symbol/func records of an extractor
)

// writeFileSource replaces the rows of a file with its symbols, storing source as symbols.source.
func writeFileSource(ctx context.Context, st *store.Store, c candidate, sha string, oldID int64, hasVec bool, syms []flatSym, source string, text string, bodyMax int64) (fileStats, error) {
	var fs fileStats
	tx, err := st.DB().BeginTx(ctx, nil)
	if err != nil {
		return fs, err
	}
	defer tx.Rollback()
	fileID, err := upsertFile(ctx, tx, c, sha, oldID, hasVec, "ok", "")
	if err != nil {
		return fs, err
	}
	ids := make([]int64, len(syms))
	for i, s := range syms {
		var parent any
		if s.Parent >= 0 {
			parent = ids[s.Parent]
		}
		symKey := store.SymbolKey(s.Kind, s.Qualified, s.Signature, s.Doc, s.BodySHA)
		res, err := tx.ExecContext(ctx, `INSERT INTO symbols(file_id, name, qualified_name, kind, parent_id,
			start_line, start_col, end_line, end_col, sel_line, sel_col, signature, doc, body_sha256, source, summary_key)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,

			fileID, s.Name, s.Qualified, s.Kind, parent,
			s.Range.Start.Line, s.Range.Start.Character, s.Range.End.Line, s.Range.End.Character,
			s.SelectionRange.Start.Line, s.SelectionRange.Start.Character,
			nullIf(s.Signature), nullIf(s.Doc), s.BodySHA, source, symKey)
		if err != nil {
			return fs, err
		}
		ids[i], _ = res.LastInsertId()
		if _, err := tx.ExecContext(ctx, `INSERT INTO name_fts(rowid, name, qualified_name, path) VALUES (?,?,?,?)`,
			ids[i], s.Name, s.Qualified, c.rel); err != nil {
			return fs, err
		}
		fs.symbols++
		if chunkSkipKinds[s.Kind] {
			continue
		}
		text := SymbolChunk(s.Kind, s.Qualified, c.rel, s.Signature, s.Doc)
		key := store.ChunkKey("symbol", s.Kind, symKey, sha256Hex([]byte(text)), sha)
		if err := addChunk(ctx, tx, "symbol", ids[i], fileID, text, key); err != nil {
			return fs, err
		}
		fs.chunks++
	}
	fileText := FileChunk(c.rel, c.lang, syms)
	if err := addChunk(ctx, tx, "file", fileID, fileID, fileText, store.ChunkKey("file", "", "", sha256Hex([]byte(fileText)), sha)); err != nil {
		return fs, err
	}
	fs.chunks++
	if bodyMax > 0 && c.size <= bodyMax {
		if err := writeBody(ctx, tx, fileID, sha, text); err != nil {
			return fs, err
		}
	}
	return fs, tx.Commit()
}

func addChunk(ctx context.Context, tx *sql.Tx, targetKind string, targetID, fileID int64, text, summaryKey string) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO chunks(target_kind, target_id, file_id, text, text_sha256, summary_key) VALUES (?,?,?,?,?,?)`,
		targetKind, targetID, fileID, text, sha256Hex([]byte(text)), summaryKey)
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	_, err = tx.ExecContext(ctx, `INSERT INTO chunk_fts(rowid, text) VALUES (?,?)`, id, text)
	return err
}
