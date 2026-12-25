package indexer_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/lsp"
	"github.com/wamra/code-index/internal/store"
)

const relFixture = `interface Shape {
  function Area {
  }
  function Name {
  }
}
class Rect implements Shape {
  function Area {
  }
  function Name {
  }
}
class Circle implements Shape {
  function Area {
  }
}
class Square extends Rect {
}
function Total {
  Area
}
`

// relationLines lists the type relations as "kind src -> dst [source confidence reason provenance] file:line".
func relationLines(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.DB().Query(`SELECT e.kind, ss.qualified_name, ds.qualified_name, e.source, e.confidence, COALESCE(e.reason,''), e.provenance, f.path, e.line+1
		FROM edges e JOIN files f ON f.id=e.file_id JOIN symbols ss ON ss.id=e.src_symbol_id JOIN symbols ds ON ds.id=e.dst_symbol_id
		WHERE e.kind IN ('implements','extends') ORDER BY e.kind, ss.qualified_name, ds.qualified_name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k, s, d, src, conf, reason, prov, p string
		var line int
		if err := rows.Scan(&k, &s, &d, &src, &conf, &reason, &prov, &p, &line); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s %s -> %s [%s %s %s %s] %s:%d", k, s, d, src, conf, reason, prov, p, line))
	}
	return out
}

func TestTypeRelationsAreStoredAsImplementsAndExtendsEdges(t *testing.T) {
	root := tree(t, map[string]string{"a.ps1": relFixture})
	st := openStore(t)
	res := runOpts(t, st, fakeCfg("refs,callhier,impl,typehier", ".ps1"), indexer.Options{Root: root})
	if res.Relations != 6 {
		t.Fatalf("relations = %d, result %+v", res.Relations, res)
	}
	// src is the implementing type or method, dst the interface or interface method; the edge sits at the name of src;
	// Rect -> Shape found by implementation and by type hierarchy is one implements edge
	wantLines(t, relationLines(t, st),
		"extends Square -> Rect [lsp exact type-hierarchy exact] a.ps1:17",
		"implements Circle -> Shape [lsp exact implementation exact] a.ps1:13",
		"implements Circle.Area -> Shape.Area [lsp exact implementation exact] a.ps1:14",
		"implements Rect -> Shape [lsp exact implementation exact] a.ps1:7",
		"implements Rect.Area -> Shape.Area [lsp exact implementation exact] a.ps1:8",
		"implements Rect.Name -> Shape.Name [lsp exact implementation exact] a.ps1:10")
	// the call edges are what they were without type relations; Relations are not counted in Edges
	calls := edgeLines(t, st)
	if len(calls) != int(res.Edges) {
		t.Errorf("Edges = %d, call edge rows = %d", res.Edges, len(calls))
	}
}

func TestTypeRelationsServerWithoutProvidersWritesNoneAndNoError(t *testing.T) {
	root := tree(t, map[string]string{"a.ps1": relFixture})
	st := openStore(t)
	res := runOpts(t, st, fakeCfg("refs,callhier", ".ps1"), indexer.Options{Root: root})
	if res.Relations != 0 || len(res.LangErrors) != 0 {
		t.Fatalf("result %+v", res)
	}
	if got := scalar(t, st, `SELECT count(*) FROM edges WHERE kind IN ('implements','extends')`); got != "0" {
		t.Errorf("type relation rows = %s", got)
	}
	for _, n := range res.Notes {
		if strings.Contains(n, "type relation") {
			t.Errorf("note %q", n)
		}
	}
}

func TestTypeRelationsAnIndexMadeWithoutThemGetsThemOnTheNextRunWithoutReindexing(t *testing.T) {
	root := tree(t, map[string]string{"a.ps1": relFixture})
	st := openStore(t)
	cfg := fakeCfg("refs,callhier,impl,typehier", ".ps1")
	runOpts(t, st, cfg, indexer.Options{Root: root})
	want := relationLines(t, st)
	if len(want) != 6 {
		t.Fatalf("setup: %q", want)
	}
	callsBefore := edgeLines(t, st)
	symbolsBefore := scalar(t, st, `SELECT group_concat(id || ':' || qualified_name, ',') FROM (SELECT id, qualified_name FROM symbols ORDER BY id)`)
	// what an index of the previous release looks like: no type relations, no relations key
	if _, err := st.DB().Exec(`DELETE FROM edges WHERE kind IN ('implements','extends')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM meta WHERE key LIKE 'relations_lang:%'`); err != nil {
		t.Fatal(err)
	}

	res := runOpts(t, st, cfg, indexer.Options{Root: root})
	if res.Indexed != 0 || res.Unchanged != 1 || res.EdgeLangs != 1 || res.Relations != 6 {
		t.Fatalf("upgrade run: %+v", res)
	}
	wantLines(t, relationLines(t, st), want...)
	wantLines(t, edgeLines(t, st), callsBefore...)
	if got := scalar(t, st, `SELECT group_concat(id || ':' || qualified_name, ',') FROM (SELECT id, qualified_name FROM symbols ORDER BY id)`); got != symbolsBefore {
		t.Errorf("symbols were rewritten:\n%s\nwas\n%s", got, symbolsBefore)
	}

	// once: the next run starts no server
	opens := 0
	counting := func(s lsp.Spec) (*lsp.Client, error) { opens++; return lsp.Start(s) }
	if res := runOpts(t, st, cfg, indexer.Options{Root: root, Open: counting}); res.EdgeLangs != 0 || opens != 0 {
		t.Fatalf("second run: %+v opens=%d", res, opens)
	}
}
