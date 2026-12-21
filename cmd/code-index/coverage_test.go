package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDoctorAndStatusReportUncoveredFiles(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e) // a three-file tree: the stock fixture takes ~3.5 s to index
	for name, body := range map[string]string{"a.mjs": "x", "b.mjs": "x", "c.swift": "x", "notes.txt": "x",
		".gitignore": "gen/\n", "gen/d.py": "x"} {
		p := filepath.Join(e.root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustOK(t, "index", "--quiet")
	t.Setenv("CODE_INDEX_TEST_FOUND", "typescript-language-server")
	for _, args := range [][]string{{"doctor"}, {"doctor", "--no-index"}} {
		out := mustOK(t, args...)
		for _, want := range []string{
			"WARN  uncovered      no configured language covers these files, so they have no symbols or call edges (indexed as plain text only: index.text_fallback): .mjs (2), .swift (1)",
			"WARN  server typescript typescript-language-server is on PATH and the repo has .mjs (2)",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%v lacks %q:\n%s", args, want, out)
			}
		}
		if strings.Contains(out, "server swift") || strings.Contains(out, ".py") || strings.Contains(out, ".txt") {
			t.Errorf("%v:\n%s", args, out)
		}
	}
	var doc struct {
		Indexes []struct {
			Detail struct {
				Uncovered map[string]int `json:"uncovered"`
			} `json:"detail"`
		} `json:"indexes"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "status", "--json", "--detail")), &doc); err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{".mjs": 2, ".swift": 1}; !reflect.DeepEqual(doc.Indexes[0].Detail.Uncovered, want) {
		t.Errorf("status uncovered = %v, want %v", doc.Indexes[0].Detail.Uncovered, want)
	}
}
