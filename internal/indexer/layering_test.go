package indexer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wamra/code-index/internal/config"
)

// An untrusted repo file used to replace the central index.ignore (and the
// defaults), which widened what the walk returns. Now it can only add.
func TestWalkUntrustedRepoIgnoreCannotWiden(t *testing.T) {
	root := tree(t, map[string]string{
		"a.sh":              "a",
		"private/p.sh":      "central ignores private/",
		"node_modules/n.sh": "default ignore",
		"gen/g.sh":          "repo ignores gen",
	})
	central := filepath.Join(t.TempDir(), "central.json")
	if err := os.WriteFile(central, []byte(`{"index":{"ignore":["private/","node_modules"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, ".index"), 0o700)
	repo := `{"index":{"ignore":["gen","!private/","!node_modules"]}}`
	if err := os.WriteFile(config.RepoPath(root), []byte(repo), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, notes, err := config.LoadLayered(central, root, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) == 0 {
		t.Errorf("no note for the dropped negations")
	}
	cfg.Languages = map[string]config.Language{"sh": {Command: "x", Extensions: []string{".sh"}}}
	got, _, err := walk(root, cfg.Resolved())
	if err != nil {
		t.Fatal(err)
	}
	if want := "a.sh"; rels(got) != want {
		t.Errorf("walk = %s, want %s", rels(got), want)
	}
}
