package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// peerSetup writes a central file built from v and, when repo is not empty, the
// repo file of root.
func peerSetup(t *testing.T, root string, v map[string]any, repo string) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	cp := filepath.Join(t.TempDir(), "central.json")
	if err := os.WriteFile(cp, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if repo != "" {
		os.MkdirAll(filepath.Join(root, ".index"), 0o700)
		if err := os.WriteFile(RepoPath(root), []byte(repo), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return cp
}

func TestPeersFromCentralAndRepoEntry(t *testing.T) {
	root, a, b := t.TempDir(), t.TempDir(), t.TempDir()
	cp := peerSetup(t, root, map[string]any{"paths": map[string]any{"peers": []string{a}}}, "")
	c, _, _, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Paths.Peers, []string{a}) {
		t.Fatalf("central peers = %v", c.Paths.Peers)
	}
	// a repos entry replaces the list; one that only sets db keeps it; [] clears it
	for name, tc := range map[string]struct {
		entry map[string]any
		want  []string
	}{
		"replaces": {map[string]any{"paths": map[string]any{"peers": []string{b}}}, []string{b}},
		"keeps":    {map[string]any{"paths": map[string]any{"db": "x.sqlite"}}, []string{a}},
		"clears":   {map[string]any{"paths": map[string]any{"peers": []string{}}}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			cp := peerSetup(t, root, map[string]any{
				"paths": map[string]any{"peers": []string{a}},
				"repos": map[string]any{root: tc.entry},
			}, "")
			c, _, _, err := LoadLayered(cp, root, env(nil))
			if err != nil {
				t.Fatal(err)
			}
			if len(c.Paths.Peers) != len(tc.want) || (len(tc.want) > 0 && !reflect.DeepEqual(c.Paths.Peers, tc.want)) {
				t.Fatalf("peers = %v, want %v", c.Paths.Peers, tc.want)
			}
		})
	}
}

func TestUntrustedRepoFilePeersAreDropped(t *testing.T) {
	root, a, evil := t.TempDir(), t.TempDir(), t.TempDir()
	q, _ := json.Marshal(evil)
	repo := `{"paths":{"db":"mine.sqlite","peers":[` + string(q) + `]},"search":{"default_k":5,"include_peers":true}}`
	cp := peerSetup(t, root, map[string]any{"paths": map[string]any{"peers": []string{a}}}, repo)
	c, _, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Paths.Peers, []string{a}) {
		t.Errorf("peers = %v, want only the central one", c.Paths.Peers)
	}
	if c.Paths.DB != "mine.sqlite" {
		t.Errorf("a bare paths.db next to the dropped peers must be kept, got %q", c.Paths.DB)
	}
	if c.Search.IncludePeersOn() || c.Search.DefaultK != 5 {
		t.Errorf("search = %+v: include_peers must be dropped, default_k kept", c.Search)
	}
	n := joined(notes)
	if !strings.Contains(n, "ignored paths.peers") || !strings.Contains(n, "ignored search.include_peers") {
		t.Errorf("notes = %q", n)
	}
}

func TestUntrustedSearchSectionKeepsCentralIncludePeers(t *testing.T) {
	root := t.TempDir()
	cp := peerSetup(t, root, map[string]any{"search": map[string]any{"include_peers": true}}, `{"search":{"default_k":3}}`)
	c, _, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Search.IncludePeersOn() || c.Search.DefaultK != 3 {
		t.Errorf("search = %+v", c.Search)
	}
	if len(notes) != 0 {
		t.Errorf("notes = %v", notes)
	}
}

func TestTrustedRepoFileMayHavePeers(t *testing.T) {
	root, a := t.TempDir(), t.TempDir()
	cp := peerSetup(t, root, map[string]any{"repos": map[string]any{root: map[string]any{"trust_repo_config": true}}},
		`{"paths":{"peers":[`+quoteJSON(a)+`]},"search":{"include_peers":true}}`)
	c, _, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Paths.Peers, []string{a}) || !c.Search.IncludePeersOn() || len(notes) != 0 {
		t.Errorf("peers %v include %v notes %v", c.Paths.Peers, c.Search.IncludePeers, notes)
	}
}

func quoteJSON(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestPeersEnvReplacesFiles(t *testing.T) {
	root, a, b, c2 := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	cp := peerSetup(t, root, map[string]any{"paths": map[string]any{"peers": []string{a}}}, "")
	got, _, _, err := LoadLayered(cp, root, env(map[string]string{
		"CODE_INDEX_PEERS": b + string(os.PathListSeparator) + string(os.PathListSeparator) + c2,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Paths.Peers, []string{b, c2}) {
		t.Errorf("peers = %v", got.Paths.Peers)
	}
	// unset or empty: the files decide
	got, _, _, _ = LoadLayered(cp, root, env(map[string]string{"CODE_INDEX_PEERS": ""}))
	if !reflect.DeepEqual(got.Paths.Peers, []string{a}) {
		t.Errorf("peers = %v", got.Paths.Peers)
	}
}

func TestPeerValidation(t *testing.T) {
	c := Config{Paths: Paths{Peers: []string{"relative/dir"}}}.Resolved()
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "paths.peers") {
		t.Errorf("relative peer: %v", err)
	}
	c = Config{Paths: Paths{Peers: []string{"~"}}}.Resolved()
	if err := c.Validate(); err == nil {
		t.Error("a bare ~ must be refused")
	}
	e := Config{Paths: Paths{Peers: []string{"nope"}}}
	c = Config{Repos: map[string]Config{"~/r": e}}.Resolved()
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), `repos."~/r".paths.peers`) {
		t.Errorf("repos entry peer: %v", err)
	}
	c = Config{Paths: Paths{Peers: []string{"~/x", filepath.Join(t.TempDir(), "y")}}}.Resolved()
	if err := c.Validate(); err != nil {
		t.Error(err)
	}
}

func TestPeerRootsExpandAndDedupe(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	d := t.TempDir()
	c := Config{Paths: Paths{Peers: []string{"~/proj", d, filepath.Join(d, "."), "~/proj/"}}}
	got, err := c.PeerRoots()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(home, "proj"), d}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("roots = %v, want %v", got, want)
	}
}

func TestEffectiveShowsPeers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	c := Config{Paths: Paths{Peers: []string{"~/proj"}}}
	out := string(Effective(c, Sources{}, env(nil), "/db"))
	var v struct {
		Peers []string `json:"_peers"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(v.Peers, []string{filepath.Join(home, "proj")}) {
		t.Errorf("_peers = %v", v.Peers)
	}
	empty := string(Effective(Config{}, Sources{}, env(nil), "/db"))
	if !strings.Contains(empty, `"_peers": []`) {
		t.Errorf("no peers must print an empty list:\n%s", empty)
	}
}

func TestPathsMergeKeyByKey(t *testing.T) {
	root, a := t.TempDir(), t.TempDir()
	cp := peerSetup(t, root, map[string]any{
		"paths": map[string]any{"db": "{root}/central.db"},
		"repos": map[string]any{root: map[string]any{"paths": map[string]any{"peers": []string{a}}}},
	}, "")
	c, _, _, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Paths.DB != "{root}/central.db" || !reflect.DeepEqual(c.Paths.Peers, []string{a}) {
		t.Errorf("paths = %+v: peers in a repos entry must not reset the central db", c.Paths)
	}
}

func TestUntrustedPeersOnlyPathsGiveNoDBNote(t *testing.T) {
	root, evil := t.TempDir(), t.TempDir()
	cp := peerSetup(t, root, map[string]any{"paths": map[string]any{"db": "{root}/central.db"}},
		`{"paths":{"peers":[`+quoteJSON(evil)+`]}}`)
	c, _, notes, err := LoadLayered(cp, root, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Paths.Peers) != 0 || c.Paths.DB != "{root}/central.db" {
		t.Errorf("paths = %+v", c.Paths)
	}
	if n := joined(notes); !strings.Contains(n, "ignored paths.peers") || strings.Contains(n, "paths.db") {
		t.Errorf("notes = %q", n)
	}
}
