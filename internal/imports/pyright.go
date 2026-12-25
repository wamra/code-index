package imports

import (
	"context"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/wamra/code-index/internal/lsp"
)

var pyUnresolved = regexp.MustCompile(`^\s+(.+?):(\d+):\d+ - (?:warning|error): Import "([^"]+)" could not be resolved`)

// pyExternal names the third-party module a file outside the workspace belongs to:
// the directory under site-packages, or the module of a bundled third-party stub.
// Standard-library stubs are not a dependency worth listing: ok is false for them.
func pyExternal(p string) (string, bool) {
	p = filepath.ToSlash(p)
	if i := strings.Index(p, "/site-packages/"); i >= 0 {
		return firstSegment(p[i+len("/site-packages/"):])
	}
	if i := strings.Index(p, "/typeshed-fallback/stubs/"); i >= 0 {
		parts := strings.Split(p[i+len("/typeshed-fallback/stubs/"):], "/")
		if len(parts) >= 3 { // dist/module/...
			return strings.TrimSuffix(parts[1], ".pyi"), true
		}
		if len(parts) == 2 {
			return stem(parts[1]), true
		}
	}
	return "", false
}

func firstSegment(p string) (string, bool) {
	s := strings.Split(p, "/")[0]
	s = strings.TrimSuffix(strings.TrimSuffix(s, ".py"), ".pyi")
	s = strings.TrimSuffix(s, "-stubs")
	return s, s != "" && s != "__pycache__"
}

// ParsePyright reads the output of `pyright --dependencies --verbose .` run in root.
// Each section is a file (relative to root, or outside it), then " Imports N files"
// and one file:// URI per imported file. A target inside the workspace is a workspace
// import; a file in site-packages or a bundled third-party stub is an external import
// named by its module; standard-library stubs are left out. The warnings and errors
// "Import "x" could not be resolved" are external imports with their line.
func ParsePyright(out []byte, root string) []Import {
	var res []Import
	header, mode := "", ""
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "":
			continue
		case line[0] != ' ':
			header, mode = line, ""
		case strings.HasPrefix(line, " Imports"):
			mode = "imports"
		case strings.HasPrefix(line, " Imported by"):
			mode = "by"
		case mode == "imports" && strings.HasPrefix(strings.TrimSpace(line), "file://"):
			importer, ok := rel(root, header)
			if !ok || hasSegment(importer, ".venv") || hasSegment(importer, "site-packages") || hasSegment(importer, "node_modules") {
				continue
			}
			u, err := url.Parse(strings.TrimSpace(line))
			if err != nil {
				continue
			}
			fp, _ := lsp.URIToPath(strings.TrimSpace(line))
			if t, in := rel(root, fp); in {
				if t != importer && !hasSegment(t, ".venv") && !hasSegment(t, "site-packages") {
					res = append(res, Import{File: importer, Target: t})
					continue
				}
				if hasSegment(t, ".venv") || hasSegment(t, "site-packages") {
					if n, ok := pyExternal(u.Path); ok {
						res = append(res, Import{File: importer, Target: n, External: true})
					}
				}
				continue
			}
			if n, ok := pyExternal(u.Path); ok {
				res = append(res, Import{File: importer, Target: n, External: true})
			}
		default:
			if m := pyUnresolved.FindStringSubmatch(line); m != nil {
				f, ok := rel(root, m[1])
				name := m[3]
				if !ok || strings.HasPrefix(name, ".") || hasSegment(f, ".venv") {
					continue
				}
				n, _ := strconv.Atoi(m[2])
				res = append(res, Import{File: f, Line: n, Target: strings.SplitN(name, ".", 2)[0], External: true})
			}
		}
	}
	return dedupeExternalLines(res)
}

// dedupeExternalLines drops the repeated imports of one file and target; an external
// import found twice (resolved by a stub and reported as missing source) keeps its
// line when one of the two had it.
func dedupeExternalLines(in []Import) []Import {
	type key struct {
		f, t string
		ext  bool
	}
	idx := map[key]int{}
	var out []Import
	for _, i := range in {
		k := key{i.File, i.Target, i.External}
		if j, ok := idx[k]; ok {
			if out[j].Line == 0 {
				out[j].Line = i.Line
			}
			continue
		}
		idx[k] = len(out)
		out = append(out, i)
	}
	return out
}

// Pyright runs `pyright --dependencies --verbose .` in root.
func Pyright(ctx context.Context, env Env) ([]Import, error) {
	env = env.WithDefaults()
	bin, err := env.Look("pyright")
	if err != nil {
		return nil, ErrToolMissing
	}
	out, err := env.run(ctx, env.Root, bin, "--dependencies", "--verbose", ".")
	if err != nil {
		return nil, err
	}
	return ParsePyright(out, env.Root), nil
}
