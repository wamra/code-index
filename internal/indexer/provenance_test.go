package indexer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/indexer"
)

// litExtract is recordsExtract that makes "file" and "to" absolute but leaves "path"
// as written, so a record can carry a relative dotsource or import literal.
// A "path" that starts with "abs:" is made absolute.
func litExtract(t *testing.T, root string, recs ...map[string]any) indexer.ExtractFunc {
	return func(context.Context, string, []string) ([]byte, error) {
		var out bytes.Buffer
		for _, m := range recs {
			c := map[string]any{}
			for k, v := range m {
				if s, ok := v.(string); ok && s != "" {
					switch {
					case k == "file" || k == "to":
						v = filepath.Join(root, filepath.FromSlash(s))
					case k == "path" && strings.HasPrefix(s, "abs:"):
						v = filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(s, "abs:")))
					}
				}
				c[k] = v
			}
			b, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			out.Write(b)
			out.WriteByte('\n')
		}
		return out.Bytes(), nil
	}
}

func provLines(t *testing.T, root string, recs []map[string]any, opts string) []string {
	t.Helper()
	st := openStore(t)
	runOpts(t, st, astCfg(opts), indexer.Options{Root: root, Extract: litExtract(t, root, recs...)})
	rows, err := st.DB().Query(`SELECT e.kind, f.path, e.line+1, e.source, e.confidence, e.provenance
		FROM edges e JOIN files f ON f.id=e.file_id ORDER BY e.kind, f.path, e.line, e.col, e.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var kind, p, source, conf, prov string
		var line int
		if err := rows.Scan(&kind, &p, &line, &source, &conf, &prov); err != nil {
			t.Fatal(err)
		}
		got = append(got, kind+" "+p+":"+itoa(line)+" ["+source+" "+conf+"] "+prov)
	}
	return got
}

// How each way an edge is written maps to a provenance (extractors/README.md 1.7).
func TestEdgeProvenanceOfRecords(t *testing.T) {
	root := tree(t, map[string]string{
		"a.ps1": "function Dup {\n}\nfunction Caller {\n" + strings.Repeat("  Dup\n", 12) + "}\n",
		"b.ps1": dupB,
		"c.ps1": "function Third {\n}\n",
	})
	call := func(line int, extra rec) rec {
		r := rec{"t": "call", "file": "a.ps1", "line": line, "col": 3, "in": "Caller", "name": "Dup"}
		for k, v := range extra {
			r[k] = v
		}
		return r
	}
	got := provLines(t, root, []rec{
		call(4, rec{"to": "b.ps1", "resolution": "exact"}),                               // named definition: exact
		call(5, rec{"to": "b.ps1", "resolution": "candidate"}),                           // named but a guess: inferred
		call(6, rec{"to": "b.ps1", "resolution": "resolved", "reason": "alias"}),         // through an alias: inferred
		call(7, rec{"resolution": "exact"}),                                              // by name only: inferred
		call(8, rec{"to": "b.ps1", "resolution": "exact", "provenance": "inferred"}),     // the record lowers it
		call(9, rec{"to": "b.ps1", "resolution": "candidate", "provenance": "exact"}),    // the record raises a named target
		call(10, rec{"resolution": "exact", "provenance": "exact"}),                      // a name lookup cannot be claimed exact
		call(11, rec{"to": "b.ps1", "resolution": "exact", "provenance": "certain"}),     // unknown value: ignored
		rec{"t": "dynamic", "file": "a.ps1", "line": 12, "col": 1, "expr": "& $x"},       // target unknown: inferred
		rec{"t": "dotsource", "file": "c.ps1", "line": 5, "col": 1, "path": "abs:b.ps1"}, // absolute path: exact
		rec{"t": "dotsource", "file": "c.ps1", "line": 6, "col": 1, "path": "b.ps1"},     // relative literal: inferred
		rec{"t": "import", "file": "c.ps1", "line": 7, "col": 1, "path": "b"},            // module name: inferred
		rec{"t": "dotsource", "file": "c.ps1", "line": 8, "col": 1, "path": "b.ps1", "provenance": "exact"},
		rec{"t": "invoke", "file": "a.ps1", "line": 14, "col": 1, "path": "abs:b.ps1"}, // absolute, exact: exact
		rec{"t": "invoke", "file": "a.ps1", "line": 15, "col": 1, "path": "abs:b.ps1", "resolution": "candidate"},
	}, "")
	want := []string{
		"calls a.ps1:10 [ast exact] inferred",
		"calls a.ps1:11 [ast exact] exact",
		"calls a.ps1:12 [ast dynamic] inferred",
		"calls a.ps1:4 [ast exact] exact",
		"calls a.ps1:5 [ast candidate] inferred",
		"calls a.ps1:6 [ast alias] inferred",
		"calls a.ps1:7 [ast exact] inferred",
		"calls a.ps1:8 [ast exact] inferred",
		"calls a.ps1:9 [ast candidate] exact",
		"dot_sources c.ps1:5 [ast exact] exact",
		"dot_sources c.ps1:6 [ast exact] inferred",
		"dot_sources c.ps1:8 [ast exact] exact",
		"imports c.ps1:7 [ast exact] inferred",
		"invokes a.ps1:14 [ast exact] exact",
		"invokes a.ps1:15 [ast candidate] inferred",
	}
	// the sort above is by text, not by line number: compare as sets
	if strings.Join(sorted(got), "\n") != strings.Join(sorted(want), "\n") {
		t.Errorf("edges:\n%s\nwant:\n%s", strings.Join(sorted(got), "\n"), strings.Join(sorted(want), "\n"))
	}
}

func sorted(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// Alias targets are found by name, so alias_of edges and the calls through an
// alias are inferred; a language server's edges are exact whatever their
// confidence, and merging an LSP edge with a name-only record gives exact.
func TestEdgeProvenanceOfAliasesAndLSP(t *testing.T) {
	root := tree(t, map[string]string{
		"a.ps1": "function Third {\n}\nfunction Caller {\n  Third\n  tg\n}\nSet-Alias tg Third\n",
	})
	recs := []rec{
		{"t": "alias", "file": "a.ps1", "alias": "tg", "target": "Third", "line": 7, "col": 1},
		{"t": "call", "file": "a.ps1", "line": 4, "col": 3, "in": "Caller", "name": "Third", "resolution": "exact"},
		{"t": "call", "file": "a.ps1", "line": 5, "col": 3, "in": "Caller", "name": "tg", "resolution": "exact"},
	}
	got := strings.Join(provLines(t, root, recs, ""), "\n")
	for _, w := range []string{"alias_of a.ps1:7 [ast exact] inferred", "calls a.ps1:5 [ast alias] inferred", "calls a.ps1:4 [ast exact] inferred"} {
		if !strings.Contains(got, w) {
			t.Errorf("edges lack %q:\n%s", w, got)
		}
	}
	// with the fake server answering references: its edge at line 4 is exact, so the merged row is exact
	got = strings.Join(provLines(t, root, recs[:2], "refs"), "\n")
	if !strings.Contains(got, "calls a.ps1:4 [lsp+ast exact] exact") {
		t.Errorf("merged lsp+ast edge:\n%s", got)
	}
	lspOnly := provLines(t, root, nil, "refs")
	if len(lspOnly) == 0 {
		t.Fatal("the fake server gave no edges")
	}
	for _, l := range lspOnly {
		if !strings.HasSuffix(l, "] exact") || !strings.Contains(l, "[lsp candidate]") {
			t.Errorf("an lsp references edge must be exact (confidence stays candidate): %s", l)
		}
	}
}
