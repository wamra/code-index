package config

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// oldStarterFixture is the file `config init` of v2.0.0 wrote (clangd found).
func oldStarterFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/old-starter-v2.0.0.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// edit applies f to the decoded fixture and encodes it again (key order is not kept).
func edit(t *testing.T, f func(m map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(oldStarterFixture(t), &m); err != nil {
		t.Fatal(err)
	}
	f(m)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func embedOf(m map[string]any) map[string]any { return m["embed"].(map[string]any) }

func TestOldStarterSignature(t *testing.T) {
	newStyle := Init(map[string]Language{"go": {Command: "gopls", Extensions: []string{".go"}}}, nil)
	for _, c := range []struct {
		name string
		data []byte
		want bool
	}{
		{"old starter as v2.0.0 wrote it", oldStarterFixture(t), true},
		{"embed keys reduced to the three that matter", edit(t, func(m map[string]any) {
			m["embed"] = map[string]any{"enabled": false, "provider": "ollama", "model": "embeddinggemma"}
		}), true},
		{"auto_embed unset", edit(t, func(m map[string]any) { delete(m["index"].(map[string]any), "auto_embed") }), true},
		{"auto_embed null", edit(t, func(m map[string]any) { m["index"].(map[string]any)["auto_embed"] = nil }), true},
		{"no index section", edit(t, func(m map[string]any) { delete(m, "index") }), true},
		{"dims 0 and empty base_url", edit(t, func(m map[string]any) {
			e := embedOf(m)
			e["dims"], e["base_url"] = 0, ""
		}), true},
		{"user edited the provider", edit(t, func(m map[string]any) { embedOf(m)["provider"] = "openai" }), false},
		{"user edited the model", edit(t, func(m map[string]any) { embedOf(m)["model"] = "nomic-embed-text" }), false},
		{"user edited the base_url", edit(t, func(m map[string]any) { embedOf(m)["base_url"] = "http://10.0.0.5:11434" }), false},
		{"user edited the dims", edit(t, func(m map[string]any) { embedOf(m)["dims"] = 1024 }), false},
		{"api_key_env set", edit(t, func(m map[string]any) { embedOf(m)["api_key_env"] = "KEY" }), false},
		{"summaries off", edit(t, func(m map[string]any) { embedOf(m)["summaries"] = false }), false},
		{"enabled true", edit(t, func(m map[string]any) { embedOf(m)["enabled"] = true }), false},
		{"enabled missing", edit(t, func(m map[string]any) { delete(embedOf(m), "enabled") }), false},
		{"extra embed key", edit(t, func(m map[string]any) { embedOf(m)["max_items_per_day"] = 10 }), false},
		{"extra embed prefix", edit(t, func(m map[string]any) { embedOf(m)["doc_prefix"] = "x: " }), false},
		{"auto_embed true", edit(t, func(m map[string]any) { m["index"].(map[string]any)["auto_embed"] = true }), false},
		{"no embed section", edit(t, func(m map[string]any) { delete(m, "embed") }), false},
		{"new-style init file", newStyle, false},
		{"empty file", nil, false},
		{"not JSON", []byte("embed: off"), false},
		{"JSON array", []byte("[]"), false},
		{"trailing garbage", append(oldStarterFixture(t), []byte("{}")...), false},
		// a repos entry or a repo's own file with the same shape is not the central file's embed section
		{"only a repos entry pins it", edit(t, func(m map[string]any) {
			e := embedOf(m)
			delete(m, "embed")
			m["repos"] = map[string]any{"/work/r": map[string]any{"embed": e}}
		}), false},
	} {
		if got := OldStarter(c.data); got != c.want {
			t.Errorf("%s: OldStarter = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestUpgradeStarterRemovesOnlyThePin(t *testing.T) {
	old := oldStarterFixture(t)
	got, err := UpgradeStarter(old)
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	json.Unmarshal(old, &before)
	if err := json.Unmarshal(got, &after); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, got)
	}
	// the pinned keys are gone; summaries stays
	if e := embedOf(after); len(e) != 1 || e["summaries"] != true {
		t.Errorf("embed after = %v", e)
	}
	if _, ok := after["index"].(map[string]any)["auto_embed"]; ok {
		t.Error("index.auto_embed is still there")
	}
	if after["_comment"] != InitComment {
		t.Error("the unedited _comment was not replaced by the current InitComment")
	}
	// every other key is identical
	for _, k := range []string{"paths", "summarize", "search", "languages", "extractors"} {
		a, _ := json.Marshal(before[k])
		b, _ := json.Marshal(after[k])
		if !bytes.Equal(a, b) {
			t.Errorf("section %s changed:\n%s\n%s", k, a, b)
		}
	}
	bi, ai := before["index"].(map[string]any), after["index"].(map[string]any)
	for k, v := range bi {
		if k == "auto_embed" {
			continue
		}
		x, _ := json.Marshal(v)
		y, _ := json.Marshal(ai[k])
		if !bytes.Equal(x, y) {
			t.Errorf("index.%s changed", k)
		}
	}
	// order is stable: the key order of the file is the order of the old one
	keys := []string{`"_comment"`, `"paths"`, `"embed"`, `"summarize"`, `"search"`, `"languages"`, `"extractors"`, `"index"`}
	if o := order(got, keys...); o != "ok" {
		t.Errorf("top-level key order changed: %s", o)
	}
	// the result is no longer an old starter, and upgrading it again is an error
	if OldStarter(got) {
		t.Error("the upgraded file still matches")
	}
	if _, err := UpgradeStarter(got); err == nil {
		t.Error("upgrading an upgraded file did not fail")
	}
	// the upgraded file enables the default embedder on its own
	cfg, _, err := Load(writeTemp(t, got), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.EmbedImplicit() {
		t.Error("the upgraded file does not use the built-in embedder")
	}
	if !cfg.Resolved().EmbedImplicit() || cfg.Resolved().Index.AutoEmbed == nil || !*cfg.Resolved().Index.AutoEmbed {
		t.Error("automatic runs would not embed")
	}
}

func TestUpgradeStarterKeepsAnEditedCommentAndFormatting(t *testing.T) {
	data := edit(t, func(m map[string]any) { m["_comment"] = "my notes" })
	got, err := UpgradeStarter(data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"_comment": "my notes"`) {
		t.Errorf("an edited comment was replaced:\n%s", got)
	}
	// a file with no pin to upgrade is refused
	if _, err := UpgradeStarter(Init(nil, nil)); err == nil {
		t.Error("a new-style file was upgraded")
	}
}

// the encoder keeps what it does not change byte for byte: re-encoding the old
// starter with nothing removed gives the file back
func TestOrderedRoundTripIsByteIdentical(t *testing.T) {
	old := oldStarterFixture(t)
	root, err := parseOrdered(old)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(root)
	var out bytes.Buffer
	json.Indent(&out, b, "", "  ")
	out.WriteByte('\n')
	if !bytes.Equal(out.Bytes(), old) {
		t.Error("round trip changed the file")
	}
}

// order is "ok" when the top-level keys appear in the given order, one per line at indent 2.
func order(b []byte, keys ...string) string {
	last := -1
	for _, k := range keys {
		i := strings.Index(string(b), "\n  "+k+":")
		if i < 0 || i < last {
			return "unordered at " + k
		}
		last = i
	}
	return "ok"
}

func writeTemp(t *testing.T, b []byte) string {
	t.Helper()
	p := t.TempDir() + string(os.PathSeparator) + "config.json"
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}
