package main

import (
	"encoding/json"
	"github.com/wamra/code-index/internal/filelock"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatusRunning(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")
	running := func() []statusRunning {
		var doc statusDoc
		if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Indexes[0].Running
	}
	if r := running(); r == nil || len(r) != 0 {
		t.Fatalf("idle index: %#v", r)
	}
	if !strings.Contains(mustOK(t, "status", "--json"), `"running": []`) {
		t.Error("running is not an empty array when idle")
	}
	dir := filepath.Dir(e.dbPath)
	// a stale auto.json that says running, with no lock held, is not a running job
	os.WriteFile(filepath.Join(dir, "auto.json"), []byte(`{"started_ms":1766000000000,"outcome":"running"}`), 0o600)
	if r := running(); len(r) != 0 {
		t.Errorf("stale auto.json counted: %v", r)
	}
	// held locks are running jobs; a probe never creates a lock file
	os.Remove(filepath.Join(dir, "embed.lock"))
	running()
	if _, err := os.Stat(filepath.Join(dir, "embed.lock")); err == nil {
		t.Error("status created embed.lock")
	}
	for _, name := range []string{"index.lock", "embed.lock", "auto.lock", "summarize.lock"} {
		l, err := filelock.Try(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer l.Release()
	}
	got := map[string]string{}
	for _, r := range running() {
		got[r.Job] = r.Since
	}
	if len(got) != 4 || got["auto"] != "2025-12-17T19:33:20Z" || got["index"] != "" {
		t.Errorf("running %v", got)
	}
	if !strings.Contains(mustOK(t, "status", "--json"), `"job": "embed"`) {
		t.Error("embed job missing from the JSON")
	}
}
