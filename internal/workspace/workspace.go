// Package workspace maps a directory to its repo root and index database.
//
// Every repo has its own index, by default at <root>/.index/code.db. The root is the
// nearest ancestor that contains .git (a directory, or a file in worktrees and
// submodules); outside a git repo it is the directory itself.
package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// DirName is the per-repo directory that holds the index.
const DirName = ".index"

// LegacyDirName is the directory releases up to v0.5.0 used. It is renamed to DirName
// once (cmd/code-index migrateDir); older files are still read until then.
const LegacyDirName = ".Wammy"

// DefaultDBName is the database file a repo has when nothing is configured.
// LegacyDBName is the name releases up to v0.5.0 used; an index under that name is
// renamed to the default once (cmd/code-index adoptDefaultDB).
const (
	DefaultDBName = "code.db"
	LegacyDBName  = "code.sqlite"
)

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
// has a .index/code.db (or the legacy code.sqlite) (so a non-git workspace works from its subdirectories).
func FindIndexed(dir string) string {
	r := Root(dir)
	if isGitRepo(r) {
		return r
	}
	for d := r; ; d = filepath.Dir(d) {
		for _, dn := range []string{DirName, LegacyDirName} {
			for _, n := range []string{DefaultDBName, LegacyDBName} {
				if _, err := os.Stat(filepath.Join(d, dn, n)); err == nil {
					return d
				}
			}
		}
		if filepath.Dir(d) == d {
			return r
		}
	}
}

// DBPath is the database for root: $CODE_INDEX_DB, else the configured paths.db,
// else <root>/.index/code.db.
//
// The configured value is one of two things. A bare name (see IsBareName:
// "myindex.sqlite", no path separator, no "~", no "{root}") names a file inside
// <root>/.index/. Any other value is a path: it may start with "~" (home) and
// contain "{root}", and a relative one is relative to root. A bare name that is
// not a usable file name (CheckDBName) yields the default path here; callers
// report it with ValidateDB first.
//
// $CODE_INDEX_DB is not read as a name: it is expanded like a path and used as
// given, so a relative one is relative to the working directory.
func DBPath(root, home, configured string, getenv func(string) string) string {
	if p := getenv("CODE_INDEX_DB"); p != "" {
		return expand(p, root, home)
	}
	// the old default, as `config init` wrote it before v0.6: it was never a choice
	if configured == "{root}/"+LegacyDirName+"/"+LegacyDBName {
		configured = ""
	}
	if configured == "" {
		return filepath.Join(root, DirName, DefaultDBName)
	}
	if IsBareName(configured) {
		if CheckDBName(configured) != nil {
			return filepath.Join(root, DirName, DefaultDBName)
		}
		return filepath.Join(root, DirName, configured)
	}
	p := expand(configured, root, home)
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	return p
}

// IsBareName reports whether a paths.db value is a name rather than a path: it
// is not empty, has no path separator ("/" or "\", whatever the platform), is
// not "~" and does not contain "{root}". Such a value names a file inside
// <root>/.index/.
func IsBareName(v string) bool {
	return v != "" && v != "~" && !strings.ContainsAny(v, `/\`) && !strings.Contains(v, "{root}")
}

// windowsReserved are the device names Windows refuses as file names (with or
// without an extension).
var windowsReserved = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true}

// CheckDBName reports why name cannot be the file name of a database: it is
// empty, "." or "..", contains a character that cannot be in a file name on
// Windows (control characters and < > : " | ? *), ends in a space or a dot, or
// is a Windows device name. The rule is the same on every platform so that a
// config file works on all of them.
func CheckDBName(name string) error {
	switch {
	case name == "":
		return errors.New("the name is empty")
	case name == "." || name == "..":
		return fmt.Errorf("%q is not a file name", name)
	case strings.HasSuffix(name, " ") || strings.HasSuffix(name, "."):
		return fmt.Errorf("%q ends in a space or a dot, which Windows does not allow in a file name", name)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"|?*/\`, r) {
			return fmt.Errorf("%q contains %q, which cannot be in a file name on Windows", name, r)
		}
	}
	base := strings.ToUpper(name)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	if windowsReserved[strings.TrimRight(base, " ")] {
		return fmt.Errorf("%q is a reserved device name on Windows", name)
	}
	return nil
}

// ValidateDB checks a paths.db value: a bare name must pass CheckDBName; a path
// (or an empty value, the default) is not checked here.
func ValidateDB(v string) error {
	if IsBareName(v) {
		if err := CheckDBName(v); err != nil {
			return fmt.Errorf("paths.db: %w; a value without a path separator names a file inside %s/", err, DirName)
		}
	}
	return nil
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

// InWorkspaceDir reports whether db lies under <root>/.index/, the directory
// `index` keeps out of git. A database elsewhere needs no exclusion.
func InWorkspaceDir(root, db string) bool {
	rel, err := filepath.Rel(filepath.Join(root, DirName), db)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// IsGitRepo reports whether root itself holds a .git (a directory, or a file in
// worktrees and submodules).
func IsGitRepo(root string) bool { return isGitRepo(root) }

func isGitRepo(root string) bool {
	_, err := os.Lstat(filepath.Join(root, ".git"))
	return err == nil
}

func gitOnPath() bool { _, err := exec.LookPath("git"); return err == nil }

// GitIgnored reports whether .index/ is ignored in the git repo at root.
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

// EnsureExcluded appends ".index/" to the repo's info/exclude when root is a
// git repo and the directory is not already ignored. Tracked files such as
// .gitignore are never touched. It returns the file written to ("" when
// nothing was needed or git is unavailable).
func EnsureExcluded(root string) (string, error) {
	ignored, known := GitIgnored(root)
	if !known || ignored {
		return "", nil
	}
	p, _ := gitExcludeFile(root)
	if p == "" {
		return "", nil
	}
	if err := appendLines(p, []string{DirName + "/"}); err != nil {
		return "", err
	}
	return p, nil
}

// stateFiles are the files that follow the database's directory: the run locks
// and the automatic-run state (auto.json.tmp is its atomic-write temporary).
var stateFiles = []string{"index.lock", "auto.lock", "auto.json", "auto.json.tmp", "embed.lock", "summarize.lock"}

// InRepo reports whether db lies inside root (and outside .index/, which
// EnsureExcluded covers as a whole): such a database would show up in
// git status.
func InRepo(root, db string) bool {
	rel, err := filepath.Rel(root, db)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) && !InWorkspaceDir(root, db)
}

// escapeGitPattern makes s a literal gitignore pattern.
func escapeGitPattern(s string) string {
	var b strings.Builder
	for i, r := range s {
		switch {
		case strings.ContainsRune(`*?[]\`, r), i == 0 && (r == '#' || r == '!'):
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	out := b.String()
	if strings.HasSuffix(out, " ") {
		out = out[:len(out)-1] + `\ `
	}
	return out
}

// DBExcludeEntries are the patterns (anchored at the repo root) that keep a
// database inside the repo, but outside .index/, out of git status: the file,
// its -wal and -shm, and the lock and state files that sit next to it. nil when
// the database is not in the repo or is under .index/.
func DBExcludeEntries(root, db string) []string {
	if !InRepo(root, db) {
		return nil
	}
	rel, _ := filepath.Rel(root, db)
	dir, name := filepath.Split(filepath.ToSlash(rel))
	var out []string
	for _, n := range append([]string{name, name + "-wal", name + "-shm"}, stateFiles...) {
		out = append(out, "/"+escapeGitPattern(dir+n))
	}
	return out
}

// EnsureDBExcluded appends the DBExcludeEntries that git does not already
// ignore to the repo's info/exclude (nothing else is written, .gitignore is
// never touched; running it again adds nothing). It returns the file written to
// and the entries added ("" and nil when nothing was needed or git is
// unavailable or root is not a git repo).
func EnsureDBExcluded(root, db string) (string, []string, error) {
	add, known := unignoredEntries(root, db)
	if !known || len(add) == 0 {
		return "", nil, nil
	}
	p, err := gitExcludeFile(root)
	if err != nil || p == "" {
		return "", nil, err
	}
	if err := appendLines(p, add); err != nil {
		return "", nil, err
	}
	return p, add, nil
}

// DBIgnored reports whether git already ignores the database and the files next
// to it (see DBExcludeEntries). known is false when the database is not in the
// repo, root is not a git repo, git is missing, or git failed.
func DBIgnored(root, db string) (ignored, known bool) {
	add, known := unignoredEntries(root, db)
	return known && len(add) == 0, known
}

// unignoredEntries are the DBExcludeEntries that git does not ignore yet.
func unignoredEntries(root, db string) (add []string, known bool) {
	entries := DBExcludeEntries(root, db)
	if len(entries) == 0 || !isGitRepo(root) || !gitOnPath() {
		return nil, false
	}
	for _, e := range entries {
		// "check-ignore" needs the plain path, not the pattern
		plain := strings.TrimPrefix(e, "/")
		plain = strings.NewReplacer(`\*`, "*", `\?`, "?", `\[`, "[", `\]`, "]", `\\`, `\`, `\#`, "#", `\!`, "!", `\ `, " ").Replace(plain)
		err := exec.Command("git", "-C", root, "check-ignore", "-q", "--", plain).Run()
		if err == nil {
			continue
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 1 {
			return nil, false // git failed: leave the repo alone
		}
		add = append(add, e)
	}
	return add, true
}

// gitExcludeFile is the repo's info/exclude (the real git dir, also for
// worktrees), or "" when git cannot say.
func gitExcludeFile(root string) (string, error) {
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
	return p, nil
}

// appendLines appends lines to the file at p, creating it and its directory.
func appendLines(p string, lines []string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	old, _ := os.ReadFile(p)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	text := strings.Join(lines, "\n") + "\n"
	if len(old) > 0 && old[len(old)-1] != '\n' {
		text = "\n" + text
	}
	_, err = f.WriteString(text)
	return err
}
