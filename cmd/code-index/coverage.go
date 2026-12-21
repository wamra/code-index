package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/indexer"
)

// coverageBudget bounds the directory entries one coverage scan looks at.
const coverageBudget = 200000

// uncovered counts, by extension, the source files of root that no configured
// extractor is given, under the same ignore rules as indexing.
func uncovered(cfg config.Config, root string) (map[string]int, bool, error) {
	counts, partial, err := indexer.ExtensionCounts(root, cfg, coverageBudget)
	if err != nil {
		return nil, false, err
	}
	out := map[string]int{}
	for ext, n := range counts {
		if _, ok := cfg.LanguageFor(ext); !ok && config.IsSourceExtension(ext) {
			out[ext] = n
		}
	}
	return out, partial, nil
}

// extensionList is ".js (3), .py (1)" for the extensions of exts found in counts.
func extensionList(counts map[string]int, exts []string) string {
	var parts []string
	for _, e := range exts {
		if n := counts[e]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s (%d)", e, n))
		}
	}
	return strings.Join(parts, ", ")
}

// coverageChecks is doctor's warning about source files nothing reads, and about
// the servers on this machine that would read some of them.
func coverageChecks(cfg config.Config, root string, add func(level, name, format string, a ...any)) {
	counts, partial, err := uncovered(cfg, root)
	if err != nil {
		add("WARN", "uncovered", "the files of %s could not be scanned: %v", root, err)
		return
	}
	note := ""
	if partial {
		note = fmt.Sprintf(" (partial: the scan stopped after %d directory entries)", coverageBudget)
	}
	if len(counts) == 0 {
		return
	}
	add("WARN", "uncovered", "no configured language covers these files, so they have no symbols or call edges (%s): %s%s", fallbackNote(cfg), extensionList(counts, sortedKeys(counts)), note)
	found, _ := config.Discover(homeDir(), lookPath)
	for _, name := range sortedKeys(found) {
		l := found[name]
		list := extensionList(counts, l.Extensions)
		if list == "" {
			continue
		}
		command := l.Command
		if command == "" {
			command = string(l.Extractor)
		}
		snippet, _ := json.Marshal(map[string]config.Language{name: l})
		add("WARN", "server "+name, "%s is on PATH and the repo has %s, but language %s is not configured for them; add this under \"languages\" in %s: %s (a file that has a \"languages\" key is never extended by discovery; `code-index config init --force` rewrites the whole file with what is discovered now)", command, list, name, configPath(), snippet)
	}
}

// fallbackNote says what happens to uncovered files.
func fallbackNote(cfg config.Config) string {
	if cfg.Index.TextFallbackOn() {
		return "indexed as plain text only: index.text_fallback"
	}
	return "not indexed at all: index.text_fallback is false"
}
