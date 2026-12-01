package indexer

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/ignore"
)

// candidate is a file that belongs to a configured language.
type candidate struct {
	rel   string // slash-separated, relative to the root
	abs   string
	lang  string
	size  int64
	mtime int64 // unix nanoseconds
}

// walkStats counts what the walk left out.
type walkStats struct {
	TooLarge int
	Binary   int
}

// patternSets builds the base ignore set (index.ignore: globs and "re:"
// regular expressions) and the include matcher (nil: no index.include). An
// invalid pattern is an error; Validate reports it at load time already.
func patternSets(cfg config.Config) (*ignore.Set, *ignore.Matcher, error) {
	ign, err := cfg.Index.IgnoreMatcher()
	if err != nil {
		return nil, nil, err
	}
	inc, err := cfg.Index.IncludeMatcher()
	if err != nil {
		return nil, nil, err
	}
	base := &ignore.Set{}
	base.Add(ign)
	return base, inc, nil
}

// walk lists the files under root that belong to a configured language,
// honoring .gitignore files (root and nested), the index.ignore patterns, the
// secret-file patterns (config.DefaultSecretIgnore) and, when set, index.include
// (a file must match one of its patterns; directories are always walked, and
// include never re-adds a file the other rules exclude).
// Symbolic links are not followed. .git and .index (the index itself) are
// always skipped, whatever the ignore files say.
func walk(root string, cfg config.Config) ([]candidate, walkStats, error) {
	var out []candidate
	var st walkStats
	base, include, err := patternSets(cfg)
	if err != nil {
		return nil, st, err
	}
	// Secret-file patterns are a separate set, never changed by a .gitignore
	// negation. Both the path and its lower-case form are tested.
	secrets := &ignore.Set{}
	secrets.Add(ignore.Parse("", []byte(strings.ToLower(strings.Join(cfg.Index.SecretPatterns(), "\n")))))
	isSecret := func(rel string, dir bool) bool {
		return secrets.Ignored(rel, dir) || secrets.Ignored(strings.ToLower(rel), dir)
	}

	var visit func(dirRel string, set *ignore.Set) error
	visit = func(dirRel string, set *ignore.Set) error {
		dirAbs := filepath.Join(root, filepath.FromSlash(dirRel))
		if data, err := os.ReadFile(filepath.Join(dirAbs, ".gitignore")); err == nil {
			set = set.Clone()
			set.Add(ignore.Parse(dirRel, data))
		}
		entries, err := os.ReadDir(dirAbs)
		if err != nil {
			return err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			name := e.Name()
			rel := name
			if dirRel != "" {
				rel = dirRel + "/" + name
			}
			if e.Type()&fs.ModeSymlink != 0 {
				continue
			}
			if e.IsDir() {
				if name == ".git" || name == ".index" || name == ".Wammy" || isSecret(rel, true) || set.Ignored(rel, true) {
					continue
				}
				if err := visit(rel, set); err != nil {
					return err
				}
				continue
			}
			if !e.Type().IsRegular() || isSecret(rel, false) || set.Ignored(rel, false) {
				continue
			}
			lang, ok := cfg.LanguageFor(path.Ext(name))
			if !ok || (include != nil && !include.MatchPath(rel)) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			if info.Size() > cfg.Index.MaxFileSize {
				st.TooLarge++
				continue
			}
			out = append(out, candidate{rel: rel, abs: filepath.Join(dirAbs, name), lang: lang, size: info.Size(), mtime: info.ModTime().UnixNano()})
		}
		return nil
	}
	if err := visit("", base); err != nil {
		return nil, st, err
	}
	return out, st, nil
}

// looksBinary reports a NUL byte in the first 8 KiB.
func looksBinary(b []byte) bool {
	if len(b) > 8192 {
		b = b[:8192]
	}
	return bytes.IndexByte(b, 0) >= 0
}

// DefaultCandidateBudget is the number of directory entries HasCandidate looks
// at before it gives up and answers "none found".
const DefaultCandidateBudget = 20000

// HasCandidate reports whether root holds at least one file that a run would
// index (a regular file of a configured language, not ignored, not too large).
// It walks with the same ignore rules as the indexer, in the same order, and
// stops at the first hit, so a repo with source near the top costs a few
// reads. A tree where more than budget entries (<= 0 means
// DefaultCandidateBudget) are looked at without a hit answers false: the
// decision stays cheap on a huge tree, and a manual `index` is still possible.
func HasCandidate(root string, cfg config.Config, budget int) bool {
	if budget <= 0 {
		budget = DefaultCandidateBudget
	}
	base, include, err := patternSets(cfg)
	if err != nil {
		return false
	}
	seen := 0
	var visit func(dirRel string, set *ignore.Set) bool
	visit = func(dirRel string, set *ignore.Set) bool {
		dirAbs := filepath.Join(root, filepath.FromSlash(dirRel))
		if data, err := os.ReadFile(filepath.Join(dirAbs, ".gitignore")); err == nil {
			set = set.Clone()
			set.Add(ignore.Parse(dirRel, data))
		}
		entries, err := os.ReadDir(dirAbs)
		if err != nil {
			return false
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if seen++; seen > budget {
				return false
			}
			name := e.Name()
			rel := name
			if dirRel != "" {
				rel = dirRel + "/" + name
			}
			if e.Type()&fs.ModeSymlink != 0 {
				continue
			}
			if e.IsDir() {
				if name == ".git" || name == ".index" || name == ".Wammy" || set.Ignored(rel, true) {
					continue
				}
				if visit(rel, set) {
					return true
				}
				if seen > budget {
					return false
				}
				continue
			}
			if !e.Type().IsRegular() || set.Ignored(rel, false) {
				continue
			}
			if _, ok := cfg.LanguageFor(path.Ext(name)); !ok || (include != nil && !include.MatchPath(rel)) {
				continue
			}
			if info, err := e.Info(); err == nil && info.Size() <= cfg.Index.MaxFileSize {
				return true
			}
		}
		return false
	}
	return visit("", base)
}
