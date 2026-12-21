package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/store"
)

// A path:line that lands on a parameter or variable has no call edges of its
// own; graph climbs to the enclosing callable and says so. Other commands keep
// the symbol they resolve.
func TestGraphClimbsToEnclosingCallable(t *testing.T) {
	e := setupOpts(t, "", "refs")
	graphTree(t, e)
	mustOK(t, "index", e.root, "--quiet")
	st, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Beta spans lines 4-6; x is a parameter-like variable on line 5, a child of Beta
	st.DB().Exec(`INSERT INTO symbols(id, file_id, name, qualified_name, kind, parent_id, start_line, start_col, end_line, end_col, source)
		VALUES (901, (SELECT id FROM files WHERE path='cycle.ps1'), 'x', 'Beta.x', 'variable', (SELECT id FROM symbols WHERE name='Beta'), 4, 2, 4, 7, 'lsp')`)
	// a variable with no callable ancestor stays where it is
	st.DB().Exec(`INSERT INTO symbols(id, file_id, name, qualified_name, kind, start_line, start_col, end_line, end_col, source)
		VALUES (902, (SELECT id FROM files WHERE path='d1.ps1'), 'top', 'top', 'variable', 0, 0, 0, 3, 'lsp')`)
	st.Close()

	code, out, errw := cli(t, "graph", "cycle.ps1:5", "--dir", "out", "--depth", "1")
	if code != 0 || !strings.Contains(out, "resolved Beta.x to enclosing function Beta") || !strings.Contains(out, "function Beta") || !strings.Contains(out, "Gamma") {
		t.Errorf("graph on a variable line: %d\nstdout:\n%s\nstderr:\n%s", code, out, errw)
	}
	var j graphJSON
	if err := json.Unmarshal([]byte(mustOK(t, "graph", "cycle.ps1:5", "--json")), &j); err != nil || j.Target.Name != "Beta" {
		t.Errorf("graph --json target: %v %+v", err, j.Target)
	}

	// the other commands are unchanged: they keep the resolved symbol
	if _, _, errw := cli(t, "callees", "cycle.ps1:5"); strings.Contains(errw, "resolved") {
		t.Errorf("callees must not climb: %q", errw)
	}
	// no callable ancestor: nothing to climb to, no note
	if _, _, errw := cli(t, "graph", "d1.ps1:1"); strings.Contains(errw, "resolved") {
		t.Errorf("no ancestor, no note: %q", errw)
	}
}
