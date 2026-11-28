package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// lineRange is a run of lines in one side of a diff: Start is 1-based. Len 0
// means a pure insertion or deletion; Start is then the line before the gap
// (0 at the top of the file), as git prints it.
type lineRange struct{ Start, Len int }

// fileChange is one file of a `git diff -U0`.
type fileChange struct {
	Path    string // the path in the new state (the old path for a deleted file)
	OldPath string // the path in the old state; empty for an added file
	Status  string // modified, added, deleted or renamed
	Old     []lineRange
	New     []lineRange
}

func unquoteGitPath(s string) string {
	s = strings.TrimRight(s, "\t")
	if strings.HasPrefix(s, `"`) {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	return s
}

// stripPrefix removes the "a/" or "b/" that --src-prefix/--dst-prefix put on a
// path of a ---/+++ line.
func stripPrefix(p, prefix string) string {
	p = unquoteGitPath(p)
	return strings.TrimPrefix(p, prefix)
}

// parseHunkHeader reads "@@ -a[,b] +c[,d] @@".
func parseHunkHeader(line string) (old, nw lineRange, ok bool) {
	rest, found := strings.CutPrefix(line, "@@ -")
	if !found {
		return
	}
	end := strings.Index(rest, " @@")
	if end < 0 {
		return
	}
	oldPart, newPart, found := strings.Cut(rest[:end], " +")
	if !found {
		return
	}
	parse := func(s string) (lineRange, bool) {
		a, b, hasLen := strings.Cut(s, ",")
		start, err := strconv.Atoi(a)
		if err != nil {
			return lineRange{}, false
		}
		n := 1
		if hasLen {
			if n, err = strconv.Atoi(b); err != nil {
				return lineRange{}, false
			}
		}
		return lineRange{start, n}, true
	}
	o, ok1 := parse(oldPart)
	n, ok2 := parse(newPart)
	return o, n, ok1 && ok2
}

// parseGitDiff reads the output of `git diff -U0 --src-prefix=a/ --dst-prefix=b/
// --find-renames`. Files without hunks (a mode change, a pure rename, a binary
// file) are dropped, except a deleted file, which is kept even when empty.
func parseGitDiff(text string) []fileChange {
	var out []fileChange
	var cur *fileChange
	flush := func() {
		if cur == nil {
			return
		}
		if cur.Path == "" {
			cur.Path = cur.OldPath
		}
		if cur.Path != "" && (cur.Status == "deleted" || len(cur.Old)+len(cur.New) > 0) {
			out = append(out, *cur)
		}
		cur = nil
	}
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flush()
			cur = &fileChange{Status: "modified"}
		case cur == nil:
		case strings.HasPrefix(line, "new file mode"):
			cur.Status = "added"
		case strings.HasPrefix(line, "deleted file mode"):
			cur.Status = "deleted"
		case strings.HasPrefix(line, "rename from "):
			cur.Status = "renamed"
			cur.OldPath = unquoteGitPath(strings.TrimPrefix(line, "rename from "))
		case strings.HasPrefix(line, "rename to "):
			cur.Path = unquoteGitPath(strings.TrimPrefix(line, "rename to "))
		case strings.HasPrefix(line, "--- "):
			if p := strings.TrimPrefix(line, "--- "); unquoteGitPath(p) != "/dev/null" {
				cur.OldPath = stripPrefix(p, "a/")
			}
		case strings.HasPrefix(line, "+++ "):
			if p := strings.TrimPrefix(line, "+++ "); unquoteGitPath(p) != "/dev/null" {
				cur.Path = stripPrefix(p, "b/")
			}
		case strings.HasPrefix(line, "@@ "):
			o, n, ok := parseHunkHeader(line)
			if !ok {
				continue
			}
			cur.Old = append(cur.Old, o)
			cur.New = append(cur.New, n)
			// The body is exactly o.Len removed and n.Len added lines (plus
			// "\ No newline" markers); a removed line "-- x" must not be read as
			// a "--- " header.
			for left := o.Len + n.Len; left > 0 && i+1 < len(lines); i++ {
				if !strings.HasPrefix(lines[i+1], `\`) {
					left--
				}
			}
		}
	}
	flush()
	return out
}

var (
	errGitMissing = errors.New("git is not on PATH")
	errNotARepo   = errors.New("not a git repository")
)

// git runs git with an argument list (never a shell) in dir and returns stdout.
// GIT_OPTIONAL_LOCKS=0 keeps a read-only command from refreshing the index.
func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// gitChanges is the change of the working tree at root against ref (HEAD when
// ref is empty): committed, staged and unstaged work, paths relative to root.
// It returns the revision compared against.
func gitChanges(root, ref string) (changes []fileChange, base string, err error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, "", errGitMissing
	}
	if out, err := git(root, "rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(out) != "true" {
		return nil, "", errNotARepo
	}
	base = ref
	if ref == "" {
		base = "HEAD"
	}
	if strings.HasPrefix(base, "-") {
		return nil, "", fmt.Errorf("%q is not a git revision (a REF cannot start with '-')", base)
	}
	if _, err := git(root, "rev-parse", "--verify", "--quiet", base+"^{commit}"); err != nil {
		if ref == "" {
			return nil, "", errors.New("HEAD does not exist (the repository has no commits yet); name a REF with --diff REF")
		}
		return nil, "", fmt.Errorf("%q is not a git revision (--diff takes a REF, not a SYMBOL)", ref)
	}
	out, err := git(root, "-c", "core.quotepath=off", "diff", "-U0", "--no-color", "--no-ext-diff", "--no-textconv",
		"--find-renames", "--relative", "--src-prefix=a/", "--dst-prefix=b/", base, "--")
	if err != nil {
		return nil, "", err
	}
	return parseGitDiff(out), base, nil
}
