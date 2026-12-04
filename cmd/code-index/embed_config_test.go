package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigInitLeavesTheDefaultEmbedderInCharge(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("PATH", tmp)
	t.Setenv("CODE_INDEX_CONFIG", filepath.Join(tmp, "cfg", "config.json"))
	t.Setenv("CODE_INDEX_EMBED", "")
	t.Chdir(tmp)
	mustOK(t, "config", "init")
	body, _ := os.ReadFile(os.Getenv("CODE_INDEX_CONFIG"))
	for _, pinned := range []string{`"auto_embed"`, `"model": "embeddinggemma"`} {
		if strings.Contains(string(body), pinned) {
			t.Errorf("config init pins %s", pinned)
		}
	}
	if out := mustOK(t, "config"); !strings.Contains(out, `"_embed": "default: ollama embeddinggemma at http://localhost:11434`) || !strings.Contains(out, `"auto_embed": true`) {
		t.Errorf("effective config of a fresh init:\n%s", out)
	}
}
