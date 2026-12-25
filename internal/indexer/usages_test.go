package indexer_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/lsp"
	"github.com/wamra/code-index/internal/store"
)

// usageFixture: Alpha is called at line 8, read at 9 and written at 10; Box is used as a type at 11.
const usageFixture = `function Alpha {
}
class Box {
  function Open {
  }
}
function Beta {
  Alpha
  Gamma = Alpha
  Alpha = 2
  Box
}
`

const usageOpts = "refs,callhier,callstrict,highlight"

// useLines lists the uses edges as "file:line enclosing -> symbol usage [source confidence reason provenance]".
func useLines(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.DB().Query(`SELECT f.path, e.line+1, COALESCE(ss.qualified_name,'(file)'), ds.qualified_name, e.usage, e.source, e.confidence, COALESCE(e.reason,''), e.provenance
		FROM edges e JOIN files f ON f.id=e.file_id LEFT JOIN symbols ss ON ss.id=e.src_symbol_id JOIN symbols ds ON ds.id=e.dst_symbol_id
		WHERE e.kind='uses' ORDER BY f.path, e.line, e.col`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p, s, d, u, src, conf, reason, prov string
		var line int
		if err := rows.Scan(&p, &line, &s, &d, &u, &src, &conf, &reason, &prov); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s:%d %s -> %s %s [%s %s %s %s]", p, line, s, d, u, src, conf, reason, prov))
	}
	return out
}

func usagesCfg(opts string, on bool) config.Config {
	c := fakeCfg(opts, ".ps1")
	c.Index.Usages = &on
	return c
}

func TestUsagesAreStoredAsUsesEdgesWithTheirKind(t *testing.T) {
	root := tree(t, map[string]string{"a.ps1": usageFixture})
	st := openStore(t)
	res := runOpts(t, st, usagesCfg(usageOpts, true), indexer.Options{Root: root})
	if res.Uses != 3 {
		t.Fatalf("uses = %d, result %+v", res.Uses, res)
	}
	// src is the enclosing symbol, dst the referenced one, the site is file:line; the call at line 8 is a calls edge only
	wantLines(t, useLines(t, st),
		"a.ps1:9 Beta -> Alpha read [lsp exact references exact]",
		"a.ps1:10 Beta -> Alpha write [lsp exact references exact]",
		"a.ps1:11 Beta -> Box type [lsp exact references exact]")
	if got := scalar(t, st, `SELECT value FROM meta WHERE key='usages_lang:fake'`); got != "1" {
		t.Errorf("usages_lang = %q", got)
	}
	// the call graph is the one an index without usages has
	off := openStore(t)
	runOpts(t, off, usagesCfg(usageOpts, false), indexer.Options{Root: root})
	wantLines(t, edgeLines(t, st), edgeLines(t, off)...)
	if a, b := scalar(t, st, `SELECT count(*) FROM edges WHERE kind <> 'uses'`), scalar(t, off, `SELECT count(*) FROM edges`); a != b {
		t.Errorf("rows other than uses: %s, without usages: %s", a, b)
	}
	if got := scalar(t, off, `SELECT value FROM meta WHERE key='usages_lang:fake'`); got != "1:off" {
		t.Errorf("usages_lang with usages off = %q", got)
	}
}

func TestUsagesAnIndexMadeWithoutThemGetsThemOnTheNextRunWithoutReindexing(t *testing.T) {
	root := tree(t, map[string]string{"a.ps1": usageFixture})
	st := openStore(t)
	cfg := usagesCfg(usageOpts, true)
	runOpts(t, st, cfg, indexer.Options{Root: root})
	want := useLines(t, st)
	if len(want) != 3 {
		t.Fatalf("setup: %q", want)
	}
	callsBefore := edgeLines(t, st)
	symbolsBefore := scalar(t, st, `SELECT group_concat(id || ':' || qualified_name, ',') FROM (SELECT id, qualified_name FROM symbols ORDER BY id)`)
	// what an index of the previous release looks like: no uses, no key
	if _, err := st.DB().Exec(`DELETE FROM edges WHERE kind='uses'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM meta WHERE key LIKE 'usages_lang:%'`); err != nil {
		t.Fatal(err)
	}
	res := runOpts(t, st, cfg, indexer.Options{Root: root})
	if res.Indexed != 0 || res.Unchanged != 1 || res.EdgeLangs != 1 || res.Uses != 3 {
		t.Fatalf("upgrade run: %+v", res)
	}
	wantLines(t, useLines(t, st), want...)
	wantLines(t, edgeLines(t, st), callsBefore...)
	if got := scalar(t, st, `SELECT group_concat(id || ':' || qualified_name, ',') FROM (SELECT id, qualified_name FROM symbols ORDER BY id)`); got != symbolsBefore {
		t.Errorf("symbols were rewritten:\n%s\nwas\n%s", got, symbolsBefore)
	}
	opens := 0
	counting := func(s lsp.Spec) (*lsp.Client, error) { opens++; return lsp.Start(s) }
	if res := runOpts(t, st, cfg, indexer.Options{Root: root, Open: counting}); res.EdgeLangs != 0 || opens != 0 {
		t.Fatalf("second run: %+v opens=%d", res, opens)
	}
}

func TestUsagesOffRemovesNothingAndStopsRefreshing(t *testing.T) {
	root := tree(t, map[string]string{"a.ps1": usageFixture, "b.ps1": "function Other {\n  Gamma = Alpha\n}\n"})
	st := openStore(t)
	runOpts(t, st, usagesCfg(usageOpts, true), indexer.Options{Root: root})
	before := useLines(t, st)
	if len(before) != 4 {
		t.Fatalf("setup: %q", before)
	}
	// switch off and change a file: the rows of the other file stay, the state says off
	writeFile(t, root, "b.ps1", "function Other {\n  Gamma = Alpha\n  Gamma = Alpha\n}\n")
	runOpts(t, st, usagesCfg(usageOpts, false), indexer.Options{Root: root})
	got := useLines(t, st)
	for _, l := range before {
		if strings.HasPrefix(l, "a.ps1") && !contains(got, l) {
			t.Errorf("row of an unchanged file removed: %s", l)
		}
	}
	if len(got) < 3 {
		t.Errorf("rows after switching off: %q", got)
	}
	if v := scalar(t, st, `SELECT value FROM meta WHERE key='usages_lang:fake'`); v != "1:off" {
		t.Errorf("state %q, want 1:off", v)
	}
	// and no server is asked for references while it stays off
	opens := 0
	counting := func(s lsp.Spec) (*lsp.Client, error) { opens++; return lsp.Start(s) }
	if res := runOpts(t, st, usagesCfg(usageOpts, false), indexer.Options{Root: root, Open: counting}); res.EdgeLangs != 0 || opens != 0 {
		t.Fatalf("run with usages off: %+v opens=%d", res, opens)
	}
	// switching it on again fills them without indexing the files
	res := runOpts(t, st, usagesCfg(usageOpts, true), indexer.Options{Root: root})
	if res.Indexed != 0 || res.Uses != 5 {
		t.Fatalf("switch on: %+v", res)
	}
}

func TestUsagesStageCutIsRecordedAndTheNextRunFinishesIt(t *testing.T) {
	var b strings.Builder
	for _, n := range []string{"A", "B", "C", "D", "E", "F"} {
		fmt.Fprintf(&b, "function %s {\n}\n", n)
	}
	b.WriteString("function Z {\n  Gamma = A\n  Gamma = B\n  Gamma = C\n  Gamma = D\n  Gamma = E\n  Gamma = F\n}\n")
	root := tree(t, map[string]string{"a.ps1": b.String()})
	st := openStore(t)
	res := runOpts(t, st, usagesCfg(usageOpts+",refdelay=150", true), indexer.Options{Root: root, UsageBudget: 500 * time.Millisecond})
	v := scalar(t, st, `SELECT value FROM meta WHERE key='usages_lang:fake'`)
	if !strings.HasPrefix(v, "1:cut ") || res.Uses == 0 || res.Uses >= 6 {
		t.Fatalf("state %q uses %d, want a cut stage with some uses", v, res.Uses)
	}
	// the next ordinary run (no budget) computes them all, files untouched
	res = runOpts(t, st, usagesCfg(usageOpts, true), indexer.Options{Root: root})
	if res.Indexed != 0 || res.Uses != 6 {
		t.Fatalf("next run: %+v", res)
	}
	if v := scalar(t, st, `SELECT value FROM meta WHERE key='usages_lang:fake'`); v != "1" {
		t.Errorf("state %q, want 1", v)
	}
}

func TestUsagesServerWithoutReferencesIsMarkedNoneAndNotAskedAgain(t *testing.T) {
	root := tree(t, map[string]string{"a.ps1": usageFixture})
	st := openStore(t)
	cfg := usagesCfg("callhier", true)
	res := runOpts(t, st, cfg, indexer.Options{Root: root})
	if res.Uses != 0 {
		t.Fatalf("%+v", res)
	}
	if v := scalar(t, st, `SELECT value FROM meta WHERE key='usages_lang:fake'`); v != "1:none" {
		t.Errorf("state %q, want 1:none", v)
	}
	opens := 0
	counting := func(s lsp.Spec) (*lsp.Client, error) { opens++; return lsp.Start(s) }
	if res := runOpts(t, st, cfg, indexer.Options{Root: root, Open: counting}); res.EdgeLangs != 0 || opens != 0 {
		t.Fatalf("second run: %+v opens=%d", res, opens)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func writeFile(t *testing.T, root, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
