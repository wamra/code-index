package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/embedtest"
)

// writeIndented rewrites the config file of e as indented JSON, the way `config init` writes it.
func writeIndented(t *testing.T, e env) []byte {
	t.Helper()
	b, err := os.ReadFile(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	b, _ = json.MarshalIndent(m, "", "  ")
	b = append(b, '\n')
	if err := os.WriteFile(e.cfgPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return b
}

func readFileT(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func dirNames(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n []string
	for _, e := range ents {
		if e.Name() != "repos.d" { // the repo registry that an index run writes beside the config
			n = append(n, e.Name())
		}
	}
	return strings.Join(n, " ")
}

func TestConfigUpgrade(t *testing.T) {
	e := setup(t, "")
	// the config file gets a directory of its own, so that what is written next to it shows
	dir := filepath.Join(filepath.Dir(e.cfgPath), "cfg")
	os.MkdirAll(dir, 0o755)
	os.Rename(e.cfgPath, filepath.Join(dir, "config.json"))
	e.cfgPath = filepath.Join(dir, "config.json")
	t.Setenv("CODE_INDEX_CONFIG", e.cfgPath)
	srv := embedtest.New(defaultDims, defaultModelTag)
	defer srv.Close()
	defaultOn(t, srv.URL) // the real Ollama is never asked
	mustOK(t, "index", e.root, "--quiet")

	// nothing to upgrade: a file that does not pin the embedder, and no file at all
	plain := readFileT(t, e.cfgPath)
	for _, c := range []string{"upgrade", "upgrade --write"} {
		code, out, errw := cli(t, append([]string{"config"}, strings.Fields(c)...)...)
		if code != 0 || !strings.Contains(out, "nothing to upgrade") || errw != "" {
			t.Fatalf("config %s on a plain file: %d %q %q", c, code, out, errw)
		}
	}
	if readFileT(t, e.cfgPath) != plain || dirNames(t, dir) != "config.json" {
		t.Fatal("a plain file was touched")
	}
	t.Setenv("CODE_INDEX_CONFIG", filepath.Join(dir, "missing.json"))
	if code, out, _ := cli(t, "config", "upgrade", "--write"); code != 0 || !strings.Contains(out, "nothing to upgrade") || dirNames(t, dir) != "config.json" {
		t.Fatalf("missing file: %d %q %s", code, out, dirNames(t, dir))
	}
	t.Setenv("CODE_INDEX_CONFIG", e.cfgPath)

	// the old starter: dry run shows a diff and writes nothing
	oldPins(t, e, nil, false)
	old := writeIndented(t, e)
	if out := mustOK(t, "stats", "--brief"); hintCount(out) != 1 {
		t.Fatalf("no hint for the old starter:\n%s", out)
	}
	out := mustOK(t, "config", "upgrade")
	for _, want := range []string{
		"--- " + e.cfgPath, "+++ " + e.cfgPath + " (upgraded)", "@@ ",
		"-    \"enabled\": false,", "-    \"provider\": \"ollama\",", "-    \"model\": \"embeddinggemma\",",
		"-    \"auto_embed\": false", "nothing written", "config upgrade --write",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run lacks %q:\n%s", want, out)
		}
	}
	if readFileT(t, e.cfgPath) != string(old) || dirNames(t, dir) != "config.json" {
		t.Fatalf("the dry run changed something: %s", dirNames(t, dir))
	}

	// invalid JSON: an error, nothing written
	os.WriteFile(e.cfgPath, []byte("{\"embed\": "), 0o644)
	if code, _, errw := cli(t, "config", "upgrade", "--write"); code != 1 || !strings.Contains(errw, "not valid JSON") || dirNames(t, dir) != "config.json" {
		t.Errorf("invalid JSON: %d %q %s", code, errw, dirNames(t, dir))
	}
	os.WriteFile(e.cfgPath, old, 0o644)

	// read-only file: a clear error, nothing written
	if err := os.Chmod(e.cfgPath, 0o444); err != nil {
		t.Fatal(err)
	}
	if code, _, errw := cli(t, "config", "upgrade", "--write"); code != 1 || !strings.Contains(errw, "read-only") || dirNames(t, dir) != "config.json" || readFileT(t, e.cfgPath) != string(old) {
		t.Errorf("read-only: %d %q %s", code, errw, dirNames(t, dir))
	}
	os.Chmod(e.cfgPath, 0o644)

	// symbolic link: refused, in a dry run too, and the target stays as it was
	target := filepath.Join(t.TempDir(), "real.json")
	os.WriteFile(target, old, 0o644)
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, link); err == nil {
		t.Setenv("CODE_INDEX_CONFIG", link)
		for _, a := range [][]string{{"config", "upgrade"}, {"config", "upgrade", "--write"}} {
			if code, _, errw := cli(t, a...); code != 1 || !strings.Contains(errw, "symbolic link") || readFileT(t, target) != string(old) {
				t.Errorf("symlink %v: %d %q", a, code, errw)
			}
		}
		if got := dirNames(t, filepath.Dir(target)); got != "real.json" {
			t.Errorf("files next to the symlink target: %s", got)
		}
		os.Remove(link)
		t.Setenv("CODE_INDEX_CONFIG", e.cfgPath)
	}

	// --write: backup, new file, the paths on stdout
	out = mustOK(t, "config", "upgrade", "--write")
	if !strings.Contains(out, "backed up the old file to "+e.cfgPath+".bak") || !strings.Contains(out, "wrote "+e.cfgPath) {
		t.Errorf("write output:\n%s", out)
	}
	if readFileT(t, e.cfgPath+".bak") != string(old) {
		t.Error("the .bak is not the old file")
	}
	if got := dirNames(t, dir); got != "config.json config.json.bak" {
		t.Errorf("directory after the write: %s", got)
	}
	var before, after map[string]any
	json.Unmarshal(old, &before)
	if err := json.Unmarshal([]byte(readFileT(t, e.cfgPath)), &after); err != nil {
		t.Fatal(err)
	}
	if em := after["embed"].(map[string]any); len(em) != 1 || em["summaries"] != true {
		t.Errorf("embed after the upgrade: %v", em)
	}
	if _, ok := after["index"].(map[string]any)["auto_embed"]; ok || after["index"].(map[string]any)["auto_debounce_ms"] != before["index"].(map[string]any)["auto_debounce_ms"] {
		t.Errorf("index after the upgrade: %v", after["index"])
	}
	x, _ := json.Marshal(before["languages"])
	y, _ := json.Marshal(after["languages"])
	if string(x) != string(y) || after["_comment"] != nil && before["_comment"] == nil {
		t.Errorf("languages changed:\n%s\n%s", x, y)
	}
	// upgraded: no hint, and a second run has nothing to do
	if out := mustOK(t, "doctor"); hintCount(out) != 0 {
		t.Errorf("doctor still hints:\n%s", out)
	}
	if out := mustOK(t, "config", "upgrade", "--write"); !strings.Contains(out, "nothing to upgrade") || dirNames(t, dir) != "config.json config.json.bak" {
		t.Errorf("second upgrade: %q %s", out, dirNames(t, dir))
	}

	// the upgraded file turns semantic search on by itself
	hookRun(t)
	if srv.Texts.Load() == 0 {
		t.Fatal("the upgraded config did not embed")
	}
	if st := mustOK(t, "stats"); !strings.Contains(st, "semantic:    on") {
		t.Errorf("stats after the upgrade:\n%s", st)
	}
	if out := mustOK(t, "search", meaningQuery, "--k", "3"); !strings.HasSuffix(strings.TrimSpace(out), "route: vector+body") {
		t.Errorf("search by meaning after the upgrade:\n%s", out)
	}

	// an existing .bak is never overwritten: the next ones are numbered
	os.WriteFile(e.cfgPath, old, 0o644)
	mustOK(t, "config", "upgrade", "--write")
	os.WriteFile(e.cfgPath, old, 0o644)
	out = mustOK(t, "config", "upgrade", "--write")
	if !strings.Contains(out, e.cfgPath+".bak.2") || readFileT(t, e.cfgPath+".bak.1") != string(old) || readFileT(t, e.cfgPath+".bak") != string(old) {
		t.Errorf("numbered backups:\n%s\n%s", out, dirNames(t, dir))
	}
	if got := dirNames(t, dir); got != "config.json config.json.bak config.json.bak.1 config.json.bak.2" {
		t.Errorf("directory: %s", got)
	}
}

func TestConfigUpgradeUsage(t *testing.T) {
	if code, _, errw := cli(t, "config", "upgrade", "now"); code != 2 || !strings.Contains(errw, "upgrade [--write]") {
		t.Errorf("config upgrade now: %d %q", code, errw)
	}
	_, _, errw := cli(t, "help")
	if !strings.Contains(errw, "upgrade [--write]") {
		t.Errorf("help lacks config upgrade:\n%s", errw)
	}
}
