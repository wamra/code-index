package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/workspace"
)

const mapUsage = "map: usage: map [--limit N] [--resolution F] [--exact] [--json]   |   map --report [FILE] [--limit N] [--resolution F] [--exact]   (N >= 0, 0 = all; F > 0)"

// loadMapGraph reads the symbols and call pairs of the index. Aliases are left
// out; a symbol of a kind that is not code joins only when it is called or calls.
func loadMapGraph(ctx context.Context, st *store.Store, exact bool) ([]mapSym, []mapEdge, error) {
	db := st.DB()
	called := map[int64]bool{}
	exactClause := ""
	if exact {
		exactClause = ` AND provenance = 'exact'`
	}
	var edges []mapEdge
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT src_symbol_id, dst_symbol_id FROM edges
		WHERE kind='calls' AND src_symbol_id IS NOT NULL AND dst_symbol_id IS NOT NULL`+exactClause+` ORDER BY 1, 2`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var e mapEdge
		if err := rows.Scan(&e.Src, &e.Dst); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if e.Src != e.Dst {
			called[e.Src], called[e.Dst] = true, true
		}
		edges = append(edges, e)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	rows.Close()
	rows, err = db.QueryContext(ctx, `SELECT s.id, s.qualified_name, s.kind, f.path, s.start_line+1
		FROM symbols s JOIN files f ON f.id = s.file_id WHERE s.kind <> 'alias'`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var syms []mapSym
	for rows.Next() {
		var s mapSym
		if err := rows.Scan(&s.ID, &s.Qualified, &s.Kind, &s.Path, &s.Line); err != nil {
			return nil, nil, err
		}
		if callableKinds[s.Kind] || called[s.ID] {
			syms = append(syms, s)
		}
	}
	return syms, edges, rows.Err()
}

func cmdMap(args []string, out, errw io.Writer) int {
	fs := newFlags("map", errw)
	limit := fs.Int("limit", 10, "most communities, directory groups and hubs listed (0 = all)")
	resolution := fs.Float64("resolution", 1.0, "community granularity: larger gives more, smaller communities")
	asJSON := fs.Bool("json", false, "print JSON")
	exact := fs.Bool("exact", false, "build the map from edges with provenance exact only (default: every call edge)")
	var report optionalValue
	fs.Var(&report, "report", "write a Markdown report to FILE (default <root>/.index/MAP.md)")
	pos, err := parseInterspersed(fs, args)
	file := report.val
	switch {
	case err != nil, *limit < 0, !(*resolution > 0), len(pos) > 1, !report.set && len(pos) > 0,
		report.set && *asJSON, file != "" && len(pos) > 0:
		fmt.Fprintln(errw, mapUsage)
		return 2
	case len(pos) == 1:
		file = pos[0]
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "map: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	syms, edges, err := loadMapGraph(ctx, st, *exact)
	if err != nil {
		return fail(errw, "map: %v", err)
	}
	rep := buildMap(syms, edges, *resolution, *limit)
	rep.ExactOnly = *exact
	if len(edges) == 0 {
		fmt.Fprintln(errw, "map: the index has no call edges (run `code-index index` without --no-edges); symbols are grouped by directory only")
	}
	switch {
	case report.set:
		if file == "" {
			file = filepath.Join(root, workspace.DirName, "MAP.md")
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return fail(errw, "map: %v", err)
		}
		var b strings.Builder
		writeMapMarkdown(&b, rep)
		if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
			return fail(errw, "map: %v", err)
		}
		abs, err := filepath.Abs(file)
		if err != nil {
			abs = file
		}
		fmt.Fprintln(out, abs)
	case *asJSON:
		printJSON(out, rep)
	default:
		writeMapText(out, rep)
	}
	return 0
}

func (r mapReport) summary() string {
	edges := "edges of every provenance"
	if r.ExactOnly {
		edges = "exact edges only"
	}
	return fmt.Sprintf("%d symbols, %d with call edges, %d call pairs; %d communities, %d directory groups, %s (resolution %g, modularity %.2f)",
		r.Symbols, r.LinkedSymbols, r.Edges, r.ClusterTotal, r.DirectoryTotal, edges, r.Resolution, r.Modularity)
}

func writeMapText(w io.Writer, r mapReport) {
	fmt.Fprintf(w, "map: %s\n", r.summary())
	for _, c := range r.Communities {
		fmt.Fprintf(w, "\n%s  %s  [%d symbols, %d files]\n", c.ID, c.Label, c.Size, c.FileCount)
		var top []string
		for _, s := range c.Top {
			top = append(top, fmt.Sprintf("%s (%s)", s.Qualified, s.degreeText()))
		}
		fmt.Fprintf(w, "    top:   %s\n", strings.Join(top, "; "))
		fmt.Fprintf(w, "    files: %s\n", c.filesLine())
		if len(c.Links) > 0 {
			var ls []string
			for _, l := range c.Links {
				ls = append(ls, l.text())
			}
			fmt.Fprintf(w, "    links: %s\n", strings.Join(ls, "; "))
		}
	}
	if more := r.ClusterTotal - len(r.Communities); more > 0 {
		fmt.Fprintf(w, "\n... %d more communities (--limit)\n", more)
	}
	if len(r.DirectoryGroups) > 0 {
		fmt.Fprintln(w, "\nno call edges, grouped by directory:")
		for _, g := range r.DirectoryGroups {
			fmt.Fprintf(w, "%s  %s  [%d symbols, %d files]\n", g.ID, g.Label, g.Size, g.FileCount)
		}
		if more := r.DirectoryTotal - len(r.DirectoryGroups); more > 0 {
			fmt.Fprintf(w, "... %d more directory groups (--limit)\n", more)
		}
	}
	if len(r.Hubs) > 0 {
		fmt.Fprintln(w, "\nhubs (most connected symbols):")
		for _, h := range r.Hubs {
			fmt.Fprintf(w, "  %s  %s  %s:%d  %s  [%s]\n", h.Qualified, h.Kind, h.Path, h.Line, h.degreeText(), h.Community)
		}
	}
}

// mdCell makes text safe inside a Markdown table cell.
func mdCell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.ReplaceAll(s, "\n", " ")
}

func writeMapMarkdown(w io.Writer, r mapReport) {
	fmt.Fprintf(w, "# Subsystem map\n\n%s.\n\n", r.summary())
	fmt.Fprintln(w, "Communities come from the call graph (Louvain modularity clustering, no model involved). `in` counts distinct callers, `out` distinct callees.")
	if len(r.Hubs) > 0 {
		fmt.Fprintln(w, "\n## Hubs\n\n| symbol | kind | location | in | out | community |\n|---|---|---|---|---|---|")
		for _, h := range r.Hubs {
			fmt.Fprintf(w, "| `%s` | %s | `%s:%d` | %d | %d | %s |\n", mdCell(h.Qualified), h.Kind, mdCell(h.Path), h.Line, h.In, h.Out, h.Community)
		}
	}
	if len(r.Communities) > 0 {
		fmt.Fprintln(w, "\n## Communities")
	}
	for _, c := range r.Communities {
		fmt.Fprintf(w, "\n### %s %s\n\n%d symbols in %d files; main directory `%s`; central symbol `%s`.\n", c.ID, mdCell(c.Label), c.Size, c.FileCount, mdCell(dirLabel(c.Directory)), mdCell(c.Central))
		fmt.Fprintln(w, "\n| top symbols | kind | location | in | out |\n|---|---|---|---|---|")
		for _, s := range c.Top {
			fmt.Fprintf(w, "| `%s` | %s | `%s:%d` | %d | %d |\n", mdCell(s.Qualified), s.Kind, mdCell(s.Path), s.Line, s.In, s.Out)
		}
		fmt.Fprintf(w, "\nFiles: %s\n", c.filesLine())
		if len(c.Links) > 0 {
			fmt.Fprintln(w, "\nStrongest links:")
			for _, l := range c.Links {
				fmt.Fprintf(w, "- %s: calls out %d, called by %d\n", mdCell(l.To+" "+l.Label), l.Calls, l.CalledBy)
			}
		}
	}
	if more := r.ClusterTotal - len(r.Communities); more > 0 {
		fmt.Fprintf(w, "\n%d more communities not listed (`--limit`).\n", more)
	}
	if len(r.DirectoryGroups) > 0 {
		fmt.Fprintln(w, "\n## Symbols without call edges, by directory\n\n| group | directory | symbols | files |\n|---|---|---|---|")
		for _, g := range r.DirectoryGroups {
			fmt.Fprintf(w, "| %s | `%s` | %d | %d |\n", g.ID, mdCell(g.Label), g.Size, g.FileCount)
		}
		if more := r.DirectoryTotal - len(r.DirectoryGroups); more > 0 {
			fmt.Fprintf(w, "\n%d more directory groups not listed (`--limit`).\n", more)
		}
	}
}
