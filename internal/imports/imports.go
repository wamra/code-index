// Package imports turns the output of the official toolchain commands (go list,
// tsc --explainFiles, pyright --dependencies, swiftc -emit-imported-modules) and
// the document links of a language server into the imports of a workspace.
// It contains no parser of source code: every function here reads text that a
// tool printed, and ignores the lines it does not know.
package imports

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Import is one import of a workspace file.
type Import struct {
	File     string // the importing file: workspace-relative, slash separated
	Line     int    // 1-based line of the import; 0 when the tool does not say
	Target   string // workspace import: relative path of the file (a directory for Go); external: the module or package name
	External bool   // the target is not part of the workspace
}

// Cmd runs a command in dir and returns what it printed on stdout. A command that
// exits non-zero but printed something returns the output with the error: pyright
// and tsc exit 1 when the code has diagnostics.
type Cmd func(ctx context.Context, dir, name string, args ...string) ([]byte, error)

// DefaultCmd runs the command with os/exec.
func DefaultCmd(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, name, args...)
	c.Dir = dir
	var out bytes.Buffer
	c.Stdout = &out
	err := c.Run()
	return out.Bytes(), err
}

// Env is what a provider needs besides the files: where the workspace is, how to run
// a command, how to find a tool on PATH and how long one command may take.
type Env struct {
	Root    string
	Cmd     Cmd
	Look    func(string) (string, error)
	Timeout time.Duration
}

// WithDefaults fills the zero fields.
func (e Env) WithDefaults() Env {
	if e.Cmd == nil {
		e.Cmd = DefaultCmd
	}
	if e.Look == nil {
		e.Look = exec.LookPath
	}
	if e.Timeout <= 0 {
		e.Timeout = DefaultTimeout
	}
	return e
}

// DefaultTimeout is the longest one provider command may run.
const DefaultTimeout = 60 * time.Second

// ErrToolMissing says the command a provider needs is not on PATH; the language
// has no import edges until it is installed.
var ErrToolMissing = errors.New("tool not found on PATH")

// run executes name with the env's timeout. An error with output is not an
// error for the caller (the tools exit 1 on diagnostics): ok says there is output to read.
func (e Env) run(ctx context.Context, dir, name string, args ...string) (out []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, e.Timeout)
	defer cancel()
	out, err = e.Cmd(ctx, dir, name, args...)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil && len(bytes.TrimSpace(out)) > 0 {
		err = nil
	}
	return out, err
}

// rel returns the workspace-relative slash path of p (absolute, or relative to root),
// or ok false when p is outside root.
func rel(root, p string) (string, bool) {
	p = filepath.FromSlash(p)
	if p != "" && os.IsPathSeparator(p[0]) && !filepath.IsAbs(p) {
		return "", false // rooted but without a drive (Windows): not inside any workspace
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	r, err := filepath.Rel(root, p)
	if err != nil {
		return "", false
	}
	r = filepath.ToSlash(r)
	if r == ".." || strings.HasPrefix(r, "../") {
		return "", false
	}
	return r, true
}

// hasSegment reports whether the slash path p has the segment seg.
func hasSegment(p, seg string) bool {
	for _, s := range strings.Split(p, "/") {
		if s == seg {
			return true
		}
	}
	return false
}

// dedupe drops repeated (file, target, line) imports, keeping the first of each in order.
func dedupe(in []Import) []Import {
	type key struct {
		f, t string
		l    int
	}
	seen := map[key]bool{}
	out := in[:0:0]
	for _, i := range in {
		k := key{i.File, i.Target, i.Line}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, i)
	}
	return out
}

// pathBase is path.Base for the stem of a file name.
func stem(p string) string {
	b := path.Base(p)
	return strings.TrimSuffix(b, path.Ext(b))
}
