package indexer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wamra/code-index/internal/config"
)

func candCfg() config.Config {
	return config.Config{
		Languages: map[string]config.Language{"go": {Command: "gopls", Extensions: []string{".go"}}},
		Index:     config.Index{Ignore: []string{"node_modules"}, MaxFileSize: 100},
	}
}

func put(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHasCandidate(t *testing.T) {
	cfg := candCfg()
	root := t.TempDir()
	if HasCandidate(root, cfg, 0) {
		t.Error("an empty tree has a candidate")
	}
	put(t, root, "README.md", "x")
	put(t, root, "node_modules/a/b.go", "package b") // ignored by index.ignore
	put(t, root, "gen/x.go", "package x")            // ignored by .gitignore
	put(t, root, ".gitignore", "gen/\n")
	put(t, root, ".git/hooks/h.go", "package h")          // .git is never walked
	put(t, root, ".Wammy/x.go", "package w")              // neither is the index dir
	put(t, root, "big/big.go", string(make([]byte, 500))) // over max_file_size
	if HasCandidate(root, cfg, 0) {
		t.Error("only ignored, skipped and oversized files, yet a candidate was found")
	}
	put(t, root, "pkg/deep/ok.go", "package ok")
	if !HasCandidate(root, cfg, 0) {
		t.Error("a plain .go file was not found")
	}
}

func TestHasCandidateStopsAtTheBudget(t *testing.T) {
	cfg := candCfg()
	root := t.TempDir()
	for i := 0; i < 50; i++ {
		put(t, root, filepath.Join("a", "f"+string(rune('a'+i%26))+string(rune('a'+i/26))+".txt"), "x")
	}
	put(t, root, "z/late.go", "package late")
	if HasCandidate(root, cfg, 10) {
		t.Error("a hit beyond the budget must not be found")
	}
	if !HasCandidate(root, cfg, 1000) {
		t.Error("the same tree with a larger budget must find it")
	}
}
