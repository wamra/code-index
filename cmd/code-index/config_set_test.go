package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestConfigJSONAndSet(t *testing.T) {
	e := setup(t, "")
	cfgBefore, _ := os.ReadFile(e.cfgPath)

	out := mustOK(t, "config", "--json")
	var doc struct {
		Schema    string         `json:"schema"`
		File      string         `json:"file"`
		Effective map[string]any `json:"effective"`
		Settable  []struct {
			Key     string   `json:"key"`
			Type    string   `json:"type"`
			Enum    []string `json:"enum"`
			Value   any      `json:"value"`
			Default any      `json:"default"`
			Source  string   `json:"source"`
			Help    string   `json:"help"`
		} `json:"settable"`
		Preset string `json:"preset"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Schema != "config/1" || doc.File != e.cfgPath || doc.Effective["index"] == nil || len(doc.Settable) != 17 {
		t.Fatalf("doc: schema %q file %q settable %d", doc.Schema, doc.File, len(doc.Settable))
	}
	if doc.Preset == "" || doc.Effective["_from_preset"] == nil {
		t.Errorf("preset not reported: %q", doc.Preset)
	}
	for _, s := range doc.Settable {
		if s.Source == "" {
			t.Errorf("%s has no source", s.Key)
		}
		if s.Key == "summarize.enabled" && s.Source != "preset" && s.Source != "default" {
			t.Errorf("summarize.enabled source %q", s.Source)
		}
		if s.Key == "index.auto" && (s.Type != "enum" || len(s.Enum) != 3 || s.Value != "edit" || s.Default != "edit") {
			t.Errorf("index.auto: %+v", s)
		}
		if strings.Contains(s.Key, "base_url") || strings.Contains(s.Key, "api_key") || s.Key == "paths.db" {
			t.Errorf("unsafe key listed: %s", s.Key)
		}
	}
	if b, _ := os.ReadFile(e.cfgPath); string(b) != string(cfgBefore) {
		t.Error("config --json changed the file")
	}

	// unknown key: exit 2, nothing written
	if code, _, errw := cli(t, "config", "set", "paths.db=/tmp/x"); code != 2 || !strings.Contains(errw, "not a settable key") {
		t.Errorf("unknown key: %d %q", code, errw)
	}
	if code, _, _ := cli(t, "config", "set", "search.default_k=zero"); code != 2 {
		t.Errorf("bad value: exit %d", code)
	}
	if code, _, _ := cli(t, "config", "set"); code != 2 {
		t.Errorf("no pairs: exit %d", code)
	}
	if b, _ := os.ReadFile(e.cfgPath); string(b) != string(cfgBefore) {
		t.Error("a refused set changed the file")
	}

	out = mustOK(t, "config", "set", "search.default_k=4", "index.auto=session")
	if !strings.Contains(out, "set search.default_k=4") || !strings.Contains(out, ".bak") {
		t.Errorf("set output:\n%s", out)
	}
	if b, _ := os.ReadFile(e.cfgPath + ".bak"); string(b) != string(cfgBefore) {
		t.Error("the .bak is not the previous file")
	}
	if b, _ := os.ReadFile(e.cfgPath); strings.Contains(string(b), "summarize") || strings.Contains(string(b), "auto_summarize") {
		t.Errorf("a preset-derived key was written:\n%s", b)
	}
	var after struct {
		Settable []struct {
			Key    string `json:"key"`
			Value  any    `json:"value"`
			Source string `json:"source"`
		} `json:"settable"`
	}
	json.Unmarshal([]byte(mustOK(t, "config", "--json")), &after)
	vals := map[string]any{}
	for _, s := range after.Settable {
		vals[s.Key] = s.Value
		if s.Key == "search.default_k" && s.Source != "central file (repos entry)" {
			t.Errorf("source of an explicit key: %q", s.Source)
		}
	}
	if vals["search.default_k"] != float64(4) || vals["index.auto"] != "session" {
		t.Errorf("values after set: %v %v", vals["search.default_k"], vals["index.auto"])
	}
	var res struct {
		Scope   string `json:"scope"`
		Repo    string `json:"repo"`
		Changed []any  `json:"changed"`
	}
	json.Unmarshal([]byte(mustOK(t, "config", "set", "--json", "--global", "search.default_k=")), &res)
	if res.Scope != "global" || len(res.Changed) != 1 {
		t.Errorf("set --json: %+v", res)
	}
}
