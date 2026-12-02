package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/config"
)

func TestRepoIgnoreNote(t *testing.T) {
	root := t.TempDir()
	central := filepath.Join(t.TempDir(), "central.json")
	if err := os.WriteFile(central, []byte(`{"index":{"ignore":["private/"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	load := func() config.Config {
		c, _, _, err := config.LoadLayered(central, root, func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		return c.Resolved()
	}
	if n := repoIgnoreNote(load(), root); n != "" {
		t.Errorf("no repo file, no note: %q", n)
	}
	os.MkdirAll(filepath.Join(root, ".index"), 0o700)
	if err := os.WriteFile(config.RepoPath(root), []byte(`{"index":{"ignore":["gen"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := repoIgnoreNote(load(), root); !strings.Contains(n, "added to the central and default patterns") || !strings.Contains(n, "effective list has 2") {
		t.Errorf("note = %q", n)
	}
	// the repo file alone gives the effective list (no central list): no note
	central2 := filepath.Join(t.TempDir(), "c2.json")
	os.WriteFile(central2, []byte(`{"index":{"ignore":[]}}`), 0o644)
	c, _, _, _ := config.LoadLayered(central2, root, func(string) string { return "" })
	if n := repoIgnoreNote(c.Resolved(), root); n != "" {
		t.Errorf("same list, no note: %q", n)
	}
}
