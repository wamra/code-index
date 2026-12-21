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

// walk lists the files under root that belong to a configured language (and,
// when set, match index.include; directories are always walked, and include
// never re-adds a file the other rules exclude). See walkTree for what is
// skipped.
func walk(root string, cfg config.Config) ([]candidate, walkStats, error) {
	var out []candidate
	var st walkStats
	_, include, err := patternSets(cfg)
	if err != nil {
		return nil, st, err
	}
	_, err = walkTree(root, cfg, 0, func(rel, abs string, e fs.DirEntry) {
		ext := path.Ext(e.Name())
		lang, ok := cfg.LanguageFor(ext)
		if !ok && cfg.Index.TextFallbackOn() && config.IsSourceExtension(ext) {
			lang, ok = config.TextLang, true // no language covers it: plain text only (index.text_fallback)
		}
		if !ok || (include != nil && !include.MatchPath(rel)) {
			return
		}
		info, err := e.Info()
		if err != nil {
			return
		}
		if info.Size() > cfg.Index.MaxFileSize {
			st.TooLarge++
			return
		}
		out = append(out, candidate{rel: rel, abs: abs, lang: lang, size: info.Size(), mtime: info.ModTime().UnixNano()})
	})
	if err != nil {
		return nil, st, err
	}
	return out, st, nil
}

// ExtensionCounts counts, by lower-case extension, the files under root that a
// run would index if their language were configured: the same ignore, secret,
// include and size rules as walk. partial is true when more than budget
// directory entries (<= 0 means no limit) stopped the scan.
func ExtensionCounts(root string, cfg config.Config, budget int) (counts map[string]int, partial bool, err error) {
	_, include, err := patternSets(cfg)
	if err != nil {
		return nil, false, err
	}
	counts = map[string]int{}
	partial, err = walkTree(root, cfg, budget, func(rel, _ string, e fs.DirEntry) {
		ext := strings.ToLower(path.Ext(e.Name()))
		if ext == "" || (include != nil && !include.MatchPath(rel)) {
			return
		}
		if info, err := e.Info(); err == nil && info.Size() <= cfg.Index.MaxFileSize {
			counts[ext]++
		}
	})
	return counts, partial, err
}

// walkTree calls file for every regular file under root that is not ignored,
// honoring .gitignore files (root and nested), the index.ignore patterns and
// the secret-file patterns (config.DefaultSecretIgnore). Symbolic links are not
// followed. .git and .index (the index itself) are always skipped, whatever the
// ignore files say. It stops after budget entries (<= 0: no limit) and then
// reports partial.
func walkTree(root string, cfg config.Config, budget int, file func(rel, abs string, e fs.DirEntry)) (partial bool, err error) {
	base, _, err := patternSets(cfg)
	if err != nil {
		return false, err
	}
	// Secret-file patterns are a separate set, never changed by a .gitignore
	// negation. Both the path and its lower-case form are tested.
	secrets := &ignore.Set{}
	secrets.Add(ignore.Parse("", []byte(strings.ToLower(strings.Join(cfg.Index.SecretPatterns(), "\n")))))
	isSecret := func(rel string, dir bool) bool {
		return secrets.Ignored(rel, dir) || secrets.Ignored(strings.ToLower(rel), dir)
	}

	seen := 0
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
			if partial {
				return nil
			}
			if seen++; budget > 0 && seen > budget {
				partial = true
				return nil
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
				if name == ".git" || name == ".index" || name == ".Wammy" || isSecret(rel, true) || set.Ignored(rel, true) {
					continue
				}
				if err := visit(rel, set); err != nil {
					return err
				}
				continue
			}
			if !e.Type().IsRegular() || isMinified(name) || isSecret(rel, false) || set.Ignored(rel, false) {
				continue
			}
			file(rel, filepath.Join(dirAbs, name), e)
		}
		return nil
	}
	err = visit("", base)
	return partial, err
}

// isMinified reports a minified JavaScript bundle by its name (app.min.js,
// d3.v7.min.mjs; case-insensitive). Such a file is generated: one line of
// hundreds of kilobytes that, under a language server, yields thousands of
// symbols and most of a repo's call edges. It is never indexed, whatever
// index.ignore says, so a config that pins its own ignore list gets it too.
func isMinified(name string) bool {
	n := strings.ToLower(name)
	for _, ext := range []string{".js", ".mjs", ".cjs"} {
		if strings.HasSuffix(n, ".min"+ext) {
			return true
		}
	}
	return false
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
			if !e.Type().IsRegular() || isMinified(name) || set.Ignored(rel, false) {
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
