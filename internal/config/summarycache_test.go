package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSummaryCachePath(t *testing.T) {
	central := filepath.Join(t.TempDir(), "c", "config.json")
	home := t.TempDir()
	dir := filepath.Dir(central)
	for value, want := range map[string]string{
		"":             filepath.Join(dir, "cache.db"),
		"off":          "",
		"OFF":          "",
		"other.db":     filepath.Join(dir, "other.db"),
		"~/x/y.db":     filepath.Join(home, "x", "y.db"),
		home + "/a.db": filepath.Join(home, "a.db"),
	} {
		if got := SummaryCachePath(central, value, home); filepath.Clean(got) != filepath.Clean(want) && got != want {
			t.Errorf("%q: %q, want %q", value, got, want)
		}
	}
}

func TestOnlyTheCentralFileAndTheEnvironmentSetTheSummaryCache(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(root, ".index"), 0o755); err != nil {
		t.Fatal(err)
	}
	central := filepath.Join(dir, "config.json")
	write := func(path, s string) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	load := func(env string) (Config, string) {
		c, _, notes, err := LoadLayered(central, root, func(k string) string {
			if k == "CODE_INDEX_SUMMARY_CACHE" {
				return env
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		return c, strings.Join(notes, "\n")
	}
	// a repo's own file cannot set it, trusted or not; nor can a repos entry
	write(RepoPath(root), `{"summary_cache":"mine.db"}`)
	key := strings.ReplaceAll(root, `\`, `\\`)
	for _, trust := range []string{"false", "true"} {
		write(central, `{"summary_cache":"central.db","repos":{"`+key+`":{"trust_repo_config":`+trust+`,"summary_cache":"entry.db"}}}`)
		c, notes := load("")
		if c.SummaryCache != "central.db" || strings.Count(notes, "ignored summary_cache") != 2 {
			t.Errorf("trust %s: %q, notes %q", trust, c.SummaryCache, notes)
		}
	}
	if c, _ := load("off"); c.SummaryCache != "off" {
		t.Errorf("env: %q", c.SummaryCache)
	}
}
