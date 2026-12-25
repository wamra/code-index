package indexer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/extract"
	"github.com/wamra/code-index/internal/imports"
	"github.com/wamra/code-index/internal/store"
)

// importsVersion is the version of the import extraction. A language whose
// meta["imports_lang:<lang>"] differs from it has its import edges computed once
// more, without indexing its files again. Raise it when the extraction changes.
const importsVersion = "1"

func importsMetaKey(lang string) string { return "imports_lang:" + lang }

// Import edges written by a provider have these values in the edges table: kind
// imports, source SourceTool, confidence exact, provenance exact (the tool said so),
// src NULL (the import belongs to the file), dst NULL, dst_name the target (a
// workspace-relative path, or the module or package name). ReasonExternal in the reason
// column marks a target outside the workspace; a workspace target has no reason.
// The imports of the bash and PowerShell extractors keep source ast and are never
// external: a target that is not a workspace file is not stored for them.
const (
	SourceTool     = "tool"
	ReasonExternal = "external"
)

// DefaultImportTimeout bounds one import provider (its commands and its language
// server together).
const DefaultImportTimeout = 120 * time.Second

// importProviders are the languages that have a provider, in run order.
var importProviders = []string{"go", "typescript", "python", "c", "objective-c", "swift"}

// ImportTools names the commands the provider of lang needs, for doctor and for the
// note of a run that cannot read the language's imports. nil when the language has
// no provider.
func ImportTools(lang string) []string {
	switch lang {
	case "go":
		return []string{"go", "gopls"}
	case "typescript":
		return []string{"tsc"}
	case "python":
		return []string{"pyright"}
	case "c", "objective-c":
		return []string{"clangd"}
	case "swift":
		return []string{"swiftc"}
	}
	return nil
}

// importStats is what the import stage counted.
type importStats struct {
	langs, edges, external int
}

// runImports is the import stage: after the symbols and edges of every language,
// each language with a provider whose files changed (or whose import edges were never
// computed, or were computed by another version) has its import edges rebuilt from
// the official tool of the language. changed holds the languages whose files or edges
// were rebuilt in this run. A missing tool or a failing command is a note, never an
// error, and leaves the language's marker unset so the next run tries again.
func runImports(ctx context.Context, st *store.Store, o Options, cfg config.Config, root string, changed map[string]bool, res *Result) error {
	if !cfg.Index.ImportsOn() {
		// switched off: no stale import rows stay behind, and switching on again fills them
		if _, err := st.DB().ExecContext(ctx, `DELETE FROM edges WHERE kind=? AND source=?`, EdgeImports, SourceTool); err != nil {
			return err
		}
		_, err := st.DB().ExecContext(ctx, `DELETE FROM meta WHERE key LIKE 'imports_lang:%'`)
		return err
	}
	if o.NoEdges {
		// the files of a changed language lost their import rows: the next run with edges rebuilds them
		for _, lang := range importProviders {
			if changed[lang] || o.Force {
				_ = st.SetMeta(ctx, importsMetaKey(lang), "")
			}
		}
		return nil
	}
	env := o.ImportEnv.WithDefaults()
	env.Root = root
	if o.ImportTimeout > 0 {
		env.Timeout = o.ImportTimeout
	}
	for _, lang := range importProviders {
		if ctx.Err() != nil {
			return nil
		}
		if _, ok := cfg.Languages[lang]; !ok || res.LangErrors[lang] != "" {
			continue
		}
		files, err := langFiles(ctx, st.DB(), lang)
		if err != nil {
			return err
		}
		if len(files) == 0 {
			continue
		}
		stored, err := st.Meta(ctx, importsMetaKey(lang))
		if err != nil {
			return err
		}
		if !o.Force && !changed[lang] && stored == importsVersion {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, DefaultImportTimeout)
		if o.ImportTimeout > 0 {
			cancel()
			pctx, cancel = context.WithTimeout(ctx, o.ImportTimeout)
		}
		found, perr := providerImports(pctx, o, cfg, env, lang, files)
		cancel()
		if perr != nil {
			// the changed files lost their rows: the language is computed again on the next run
			_ = st.SetMeta(context.WithoutCancel(ctx), importsMetaKey(lang), "")
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(perr, imports.ErrToolMissing) {
				res.Notes = append(res.Notes, fmt.Sprintf("%s: imports: %s not found on PATH; no import edges for %s", lang, strings.Join(missingTools(env, lang), ", "), lang))
			} else {
				res.Notes = append(res.Notes, fmt.Sprintf("%s: imports: %v; no import edges", lang, perr))
			}
			continue
		}
		n, ext, err := storeImports(ctx, st.DB(), lang, files, found)
		if err != nil {
			return err
		}
		res.ImportEdges += n
		res.ImportExternal += ext
		res.ImportLangs++
		o.logf("  %s: %d import edge(s), %d external", lang, n, ext)
		if err := st.SetMeta(ctx, importsMetaKey(lang), importsVersion); err != nil {
			return err
		}
	}
	return nil
}

// missingTools lists the commands of lang that are not on PATH.
func missingTools(env imports.Env, lang string) []string {
	var out []string
	for _, t := range ImportTools(lang) {
		if _, err := env.Look(t); err != nil {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		out = ImportTools(lang)
	}
	return out
}

// langFiles lists the indexed files of lang (workspace-relative paths, id by path).
func langFiles(ctx context.Context, db *sql.DB, lang string) (map[string]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, path FROM files WHERE lang=? AND status='ok' ORDER BY path`, lang)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return nil, err
		}
		out[p] = id
	}
	return out, rows.Err()
}

// providerImports runs the provider of lang over its files.
func providerImports(ctx context.Context, o Options, cfg config.Config, env imports.Env, lang string, files map[string]int64) ([]imports.Import, error) {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	switch lang {
	case "go":
		if _, err := env.Look("go"); err != nil {
			return nil, imports.ErrToolMissing
		}
		pk, err := imports.GoList(ctx, env)
		if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		if len(pk) == 0 {
			return nil, imports.ErrNoProject{Why: "go list found no package (no go.mod at the workspace root?)"}
		}
		return linkImports(ctx, o, cfg, env, lang, paths, func(file string, links []imports.Link) []imports.Import {
			return pk.GoImports(file, links)
		})
	case "c", "objective-c":
		if !compileCommands(env.Root) {
			return nil, imports.ErrNoProject{Why: "no compile_commands.json at the workspace root or in build/"}
		}
		return linkImports(ctx, o, cfg, env, lang, paths, func(file string, links []imports.Link) []imports.Import {
			return imports.CImports(env.Root, file, links)
		})
	case "typescript":
		return imports.Tsc(ctx, env)
	case "python":
		return imports.Pyright(ctx, env)
	case "swift":
		return imports.Swift(ctx, env, paths)
	}
	return nil, fmt.Errorf("no import provider for %s", lang)
}

func compileCommands(root string) bool {
	for _, d := range []string{".", "build"} {
		if _, err := os.Stat(filepath.Join(root, d, "compile_commands.json")); err == nil {
			return true
		}
	}
	return false
}

// linkImports asks the language server of lang for the document links of the files.
func linkImports(ctx context.Context, o Options, cfg config.Config, env imports.Env, lang string, paths []string,
	build func(file string, links []imports.Link) []imports.Import) ([]imports.Import, error) {
	var nes []config.NamedExtractor
	for _, ne := range cfg.ExtractorsFor(lang) {
		if ne.Type == config.ExtractorLSP {
			nes = append(nes, ne)
		}
	}
	if len(nes) == 0 {
		return nil, imports.ErrNoProject{Why: "no language server configured for " + lang}
	}
	exenv := extract.Env{Root: env.Root, OpenLSP: o.Open, Exec: o.Extract, EmptyRetryDelays: o.EmptyRetryDelays, Logf: o.logf}
	var out []imports.Import
	started := false
	var last error
	for _, ne := range nes {
		ex, err := extract.New(lang, ne.Name, ne.Extractor)
		if err != nil {
			last = err
			continue
		}
		sess, err := ex.Start(ctx, exenv)
		if err != nil {
			if errors.Is(err, extract.ErrExtractorUnavailable) {
				last = imports.ErrToolMissing
			} else {
				last = err
			}
			continue
		}
		ls, ok := sess.(extract.LinkSession)
		if !ok || !ls.HasLinks() {
			sess.Close()
			last = imports.ErrNoProject{Why: ne.Name + " does not advertise documentLink"}
			continue
		}
		started = true
		var mine []string
		for _, p := range paths {
			if len(ne.Extensions) == 0 || hasExtension(ne.Extensions, p) {
				mine = append(mine, filepath.Join(env.Root, filepath.FromSlash(p)))
			}
		}
		err = ls.DocumentLinks(ctx, mine, func(abs string, links []extract.DocLink) {
			rel, rerr := filepath.Rel(env.Root, abs)
			if rerr != nil {
				return
			}
			l := make([]imports.Link, len(links))
			for i, k := range links {
				l[i] = imports.Link{Line: k.Line, Text: k.Text, Target: k.Target}
			}
			out = append(out, build(filepath.ToSlash(rel), l)...)
		})
		sess.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil && len(out) == 0 {
			return nil, err
		}
		break
	}
	if !started {
		if last == nil {
			last = imports.ErrToolMissing
		}
		return nil, last
	}
	return out, nil
}

// storeImports replaces the import edges of the language's files that a provider
// wrote with found. An import of a file that is not an indexed file of the language is dropped.
func storeImports(ctx context.Context, db *sql.DB, lang string, files map[string]int64, found []imports.Import) (n, external int, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM edges WHERE kind=? AND source=? AND file_id IN (SELECT id FROM files WHERE lang=?)`, EdgeImports, SourceTool, lang); err != nil {
		return 0, 0, err
	}
	type key struct {
		file int64
		to   string
		line int
		ext  bool
	}
	seen := map[key]bool{}
	sort.SliceStable(found, func(i, j int) bool {
		a, b := found[i], found[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Target < b.Target
	})
	for _, im := range found {
		id, ok := files[im.File]
		if !ok || im.Target == "" {
			continue
		}
		line := max(im.Line-1, 0)
		k := key{id, im.Target, line, im.External}
		if seen[k] {
			continue
		}
		seen[k] = true
		var reason any
		if im.External {
			reason = ReasonExternal
			external++
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO edges(src_symbol_id, dst_symbol_id, dst_name, kind, file_id, line, col, source, confidence, reason, provenance)
			VALUES (NULL, NULL, ?, ?, ?, ?, 0, ?, ?, ?, ?)`, im.Target, EdgeImports, id, line, SourceTool, ConfExact, reason, store.ProvExact); err != nil {
			return 0, 0, err
		}
		n++
	}
	return n, external, tx.Commit()
}
