package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/indexer"
)

// importChecks is doctor's line for each language that has an import provider and files in
// the index: whether the tools it reads imports from are on PATH. A missing tool is a
// warning, never a failure: the language has no import edges until it is installed.
func importChecks(cfg config.Config, root string, used map[string]int, add func(level, name, format string, a ...any)) {
	for _, lang := range cfg.LanguageNames() {
		tools := indexer.ImportTools(lang)
		if tools == nil || used[lang] == 0 {
			continue
		}
		if !cfg.Index.ImportsOn() {
			add("ok", "imports "+lang, "off (index.imports is false)")
			continue
		}
		var missing []string
		for _, t := range tools {
			if _, err := lookPath(t); err != nil {
				missing = append(missing, t)
			}
		}
		switch {
		case len(missing) > 0:
			add("WARN", "imports "+lang, "%s not found on PATH: %s has no import edges (deps and graph --kinds imports see none)", strings.Join(missing, ", "), lang)
		case lang == "typescript" && !fileExists(filepath.Join(root, "tsconfig.json")):
			add("WARN", "imports "+lang, "no tsconfig.json at the workspace root: tsc has nothing to read, so %s has no import edges", lang)
		case (lang == "c" || lang == "objective-c") && !fileExists(filepath.Join(root, "compile_commands.json")) && !fileExists(filepath.Join(root, "build", "compile_commands.json")):
			add("WARN", "imports "+lang, "no compile_commands.json at the workspace root or in build/: clangd cannot resolve the includes, so %s has no import edges", lang)
		default:
			add("ok", "imports "+lang, "%s", strings.Join(tools, ", "))
		}
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }
