// Package workspace maps a directory to its repo root and index database.
//
// Every repo has its own index at <root>/.Wammy/code.sqlite. The root is the
// nearest ancestor that contains .git (a directory, or a file in worktrees and
// submodules); outside a git repo it is the directory itself.
package workspace

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// DirName is the per-repo directory that holds the index.
const DirName = ".Wammy"

// Root returns the repo root for dir (symlinks resolved).
func Root(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	for d := abs; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return abs
		}
	}
}

// FindIndexed is Root for commands that read an existing index: in a git repo
// it is the same, outside one it is the nearest ancestor of dir that already
// has a .Wammy/code.sqlite (so a non-git workspace works from its subdirectories).
func FindIndexed(dir string) string {
	r := Root(dir)
	if isGitRepo(r) {
		return r
	}
	for d := r; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, DirName, "code.sqlite")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return r
		}
	}
}

// DBPath is the database for root: $CODE_INDEX_DB, else the configured paths.db,
// else <root>/.Wammy/code.sqlite. Either value may start with "~" (home) and
// contain "{root}". A configured relative path is relative to root; the
// environment value is used as given, so a relative one is relative to the
// working directory.
func DBPath(root, home, configured string, getenv func(string) string) string {
	if p := getenv("CODE_INDEX_DB"); p != "" {
		return expand(p, root, home)
	}
	if configured == "" {
		return filepath.Join(root, DirName, "code.sqlite")
	}
	p := expand(configured, root, home)
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	return p
}

// expand replaces a leading "~" with home and every "{root}" with root. A value
// with neither is returned as written.
func expand(p, root, home string) string {
	switch {
	case p == "~":
		return home
	case strings.HasPrefix(p, "~/"), strings.HasPrefix(p, `~\`):
		p = filepath.Join(home, p[2:])
	}
	if strings.Contains(p, "{root}") {
		p = filepath.Clean(strings.ReplaceAll(p, "{root}", root))
	}
	return p
}

// InWorkspaceDir reports whether db lies under <root>/.Wammy/, the directory
// `index` keeps out of git. A database elsewhere needs no exclusion.
func InWorkspaceDir(root, db string) bool {
	rel, err := filepath.Rel(filepath.Join(root, DirName), db)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func isGitRepo(root string) bool {
	_, err := os.Lstat(filepath.Join(root, ".git"))
	return err == nil
}

func gitOnPath() bool { _, err := exec.LookPath("git"); return err == nil }

// GitIgnored reports whether .Wammy/ is ignored in the git repo at root.
// known is false when root is not a git repo, git is missing, or git failed.
func GitIgnored(root string) (ignored, known bool) {
	if !isGitRepo(root) || !gitOnPath() {
		return false, false
	}
	err := exec.Command("git", "-C", root, "check-ignore", "-q", DirName+"/").Run()
	if err == nil {
		return true, true
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, true
	}
	return false, false
}

// EnsureExcluded appends ".Wammy/" to the repo's info/exclude when root is a
// git repo and the directory is not already ignored. Tracked files such as
// .gitignore are never touched. It returns the file written to ("" when
// nothing was needed or git is unavailable).
func EnsureExcluded(root string) (string, error) {
	ignored, known := GitIgnored(root)
	if !known || ignored {
		return "", nil
	}
	out, err := exec.Command("git", "-C", root, "rev-parse", "--git-path", "info/exclude").Output()
	if err != nil {
		return "", nil
	}
	p := strings.TrimSpace(string(bytes.TrimSpace(out)))
	if p == "" {
		return "", nil
	}
	p = filepath.FromSlash(p) // git prints forward slashes, also on Windows
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	old, _ := os.ReadFile(p)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()
	line := DirName + "/\n"
	if len(old) > 0 && old[len(old)-1] != '\n' {
		line = "\n" + line
	}
	if _, err := f.WriteString(line); err != nil {
		return "", err
	}
	return p, nil
}
