package indexer_test

import (
	"context"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

func filePaths(t *testing.T, st *store.Store) string {
	t.Helper()
	rows, err := st.DB().Query("SELECT path FROM files ORDER BY path")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		rows.Scan(&p)
		out = append(out, p)
	}
	return strings.Join(out, ",")
}

func hitPaths(t *testing.T, st *store.Store, q string) string {
	t.Helper()
	hits, _, err := search.Run(context.Background(), st, q, search.Opts{Mode: search.ModeFTS, K: 50})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var out []string
	for _, h := range hits {
		if !seen[h.Path] {
			seen[h.Path] = true
			out = append(out, h.Path)
		}
	}
	return strings.Join(out, ",")
}

// Changing index.include or index.ignore makes the next run drop the files that
// no longer match (symbols, chunks, body text and search hits with them) and
// index the ones that newly match.
func TestPatternChangesPruneAndIndex(t *testing.T) {
	root := writeTree(t, map[string]string{
		"src/main.sh":        "# zebra marker in main\nmain_fn() { :; }\n",
		"src/gen/out.sh":     "# zebra marker in generated\n",
		"lib/lib.sh":         "# zebra marker in lib\nlib_fn() { :; }\n",
		"docs/example.sh":    "# zebra marker in docs\n",
		"src/server.pem":     "zebra marker secret\n",
		"src/main_test.sh":   "# zebra marker in test\n",
		"notes.txt":          "zebra marker in notes\n",
		".gitignore":         "",
		"third_party/dep.sh": "# zebra marker third party\n",
	})
	st := openStore(t)
	idx := func(i config.Index) config.Config { return bodyCfg(i, ".sh", ".pem") }

	run(t, st, idx(config.Index{}), root, false)
	all := "docs/example.sh,lib/lib.sh,src/gen/out.sh,src/main.sh,src/main_test.sh,third_party/dep.sh"
	if got := filePaths(t, st); got != all {
		t.Fatalf("first run indexed %s, want %s", got, all)
	}

	// 1. an include list drops everything outside it
	res := run(t, st, idx(config.Index{Include: []string{"src/**", "re:^lib/"}}), root, false)
	if res.Deleted != 2 {
		t.Errorf("deleted %d, want 2 (docs and third_party)", res.Deleted)
	}
	if got, want := filePaths(t, st), "lib/lib.sh,src/gen/out.sh,src/main.sh,src/main_test.sh"; got != want {
		t.Errorf("after include: %s, want %s", got, want)
	}
	if got := hitPaths(t, st, "zebra"); strings.Contains(got, "docs/") || strings.Contains(got, "third_party") || strings.Contains(got, ".pem") || got == "" {
		t.Errorf("search after include returns %q", got)
	}
	if got := bodyPaths(t, st); got != "lib/lib.sh,src/gen/out.sh,src/main.sh,src/main_test.sh" {
		t.Errorf("body text of pruned files is still there: %s", got)
	}

	// 2. a regex ignore added on top drops what it matches
	res = run(t, st, idx(config.Index{Include: []string{"src/**", "re:^lib/"}, Ignore: []string{`re:/gen$`, `re:_test\.sh$`}}), root, false)
	if res.Deleted != 2 {
		t.Errorf("deleted %d, want 2 (gen directory file and the test)", res.Deleted)
	}
	if got, want := filePaths(t, st), "lib/lib.sh,src/main.sh"; got != want {
		t.Errorf("after ignore: %s, want %s", got, want)
	}
	if n := scalar(t, st, "SELECT count(*) FROM symbols s LEFT JOIN files f ON f.id = s.file_id WHERE f.id IS NULL"); n != "0" {
		t.Errorf("%s orphan symbols", n)
	}
	if n := scalar(t, st, "SELECT count(*) FROM body_chunks b LEFT JOIN files f ON f.id = b.file_id WHERE f.id IS NULL"); n != "0" {
		t.Errorf("%s orphan body windows", n)
	}

	// 3. narrowing further, then widening again indexes the files back
	run(t, st, idx(config.Index{Include: []string{"lib/**"}}), root, false)
	if got := filePaths(t, st); got != "lib/lib.sh" {
		t.Errorf("after narrowing: %s", got)
	}
	res = run(t, st, idx(config.Index{Include: []string{"lib/**", `re:^docs/`}}), root, false)
	if got, want := filePaths(t, st), "docs/example.sh,lib/lib.sh"; got != want || res.Indexed != 1 {
		t.Errorf("after widening: %s (indexed %d), want %s", got, res.Indexed, want)
	}

	// 4. dropping the include list indexes everything that is still allowed
	run(t, st, idx(config.Index{}), root, false)
	if got := filePaths(t, st); got != all {
		t.Errorf("after clearing include: %s, want %s", got, all)
	}
	// an include pattern never brings a secret or an ignored file back
	run(t, st, idx(config.Index{Include: []string{"**", `re:\.pem$`}, Ignore: []string{"third_party"}}), root, false)
	if got := filePaths(t, st); strings.Contains(got, ".pem") || strings.Contains(got, "third_party") {
		t.Errorf("include re-added an excluded file: %s", got)
	}
}
