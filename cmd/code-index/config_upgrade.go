package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/wamra/code-index/internal/config"
)

// maxDiffLine is the longest line a config diff shows whole: the "_comment" is
// one line of several kilobytes.
const maxDiffLine = 160

func shortenLongLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if len(l) > maxDiffLine {
			lines[i] = fmt.Sprintf("%s... [%d bytes]", l[:100], len(l))
		}
	}
	return strings.Join(lines, "\n")
}

// configUpgrade is `config upgrade`: when the central config file is the starter
// that an older `config init` wrote (it pins the built-in embedder off, see
// config.OldStarter) it shows the change as a unified diff and, with write,
// applies it: the old file is copied to a .bak next to it, then the new one
// replaces it atomically. It touches only the config file and files next to it.
func configUpgrade(path string, write bool, out, errw io.Writer) int {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		fmt.Fprintf(out, "nothing to upgrade: %s does not exist\n", path)
		return 0
	case err != nil:
		return fail(errw, "config upgrade: %v", err)
	case info.Mode()&fs.ModeSymlink != 0:
		return fail(errw, "config upgrade: %s is a symbolic link; refusing to rewrite it. Edit the file it points to by hand, or run the command on that path with CODE_INDEX_CONFIG", path)
	case !info.Mode().IsRegular():
		return fail(errw, "config upgrade: %s is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fail(errw, "config upgrade: %v", err)
	}
	if !json.Valid(data) {
		return fail(errw, "config upgrade: %s is not valid JSON; nothing was changed", path)
	}
	if !config.OldStarter(data) {
		fmt.Fprintf(out, "nothing to upgrade: %s was not written by an older `code-index config init` that pins embeddings off\n", path)
		return 0
	}
	upgraded, err := config.UpgradeStarter(data)
	if err != nil {
		return fail(errw, "config upgrade: %v", err)
	}
	fmt.Fprintf(out, "%s was written by an older `code-index config init` and pins embeddings off. The upgrade removes embed.enabled, provider, base_url, model, dims and api_key_env from the embed section and index.auto_embed, so the built-in local embedder is used while Ollama answers and has the model; every other key stays. Long lines are shortened below.\n\n", path)
	fmt.Fprint(out, unifiedDiff(path, path+" (upgraded)", shortenLongLines(string(data)), shortenLongLines(string(upgraded))))
	if !write {
		fmt.Fprintln(out, "\nnothing written; run `code-index config upgrade --write` to apply it (the old file is kept next to it as a .bak)")
		return 0
	}
	if info.Mode().Perm()&0o200 == 0 {
		return fail(errw, "config upgrade: %s is read-only; nothing was changed (make it writable first)", path)
	}
	if guardClaudeDir(path) {
		return fail(errw, "config upgrade: refusing to write under %s", filepath.Join(homeDir(), ".claude"))
	}
	bak, err := writeBackup(path, data, info.Mode().Perm())
	if err != nil {
		return fail(errw, "config upgrade: backup: %v; nothing was changed", err)
	}
	if err := replaceFile(path, upgraded, info.Mode().Perm()); err != nil {
		return fail(errw, "config upgrade: %v (the old file is unchanged; a copy is at %s)", err, bak)
	}
	fmt.Fprintf(out, "\nbacked up the old file to %s\nwrote %s\n", bak, path)
	return 0
}

// guardClaudeDir reports whether path is under ~/.claude, where code-index never writes.
func guardClaudeDir(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(homeDir(), ".claude"), abs)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// writeBackup copies data to path+".bak", or path+".bak.N" (N from 1) when that
// exists; an existing backup is never overwritten.
func writeBackup(path string, data []byte, perm fs.FileMode) (string, error) {
	for n := 0; n < 10000; n++ {
		name := path + ".bak"
		if n > 0 {
			name = fmt.Sprintf("%s.bak.%d", path, n)
		}
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, werr := f.Write(data)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(name)
			return "", werr
		}
		return name, nil
	}
	return "", errors.New("too many backups next to " + path)
}

// replaceFile writes data to a temporary file in the directory of path and renames it over path.
func replaceFile(path string, data []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(perm); err != nil && !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	return nil
}
