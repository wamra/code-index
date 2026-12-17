package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// status prints the index-status/1 document for the repository it runs in:
// stages with counts, the files changed on disk since indexing, and what needs
// attention with the command that fixes it.
func TestStatusJSON(t *testing.T) {
	e := setupOpts(t, "", "")
	mustOK(t, "index", e.root, "--quiet")
	out := mustOK(t, "status", "--json", "--detail")
	var doc statusDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if doc.Schema != "index-status/1" || doc.Plugin != "code-index" || len(doc.Indexes) != 1 {
		t.Fatalf("envelope: %+v", doc)
	}
	ix := doc.Indexes[0]
	if ix.Kind != "code" || ix.ID != filepath.Base(e.root) || ix.Counts["files"] != 5 || ix.Counts["symbols"] == 0 || ix.SizeBytes == 0 {
		t.Fatalf("index: %+v", ix)
	}
	ids := []string{}
	for _, s := range ix.Stages {
		ids = append(ids, s.ID)
	}
	if strings.Join(ids, ",") != "files,symbols,edges,embedded,summarized" {
		t.Fatalf("stages %v", ids)
	}
	for _, k := range []string{"langs", "symbol_kinds", "edge_conf", "changed"} {
		if _, ok := ix.Detail[k]; !ok {
			t.Errorf("detail lacks %s", k)
		}
	}
	if ix.Counts["files_modified"]+ix.Counts["files_deleted"] != 0 {
		t.Fatalf("fresh index reports changes: %+v", ix.Counts)
	}
	if strings.Contains(mustOK(t, "status", "--json"), `"langs"`) {
		t.Fatal("detail printed without --detail")
	}

	// A modified and a deleted file are counted and raise an attention item.
	addFunc(t, e, "Get-Stale")
	os.Remove(filepath.Join(e.root, "lib.ps1"))
	var after statusDoc
	if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &after); err != nil {
		t.Fatal(err)
	}
	c := after.Indexes[0].Counts
	if c["files_modified"] != 1 || c["files_deleted"] != 1 {
		t.Fatalf("changes: %+v", c)
	}
	found := false
	for _, a := range after.Indexes[0].Attention {
		if strings.Contains(a.Text, "changed on disk") && a.Command == "code-index sweep" && a.Severity == "medium" {
			found = true
		}
	}
	if !found || after.Indexes[0].State == "ok" {
		t.Fatalf("attention %+v state %s", after.Indexes[0].Attention, after.Indexes[0].State)
	}
	if txt := mustOK(t, "status"); !strings.Contains(txt, "Source files") || !strings.Contains(txt, "changed on disk") {
		t.Fatalf("text form:\n%s", txt)
	}
}
