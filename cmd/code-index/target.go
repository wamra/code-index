package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarize"
)

// target is what a TARGET argument names: a file, a directory of the index, or
// one symbol.
type target struct {
	kind   string // "file", "dir" or "symbol"
	path   string // file: its index path
	fileID int64
	prefix string // dir: path prefix without a trailing slash
	sym    symRow // symbol
	label  string
}

// relPath turns an argument into an index path: relative to the workspace
// root, '/' separators, no "./" and no trailing slash.
func relPath(root, arg string) string {
	p := arg
	if filepath.IsAbs(arg) {
		if rel, err := filepath.Rel(root, arg); err == nil {
			p = rel
		}
	}
	p = filepath.ToSlash(p)
	for strings.HasPrefix(p, "./") {
		p = p[2:]
	}
	return strings.TrimRight(p, "/")
}

// resolveTarget finds what arg names, in this order: a file of the index
// (exact path, else a path ending in arg when that is unambiguous), a directory
// that holds indexed files, then a symbol (path:line, qualified name or name,
// as `show` reads them). An ambiguous symbol is an error listing the candidates.
func resolveTarget(ctx context.Context, st *store.Store, root, arg string) (target, error) {
	db := st.DB()
	p := relPath(root, arg)
	if p == "" || p == "." {
		return target{kind: "dir", label: "the whole index"}, nil
	}
	var ids []int64
	var paths []string
	for _, q := range []string{
		`SELECT id, path FROM files WHERE path = ?1`,
		`SELECT id, path FROM files WHERE path LIKE '%/' || ?1 ESCAPE '\' ORDER BY path`,
	} {
		a := p
		if strings.Contains(q, "LIKE") {
			a = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(p)
		}
		rows, err := db.QueryContext(ctx, q, a)
		if err != nil {
			return target{}, err
		}
		for rows.Next() {
			var id int64
			var path string
			if err := rows.Scan(&id, &path); err != nil {
				rows.Close()
				return target{}, err
			}
			ids, paths = append(ids, id), append(paths, path)
		}
		rows.Close()
		if len(ids) > 0 {
			break
		}
	}
	switch {
	case len(ids) == 1:
		return target{kind: "file", fileID: ids[0], path: paths[0], label: "file " + paths[0]}, nil
	case len(ids) > 1:
		return target{}, &ambiguousError{arg: arg, what: "files", lines: paths}
	}
	var n int
	like := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(p) + "/%"
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM files WHERE path LIKE ? ESCAPE '\' LIMIT 1`, like).Scan(&n); err != nil {
		return target{}, err
	}
	if n > 0 {
		return target{kind: "dir", prefix: p, label: "directory " + p}, nil
	}
	syms, err := resolveSymbol(ctx, st, root, arg)
	if err != nil {
		return target{}, err
	}
	switch {
	case len(syms) == 1:
		return target{kind: "symbol", sym: syms[0], label: fmt.Sprintf("%s %s", syms[0].Kind, syms[0].Qualified)}, nil
	case len(syms) > 1:
		var lines []string
		for _, g := range syms {
			lines = append(lines, fmt.Sprintf("%s %s  %s:%d", g.Kind, g.Qualified, g.Path, g.StartLine))
		}
		return target{}, &ambiguousError{arg: arg, what: "symbols", lines: lines}
	}
	return target{}, fmt.Errorf("no file, directory or symbol matches %q", arg)
}

// ambiguousError is a TARGET that names several things.
type ambiguousError struct {
	arg, what string
	lines     []string
}

func (e *ambiguousError) Error() string {
	return fmt.Sprintf("%q is ambiguous (%d %s); pick one by qualified name, path:line or a longer path", e.arg, len(e.lines), e.what)
}

func (e *ambiguousError) print(w io.Writer) {
	for _, l := range e.lines {
		fmt.Fprintf(w, "  %s\n", l)
	}
}

// scope is the summarize scope of a target.
func (t target) scope() summarize.Scope {
	switch t.kind {
	case "file":
		return summarize.Scope{FileID: t.fileID}
	case "dir":
		return summarize.Scope{PathPrefix: t.prefix}
	case "symbol":
		return summarize.Scope{SymbolID: t.sym.ID}
	}
	return summarize.Scope{}
}
