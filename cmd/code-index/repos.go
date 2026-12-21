package main

// The repo registry: one file per indexed repo in repos.d beside the central
// config file, so that other tools can find every index on the machine. The
// layout is shared with specs-index and the dashboard.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

type repoEntry struct {
	Root      string `json:"root"`
	DB        string `json:"db"`
	IndexedAt string `json:"indexed_at"`
}

var repoFileRe = regexp.MustCompile(`^[0-9a-f]{16}\.json$`)

func registryDir() string { return filepath.Join(filepath.Dir(configPath()), "repos.d") }

// canonicalPath is p made absolute, with symlinks resolved when it exists.
func canonicalPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

// repoFileName is the registry file of the repo with the canonical root.
func repoFileName(root string) string {
	sum := sha256.Sum256([]byte(root))
	return hex.EncodeToString(sum[:])[:16] + ".json"
}

// registerRepo records that the repo at root has an index at db. A failure is a
// warning on errw and nothing else: it never changes the outcome of a run.
func registerRepo(root, db, label string, errw io.Writer) {
	if err := writeRepoEntry(root, db); err != nil {
		fmt.Fprintf(errw, "%s: note: could not record the repo in the registry: %v\n", label, err)
	}
}

func writeRepoEntry(root, db string) error {
	root = canonicalPath(root)
	if a, err := filepath.Abs(db); err == nil {
		db = a
	}
	b, err := json.Marshal(repoEntry{Root: root, DB: db, IndexedAt: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		return err
	}
	dir := registryDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // fails after the rename, which is fine
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, repoFileName(root)))
}

// registeredRepos lists the registry, sorted by root, without the entries whose
// database is gone and the files it cannot read. It writes nothing.
func registeredRepos() ([]repoEntry, error) {
	repos := []repoEntry{}
	dir := registryDir()
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return repos, nil
	}
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if !f.Type().IsRegular() || !repoFileRe.MatchString(f.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			continue
		}
		var e repoEntry
		if json.Unmarshal(b, &e) != nil || e.Root == "" || e.DB == "" {
			continue
		}
		if fi, err := os.Stat(e.DB); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		repos = append(repos, e)
	}
	sort.Slice(repos, func(i, j int) bool { return repos[i].Root < repos[j].Root })
	return repos, nil
}

func cmdRepos(args []string, out, errw io.Writer) int {
	fs := newFlags("repos", errw)
	asJSON := fs.Bool("json", false, "print JSON (schema repos/1)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(errw, "repos: usage: repos [--json]")
		return 2
	}
	repos, err := registeredRepos()
	if err != nil {
		return fail(errw, "repos: %v", err)
	}
	if *asJSON {
		b, err := json.Marshal(struct {
			Schema string      `json:"schema"`
			Repos  []repoEntry `json:"repos"`
		}{"repos/1", repos})
		if err != nil {
			return fail(errw, "repos: %v", err)
		}
		fmt.Fprintf(out, "%s\n", b)
		return 0
	}
	for _, r := range repos {
		fmt.Fprintf(out, "%s\t%s\t%s\n", r.Root, r.DB, r.IndexedAt)
	}
	return 0
}
