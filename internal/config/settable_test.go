package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func readJSON(t *testing.T, p string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v\n%s", p, err, b)
	}
	return m
}

func TestParsePairs(t *testing.T) {
	if _, err := ParsePairs([]string{"paths.db=/x"}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("paths.db: %v", err)
	}
	for _, k := range []string{"embed.base_url", "embed.api_key_env", "embed.provider", "summarize.base_url", "trust_repo_config", "index.secret_ignore", "embed.region", "embed.profile"} {
		if _, err := ParsePairs([]string{k + "=x"}); !errors.Is(err, ErrUnknownKey) {
			t.Errorf("%s must not be settable: %v", k, err)
		}
	}
	for _, a := range []string{"embed.enabled=maybe", "search.default_k=0", "search.default_k=ten", "index.auto=always", "index.ignore=[1]"} {
		if _, err := ParsePairs([]string{a}); !errors.Is(err, ErrBadValue) {
			t.Errorf("%s: %v", a, err)
		}
	}
	if _, err := ParsePairs([]string{"embed.enabled"}); err == nil {
		t.Error("KEY without = accepted")
	}
	if _, err := ParsePairs(nil); err == nil {
		t.Error("no pairs accepted")
	}
	got, err := ParsePairs([]string{"embed.enabled=off", "search.default_k=", "index.ignore=a, b"})
	if err != nil || len(got) != 3 {
		t.Fatalf("%v %v", got, err)
	}
}

// Every settable key is a real field of the config file: setting a sample value
// loads (the file reader rejects unknown fields) and reads back through Current.
func TestEverySettableKeyExistsAndReadsBack(t *testing.T) {
	peer, _ := filepath.Abs(filepath.Join(string(filepath.Separator), "tmp", "peer-one"))
	samples := map[string]struct {
		text string
		want any
	}{
		"embed.enabled":          {"false", false},
		"embed.summaries":        {"false", false},
		"embed.model":            {"mymodel", "mymodel"},
		"summarize.enabled":      {"true", true},
		"summarize.model":        {"sum-model", "sum-model"},
		"search.default_k":       {"7", 7},
		"search.rrf_k":           {"42", 42},
		"search.include_peers":   {"true", true},
		"search.rank_centrality": {"true", true},
		"index.auto":             {"session", "session"},
		"index.auto_debounce_ms": {"500", 500},
		"index.auto_embed":       {"true", true},
		"index.auto_summarize":   {"true", true},
		"index.auto_deadline_s":  {"30", 30},
		"index.auto_model_s":     {"90", 90},
		"warmup.mode":            {"on", "on"},
		"warmup.timeout_s":       {"300", 300},
		"index.text_fallback":    {"false", false},
		"index.usages":           {"false", false},
		"index.imports":          {"false", false},
		"index.ignore":           {"gen, re:^third_party/", []string{"gen", "re:^third_party/"}},
		"index.include":          {"src/**", []string{"src/**"}},
		"paths.peers":            {peer, []string{peer}},
	}
	for _, s := range Settable {
		smp, ok := samples[s.Key]
		if !ok {
			t.Errorf("no sample for %s", s.Key)
			continue
		}
		dir := t.TempDir()
		p := filepath.Join(dir, "config.json")
		root := filepath.Join(dir, "repo")
		if _, err := ApplyPairs(p, root, true, []Pair{{s.Key, smp.text}}); err != nil {
			t.Errorf("%s: %v", s.Key, err)
			continue
		}
		c, _, _, err := LoadLayered(p, root, func(string) string { return "" })
		if err != nil {
			t.Errorf("%s: %v", s.Key, err)
			continue
		}
		if got := s.Current(c.Resolved()); !reflect.DeepEqual(got, smp.want) {
			t.Errorf("%s reads back %#v, want %#v", s.Key, got, smp.want)
		}
		if s.Default() == nil || s.Help == "" || s.Type == "" {
			t.Errorf("%s lacks default, help or type", s.Key)
		}
	}
	if len(samples) != len(Settable) {
		t.Errorf("samples for %d keys, %d settable", len(samples), len(Settable))
	}
}

func TestApplyPairsWritesRepoEntryAndKeepsBackup(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	root := filepath.Join(dir, "repo")
	os.MkdirAll(root, 0o755)
	orig := `{"search": {"default_k": 5}, "index": {"ignore": ["dist"]}}`
	os.WriteFile(p, []byte(orig), 0o640)

	res, err := ApplyPairs(p, root, false, []Pair{{"index.auto", "off"}, {"search.rrf_k", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Backup != p+".bak" || res.Scope != "repo" || res.Entry != root {
		t.Fatalf("result %+v", res)
	}
	if b, _ := os.ReadFile(p + ".bak"); string(b) != orig {
		t.Errorf("backup is %q", b)
	}
	m := readJSON(t, p)
	entry := m["repos"].(map[string]any)[root].(map[string]any)
	if entry["index"].(map[string]any)["auto"] != "off" || entry["search"].(map[string]any)["rrf_k"] != float64(30) {
		t.Errorf("entry %v", entry)
	}
	if m["search"].(map[string]any)["default_k"] != float64(5) {
		t.Errorf("top level changed: %v", m)
	}
	c, _, _, err := LoadLayered(p, root, func(string) string { return "" })
	if err != nil || c.Resolved().Index.Auto != "off" || c.Resolved().Search.RRFK != 30 || c.Resolved().Search.DefaultK != 5 {
		t.Fatalf("effective: %+v %v", c.Resolved().Search, err)
	}
	if fi, _ := os.Stat(p); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}

	// an empty value removes the key, and the empty entry with it
	if _, err := ApplyPairs(p, root, false, []Pair{{"index.auto", ""}, {"search.rrf_k", ""}}); err != nil {
		t.Fatal(err)
	}
	if m := readJSON(t, p); m["repos"] != nil {
		t.Errorf("empty entry left: %v", m)
	}

	// the same entry is found again under another spelling of the path
	if _, err := ApplyPairs(p, root, false, []Pair{{"search.default_k", "9"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyPairs(p, root+"/../repo", false, []Pair{{"search.rrf_k", "11"}}); err != nil {
		t.Fatal(err)
	}
	if repos := readJSON(t, p)["repos"].(map[string]any); len(repos) != 1 {
		t.Errorf("a second entry for one directory: %v", repos)
	}
}

func TestApplyPairsGlobalAndNewFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "config.json")
	res, err := ApplyPairs(p, dir, true, []Pair{{"embed.enabled", "false"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Backup != "" {
		t.Errorf("backup of a file that did not exist: %q", res.Backup)
	}
	if _, err := os.Stat(p + ".bak"); err == nil {
		t.Error("a .bak was written for a new file")
	}
	if m := readJSON(t, p); m["embed"].(map[string]any)["enabled"] != false || m["repos"] != nil {
		t.Errorf("file %v", m)
	}
}

func TestApplyPairsKeepsTheEmbedSectionOfTheTopLevel(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	root := filepath.Join(dir, "repo")
	os.WriteFile(p, []byte(`{"embed": {"provider": "ollama", "model": "central-model", "base_url": "http://localhost:11434", "api_key_env": ""}}`), 0o644)
	if _, err := ApplyPairs(p, root, false, []Pair{{"embed.summaries", "false"}}); err != nil {
		t.Fatal(err)
	}
	c, _, _, err := LoadLayered(p, root, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if e := c.Resolved().Embed; e.Model != "central-model" || e.Provider != "ollama" || e.BaseURL != "http://localhost:11434" || c.EmbedSummaries() {
		t.Errorf("repo entry lost the section it overrides: %+v", e)
	}
}

func TestApplyPairsRefusesWhatWouldBeInvalid(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	orig := `{"search": {"default_k": 5}}`
	os.WriteFile(p, []byte(orig), 0o644)
	_, err := ApplyPairs(p, dir, true, []Pair{{"index.ignore", "re:("}})
	if err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("an invalid pattern was accepted: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != orig {
		t.Errorf("file changed: %s", b)
	}
	if _, err := os.Stat(p + ".bak"); err == nil {
		t.Error("a .bak was written for a refused change")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("temporary files left: %v", ents)
	}
	// a file that does not parse is not overwritten
	os.WriteFile(p, []byte(`{"nope": 1}`), 0o644)
	if _, err := ApplyPairs(p, dir, true, []Pair{{"search.default_k", "3"}}); err == nil {
		t.Error("a broken file was rewritten")
	}
	if b, _ := os.ReadFile(p); string(b) != `{"nope": 1}` {
		t.Errorf("broken file changed: %s", b)
	}
}

func TestSettableDefaultsAndCurrent(t *testing.T) {
	get := func(k string) Setting { s, _ := FindSetting(k); return s }
	if d := get("search.default_k").Default(); d != DefaultSearchK {
		t.Errorf("default_k default %v", d)
	}
	if d := get("index.auto").Default(); d != DefaultAuto {
		t.Errorf("auto default %v", d)
	}
	if d := get("embed.enabled").Default(); d != true {
		t.Errorf("embed.enabled default %v", d)
	}
	if d := get("paths.peers").Default(); !reflect.DeepEqual(d, []string{}) {
		t.Errorf("peers default %#v", d)
	}
}
