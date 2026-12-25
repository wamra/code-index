package imports

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	tscVia   = regexp.MustCompile(`^\s+(?:Imported|Referenced) via (?:'([^']*)'|"([^"]*)") from file (?:'([^']*)'|"([^"]*)")`)
	tscError = regexp.MustCompile(`^(.+?)\((\d+),\d+\): error TS(?:2307|2792|7016): .*?(?:'([^']+)'|"([^"]+)")`)
	tscDiag  = regexp.MustCompile(`\(\d+,\d+\): (?:error|warning) TS\d+`)
)

// packageOf is the package a bare module specifier names: "@scope/name/sub" is
// "@scope/name", "lodash/fp" is "lodash", "node:fs" stays "node:fs".
func packageOf(spec string) string {
	if strings.HasPrefix(spec, "node:") {
		return spec
	}
	parts := strings.Split(spec, "/")
	if strings.HasPrefix(spec, "@") && len(parts) >= 2 {
		return parts[0] + "/" + parts[1]
	}
	return parts[0]
}

func bare(spec string) bool {
	return spec != "" && !strings.HasPrefix(spec, ".") && !strings.HasPrefix(spec, "/") && !filepath.IsAbs(spec)
}

// ParseTscExplain reads the output of `tsc --noEmit --explainFiles` run in root. A
// header line without indent names a file of the program; the indented lines under it
// say why it is there. "Imported via 'x' from file 'y'" is an import of the target by y.
// Imports by a file outside the workspace or inside node_modules are dropped; a target
// in node_modules (or reached by a bare specifier that is not a workspace file) is
// external and named by the package. "Cannot find module" errors are external imports
// with their line.
func ParseTscExplain(out []byte, root string) []Import {
	var res []Import
	target := ""
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			if m := tscError.FindStringSubmatch(line); m != nil {
				f, ok := rel(root, m[1])
				if !ok || hasSegment(f, "node_modules") {
					continue
				}
				n, _ := strconv.Atoi(m[2])
				spec := m[3] + m[4]
				if bare(spec) {
					res = append(res, Import{File: f, Line: n, Target: packageOf(spec), External: true})
				}
				continue
			}
			if tscDiag.MatchString(line) {
				continue // some other diagnostic: not a file of the program
			}
			target = line
			continue
		}
		m := tscVia.FindStringSubmatch(line)
		if m == nil || target == "" {
			continue
		}
		spec, from := m[1]+m[2], m[3]+m[4]
		importer, ok := rel(root, from)
		if !ok || hasSegment(importer, "node_modules") {
			continue
		}
		t, inside := rel(root, target)
		switch {
		case inside && !hasSegment(t, "node_modules"):
			res = append(res, Import{File: importer, Target: t})
		case bare(spec):
			res = append(res, Import{File: importer, Target: packageOf(spec), External: true})
		}
	}
	return dedupe(res)
}

// Tsc runs `tsc --noEmit --explainFiles` when the workspace root has a tsconfig.json.
// The error says why nothing was read.
func Tsc(ctx context.Context, env Env) ([]Import, error) {
	env = env.WithDefaults()
	bin, err := env.Look("tsc")
	if err != nil {
		return nil, ErrToolMissing
	}
	if _, err := os.Stat(filepath.Join(env.Root, "tsconfig.json")); err != nil {
		return nil, ErrNoProject{"no tsconfig.json at the workspace root"}
	}
	out, err := env.run(ctx, env.Root, bin, "--noEmit", "--explainFiles", "--pretty", "false")
	if err != nil {
		return nil, err
	}
	return ParseTscExplain(out, env.Root), nil
}

// ErrNoProject says the tool has nothing to read in this workspace (no config file).
type ErrNoProject struct{ Why string }

func (e ErrNoProject) Error() string { return e.Why }
