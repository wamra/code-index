package config

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestPathsAndSearchDefaults(t *testing.T) {
	r := Config{}.Resolved()
	if r.Paths.DB != DefaultDB || DefaultDB != "{root}/.index/code.db" {
		t.Errorf("paths.db default = %q", r.Paths.DB)
	}
	want := SearchConfig{DefaultK: 10, RRFK: 60, CandidateMultiplier: 3, MinCandidates: 30, PathFilterMultiplier: 5, PathFilterMax: 1000, EmbedTimeoutMS: 3000, MaxTerms: 24}
	if r.Search != want {
		t.Errorf("search defaults = %+v", r.Search)
	}
	if err := r.Validate(); err != nil {
		t.Error(err)
	}
	if again := r.Resolved(); again.Search != r.Search || again.Paths.DB != r.Paths.DB {
		t.Error("Resolved must be idempotent")
	}
}

func TestSearchValidation(t *testing.T) {
	for key, body := range map[string]string{
		"search.default_k":              `{"search":{"default_k":-1}}`,
		"search.rrf_k":                  `{"search":{"rrf_k":-5}}`,
		"search.candidate_multiplier":   `{"search":{"candidate_multiplier":-1}}`,
		"search.min_candidates":         `{"search":{"min_candidates":-1}}`,
		"search.path_filter_multiplier": `{"search":{"path_filter_multiplier":-1}}`,
		"search.path_filter_max":        `{"search":{"path_filter_max":-1}}`,
		`repos."/r".search.default_k`:   `{"repos":{"/r":{"search":{"default_k":-1}}}}`,
	} {
		c, _, err := Load(write(t, body), env(nil))
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if err := c.Resolved().Validate(); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s: Validate = %v", key, err)
		}
	}
	if _, _, err := Load(write(t, `{"search":{"nope":1}}`), env(nil)); err == nil {
		t.Error("an unknown search key must be rejected")
	}
	if _, _, err := Load(write(t, `{"paths":{"nope":"x"}}`), env(nil)); err == nil {
		t.Error("an unknown paths key must be rejected")
	}
}

// Both sections work at the central top level, in a repos entry (which replaces
// the top level as a whole section) and in a trusted repo file.
func TestPathsAndSearchLayers(t *testing.T) {
	cp, root := layeredSetup(t, `{"paths":{"db":"top.sqlite"},"search":{"default_k":5,"rrf_k":7},
		"repos":{"@ROOT@":{"search":{"default_k":9}}}}`, "")
	c, src, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil || len(notes) != 0 {
		t.Fatalf("err=%v notes=%v", err, notes)
	}
	if c.Paths.DB != "top.sqlite" || src["paths"] != cp {
		t.Errorf("paths from the top level: %+v %v", c.Paths, src)
	}
	if c.Search.DefaultK != 9 || c.Search.RRFK != 7 || src["search"] != cp+"#repos."+root {
		t.Errorf("a repos entry merges the search section per key: %+v %v", c.Search, src)
	}
	c, src, _, _ = LoadLayered(write(t, `{}`), root, env(nil))
	if src["paths"] != "default" || src["search"] != "default" || c.Paths.DB != "" {
		t.Errorf("sources without a file: %v %+v", src, c.Paths)
	}
}

const pathsRepo = `{"paths":{"db":"@ROOT@/elsewhere.sqlite"},"search":{"default_k":4}}`

func TestUntrustedRepoFileKeepsSearchDropsPaths(t *testing.T) {
	root := t.TempDir()
	cp, root := layeredAt(t, root, `{"paths":{"db":"central.sqlite"}}`, strings.ReplaceAll(pathsRepo, "@ROOT@", jsonEscaped(root)))
	r := RepoPath(root)
	c, src, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	fix := `define it in ` + cp + ` under repos."` + root + `", or set repos."` + root + `".trust_repo_config to true`
	want := r + ": ignored paths.db " + strconv.Quote(root+"/elsewhere.sqlite") + " (a repo file may only name the database with a bare file name such as \"myindex.sqlite\", which is kept in .index/; a path needs trust); " + fix
	if len(notes) != 1 || notes[0] != want {
		t.Errorf("notes = %q\nwant %q", notes, want)
	}
	if c.Paths.DB != "central.sqlite" || src["paths"] != cp {
		t.Errorf("paths must stay central: %+v %v", c.Paths, src)
	}
	if c.Search.DefaultK != 4 || src["search"] != r {
		t.Errorf("search is data and must apply: %+v %v", c.Search, src)
	}
	// with no central paths at all the dropped value does not leak in either
	cp2, root2 := layeredSetup(t, `{}`, "")
	cp2, root2 = layeredAt(t, root2, `{}`, strings.ReplaceAll(pathsRepo, "@ROOT@", jsonEscaped(root2)))
	c, _, _, _ = LoadLayered(cp2, root2, env(nil))
	if c.Paths.DB != "" {
		t.Errorf("untrusted paths.db leaked: %q", c.Paths.DB)
	}
}

func TestTrustedRepoFileAppliesPaths(t *testing.T) {
	root := t.TempDir()
	cp, root := layeredAt(t, root, `{"paths":{"db":"central.sqlite"},"repos":{"@ROOT@":{"trust_repo_config":true}}}`,
		strings.ReplaceAll(pathsRepo, "@ROOT@", jsonEscaped(root)))
	c, src, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil || len(notes) != 0 {
		t.Fatalf("err=%v notes=%v", err, notes)
	}
	if c.Paths.DB != root+"/elsewhere.sqlite" || src["paths"] != RepoPath(root) || c.Search.DefaultK != 4 {
		t.Errorf("trusted repo file: %+v %+v %v", c.Paths, c.Search, src)
	}
}

func TestEffectiveShowsPathsAndSearch(t *testing.T) {
	c := Config{Search: SearchConfig{RRFK: 30}}
	var got struct {
		Paths  Paths        `json:"paths"`
		Search SearchConfig `json:"search"`
		DB     string       `json:"_db"`
	}
	if err := json.Unmarshal(Effective(c, Sources{"paths": "default"}, env(nil), "/the/db"), &got); err != nil {
		t.Fatal(err)
	}
	if got.Paths.DB != DefaultDB || got.Search.RRFK != 30 || got.Search.DefaultK != 10 || got.Search.PathFilterMax != 1000 || got.DB != "/the/db" {
		t.Errorf("Effective: %+v", got)
	}
	var init struct {
		Comment string       `json:"_comment"`
		Paths   Paths        `json:"paths"`
		Search  SearchConfig `json:"search"`
	}
	if err := json.Unmarshal(Init(nil, nil), &init); err != nil {
		t.Fatal(err)
	}
	if init.Paths.DB != DefaultDB || init.Search.DefaultK != 10 || !strings.Contains(init.Comment, "paths.db") || !strings.Contains(init.Comment, "default_k") || !strings.Contains(init.Comment, "CODE_INDEX_DB") {
		t.Errorf("Init: %+v", init)
	}
}

func jsonEscaped(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}
