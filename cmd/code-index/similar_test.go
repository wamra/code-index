package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

func f32(v ...float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

// fakeVectors gives every chunk of the call-graph fixture a hand-made vector:
// symbols by name and file, everything else (files) far away.
func fakeVectors(t *testing.T, e env) {
	t.Helper()
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.EnsureVec(ctx, 4); err != nil {
		t.Fatal(err)
	}
	want := map[string][]float32{
		"cycle.ps1/Alpha": {1, 0, 0, 0},
		"cycle.ps1/Beta":  {0.9, 0.1, 0, 0},
		"cycle.ps1/Gamma": {0.8, 0.2, 0, 0},
		"cycle.ps1/Delta": {0, 0, 0, 1},
		"cycle.ps1/Lone":  {0, 1, 0, 0},
		"d1.ps1/Dup":      {0.99, 0.01, 0, 0},
		"d2.ps1/Dup":      {0.5, 0.5, 0, 0},
	}
	rows, err := st.DB().Query(`SELECT c.id, CASE WHEN c.target_kind='symbol' THEN f.path || '/' || s.name ELSE '' END
FROM chunks c JOIN files f ON f.id = c.file_id LEFT JOIN symbols s ON c.target_kind='symbol' AND s.id = c.target_id`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		id  int64
		key string
	}
	var all []row
	for rows.Next() {
		var r row
		rows.Scan(&r.id, &r.key)
		all = append(all, r)
	}
	rows.Close()
	for _, r := range all {
		v, ok := want[r.key]
		if !ok {
			v = []float32{0, 0, 1, 0}
		}
		if _, err := st.DB().Exec(`INSERT OR REPLACE INTO chunk_vec(id, embedding, kind, lang) VALUES (?, ?, 'function', 'powershell')`, r.id, f32(v...)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSimilarFindsNearestOutsideItsOwnFile(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	fakeVectors(t, e)

	var doc similarDoc
	if err := json.Unmarshal([]byte(mustOK(t, "similar", "Alpha", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range doc.Hits {
		got = append(got, h.Path+"/"+h.Qualified)
	}
	if strings.Join(got, " ") != "d1.ps1/Dup d2.ps1/Dup" || doc.Chunks != 1 || doc.Schema != "code-similar/1" {
		t.Errorf("similar Alpha: %v (%+v)", got, doc)
	}
	if doc.Hits[0].Score <= doc.Hits[1].Score {
		t.Errorf("not ordered by closeness: %+v", doc.Hits)
	}
	// its own file comes in with --same-file, nearest first, never the symbol itself
	if err := json.Unmarshal([]byte(mustOK(t, "similar", "Alpha", "--same-file", "--k", "3", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, h := range doc.Hits {
		got = append(got, h.Qualified+"@"+h.Path)
	}
	if strings.Join(got, " ") != "Dup@d1.ps1 Beta@cycle.ps1 Gamma@cycle.ps1" || doc.More != 3 {
		t.Errorf("same-file: %v more=%d", got, doc.More)
	}
	// --path and the text form
	out := mustOK(t, "similar", "Alpha", "--path", "d2")
	if !strings.HasPrefix(out, "[") || strings.Count(out, "function Dup") != 1 || !strings.Contains(out, "d2.ps1:1") || strings.Contains(out, "d1.ps1") {
		t.Errorf("--path d2:\n%s", out)
	}
	if out := mustOK(t, "similar", "Alpha", "--k", "1"); !strings.Contains(out, "+1 more") {
		t.Errorf("--k 1 lacks the more line:\n%s", out)
	}
}

func TestSimilarWithoutEmbeddingsAndErrors(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	code, _, errw := cli(t, "similar", "Alpha")
	if code != 1 || !strings.Contains(errw, "no embeddings stored yet") {
		t.Errorf("no embeddings: %d %q", code, errw)
	}
	fakeVectors(t, e)
	if code, _, errw := cli(t, "similar", "Dup"); code != 1 || !strings.Contains(errw, "ambiguous (2 candidates)") {
		t.Errorf("ambiguous: %d %q", code, errw)
	}
	if code, _, errw := cli(t, "similar", "Nope"); code != 1 || !strings.Contains(errw, `no symbol matches "Nope"`) {
		t.Errorf("unknown: %d %q", code, errw)
	}
	if code, _, errw := cli(t, "similar"); code != 2 || !strings.Contains(errw, "usage") {
		t.Errorf("usage: %d %q", code, errw)
	}
}
