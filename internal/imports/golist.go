package imports

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/wamra/code-index/internal/lsp"
)

// GoPackages maps the import path of every package of the workspace to its
// directory (workspace-relative, "." for the root).
type GoPackages map[string]string

// ParseGoList reads the output of `go list -json ./...`: concatenated JSON
// objects. Fields it does not know are ignored; a package without a directory
// inside root is left out.
func ParseGoList(out []byte, root string) GoPackages {
	pk := GoPackages{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p struct {
			Dir        string
			ImportPath string
		}
		if err := dec.Decode(&p); err != nil {
			break
		}
		if p.ImportPath == "" || p.Dir == "" {
			continue
		}
		if r, ok := rel(root, p.Dir); ok {
			pk[p.ImportPath] = r
		}
	}
	return pk
}

// GoList runs `go list -json ./...` in root (no network, no build).
func GoList(ctx context.Context, env Env) (GoPackages, error) {
	env = env.WithDefaults()
	if _, err := env.Look("go"); err != nil {
		return nil, ErrToolMissing
	}
	out, err := env.run(ctx, env.Root, "go", "list", "-e", "-json", "./...")
	if err != nil {
		return nil, err
	}
	return ParseGoList(out, env.Root), nil
}

// ImportPathOfLink is the import path a gopls document link stands for: its target
// is https://pkg.go.dev/<path>, with an optional @version and #fragment.
func ImportPathOfLink(target string) (string, bool) {
	u, err := url.Parse(target)
	if err != nil || u.Host != "pkg.go.dev" {
		return "", false
	}
	p := strings.TrimPrefix(u.Path, "/")
	if i := strings.Index(p, "@"); i >= 0 {
		p = p[:i]
	}
	return p, p != ""
}

// Classify turns an import path into a Target: the directory of the workspace
// package, or the import path itself marked external.
func (g GoPackages) Classify(importPath string) (target string, external bool) {
	if d, ok := g[importPath]; ok {
		return d, false
	}
	return importPath, true
}

// GoImports builds the imports of one Go file from its document links. links are
// (line, target URL) pairs, line 1-based.
func (g GoPackages) GoImports(file string, links []Link) []Import {
	var out []Import
	for _, l := range links {
		p, ok := ImportPathOfLink(l.Target)
		if !ok {
			continue
		}
		t, ext := g.Classify(p)
		out = append(out, Import{File: file, Line: l.Line, Target: t, External: ext})
	}
	return out
}

// Link is a document link as a language server reports it: the line (1-based) it is
// on, the text it covers and its target.
type Link struct {
	Line   int
	Text   string
	Target string
}

// CImports builds the imports of one C or Objective-C file from its document
// links: a target file inside root is a workspace import; anything else (a system
// header) is external, named as it is spelled in the #include.
func CImports(root, file string, links []Link) []Import {
	var out []Import
	for _, l := range links {
		if !strings.HasPrefix(l.Target, "file:") {
			continue
		}
		u, err := url.Parse(l.Target)
		if err != nil {
			continue
		}
		fp, _ := lsp.URIToPath(l.Target) // drive paths on Windows: file:///C:/dir
		if r, ok := rel(root, fp); ok {
			out = append(out, Import{File: file, Line: l.Line, Target: r})
			continue
		}
		name := strings.Trim(strings.TrimSpace(l.Text), `<>"`)
		if name == "" {
			name = filepath.Base(u.Path)
		}
		out = append(out, Import{File: file, Line: l.Line, Target: name, External: true})
	}
	return out
}
