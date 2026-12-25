package indexer_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/imports"
	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/lsp"
	"github.com/wamra/code-index/internal/store"
)

// langCfg is fakeCfg for a language of another name (the import providers are keyed by it).
func langCfg(lang, opts string, exts ...string) config.Config {
	c := fakeCfg(opts, exts...)
	c.Languages = map[string]config.Language{lang: c.Languages["fake"]}
	return c.Resolved()
}

// importLines lists the import edges written by providers as
// "file:line -> target [source confidence provenance reason]".
func importLines(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.DB().Query(`SELECT f.path, e.line+1, e.dst_name, e.source, e.confidence, e.provenance, COALESCE(e.reason,'-')
		FROM edges e JOIN files f ON f.id=e.file_id WHERE e.kind='imports' AND e.source='tool' ORDER BY f.path, e.line, e.dst_name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p, dst, source, conf, prov, reason string
		var line int
		if err := rows.Scan(&p, &line, &dst, &source, &conf, &prov, &reason); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s:%d -> %s [%s %s %s %s]", p, line, dst, source, conf, prov, reason))
	}
	return out
}

func present(string) (string, error) { return "tool", nil }

// goListOf is the `go list -json` output of a module with the packages a and b.
func goListOf(root string) string {
	var b strings.Builder
	for _, p := range []string{"a", "b"} {
		fmt.Fprintf(&b, `{"Dir":%q,"ImportPath":"example.com/fx/%s","Imports":["fmt"]}`+"\n", filepath.Join(root, p), p)
	}
	return b.String()
}

func goFiles() map[string]string {
	return map[string]string{
		"a/a.go": "function A {\n}\nuse pkg:fmt\nuse pkg:example.com/fx/b\nuse pkg:golang.org/x/text/language\n",
		"b/b.go": "function B {\n}\n",
	}
}

func TestImportsGoLinksBecomeEdgesWithExternalMarking(t *testing.T) {
	root := tree(t, goFiles())
	st := openStore(t)
	env := imports.Env{Look: present, Cmd: func(_ context.Context, _, name string, _ ...string) ([]byte, error) {
		return []byte(goListOf(root)), nil
	}}
	res := runOpts(t, st, langCfg("go", "links", ".go"), indexer.Options{Root: root, ImportEnv: env})
	if res.ImportEdges != 3 || res.ImportExternal != 2 || res.ImportLangs != 1 {
		t.Fatalf("result %+v", res)
	}
	wantLines(t, importLines(t, st),
		"a/a.go:3 -> fmt [tool exact exact external]",
		"a/a.go:4 -> b [tool exact exact -]",
		"a/a.go:5 -> golang.org/x/text/language [tool exact exact external]")
	// the import edges are kept apart from the call graph
	if n := scalar(t, st, `SELECT count(*) FROM edges WHERE kind='calls'`); n != "0" {
		t.Errorf("calls = %s", n)
	}
}

func TestImportsToolMissingIsANoteNotAnError(t *testing.T) {
	root := tree(t, goFiles())
	st := openStore(t)
	env := imports.Env{Look: func(string) (string, error) { return "", errors.New("nope") }}
	res := runOpts(t, st, langCfg("go", "links", ".go"), indexer.Options{Root: root, ImportEnv: env})
	if res.ImportEdges != 0 || len(res.LangErrors) != 0 || res.Indexed != 2 {
		t.Fatalf("result %+v", res)
	}
	found := false
	for _, n := range res.Notes {
		if strings.Contains(n, "go: imports: go, gopls not found on PATH") {
			found = true
		}
	}
	if !found {
		t.Errorf("notes %q", res.Notes)
	}
	if got := scalar(t, st, `SELECT count(*) FROM meta WHERE key='imports_lang:go' AND value<>''`); got != "0" {
		t.Errorf("a language without its tool must stay unmarked, got %q", got)
	}
}

func TestImportsAnIndexMadeWithoutThemGetsThemOnTheNextRunWithoutReindexing(t *testing.T) {
	root := tree(t, goFiles())
	st := openStore(t)
	calls := int32(0)
	env := imports.Env{Look: present, Cmd: func(context.Context, string, string, ...string) ([]byte, error) {
		atomic.AddInt32(&calls, 1)
		return []byte(goListOf(root)), nil
	}}
	cfg := langCfg("go", "links", ".go")
	runOpts(t, st, cfg, indexer.Options{Root: root, ImportEnv: env})
	want := importLines(t, st)
	if len(want) != 3 {
		t.Fatalf("setup: %q", want)
	}
	symbolsBefore := scalar(t, st, `SELECT group_concat(id || ':' || qualified_name, ',') FROM (SELECT id, qualified_name FROM symbols ORDER BY id)`)
	// an index of the previous release: no import edges, no marker
	if _, err := st.DB().Exec(`DELETE FROM edges WHERE kind='imports'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM meta WHERE key LIKE 'imports_lang:%'`); err != nil {
		t.Fatal(err)
	}
	res := runOpts(t, st, cfg, indexer.Options{Root: root, ImportEnv: env})
	if res.Indexed != 0 || res.Unchanged != 2 || res.ImportEdges != 3 {
		t.Fatalf("upgrade run: %+v", res)
	}
	wantLines(t, importLines(t, st), want...)
	if got := scalar(t, st, `SELECT group_concat(id || ':' || qualified_name, ',') FROM (SELECT id, qualified_name FROM symbols ORDER BY id)`); got != symbolsBefore {
		t.Errorf("symbols were rewritten")
	}
	// once: the next run starts nothing
	before := atomic.LoadInt32(&calls)
	if res := runOpts(t, st, cfg, indexer.Options{Root: root, ImportEnv: env}); res.ImportLangs != 0 || atomic.LoadInt32(&calls) != before {
		t.Fatalf("second run: %+v, commands %d -> %d", res, before, calls)
	}
}

func TestImportsAFileChangeRefreshesTheLanguage(t *testing.T) {
	root := tree(t, goFiles())
	st := openStore(t)
	env := imports.Env{Look: present, Cmd: func(context.Context, string, string, ...string) ([]byte, error) {
		return []byte(goListOf(root)), nil
	}}
	cfg := langCfg("go", "links", ".go")
	runOpts(t, st, cfg, indexer.Options{Root: root, ImportEnv: env})
	if err := os.WriteFile(filepath.Join(root, "a/a.go"), []byte("function A {\n}\nuse pkg:example.com/fx/b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(root, "a/a.go"), future, future)
	res := runOpts(t, st, cfg, indexer.Options{Root: root, ImportEnv: env})
	if res.Indexed != 1 || res.ImportEdges != 1 {
		t.Fatalf("result %+v", res)
	}
	wantLines(t, importLines(t, st), "a/a.go:3 -> b [tool exact exact -]")
}

func TestImportsSwitchOffAndNoEdgesRunNothing(t *testing.T) {
	root := tree(t, goFiles())
	st := openStore(t)
	called := false
	env := imports.Env{Look: present, Cmd: func(context.Context, string, string, ...string) ([]byte, error) { called = true; return nil, nil }}
	cfg := langCfg("go", "links", ".go")
	off := false
	cfg.Index.Imports = &off
	runOpts(t, st, cfg, indexer.Options{Root: root, ImportEnv: env})
	cfg2 := langCfg("go", "links", ".go")
	runOpts(t, st, cfg2, indexer.Options{Root: root, ImportEnv: env, NoEdges: true, Force: true})
	if called || len(importLines(t, st)) != 0 {
		t.Errorf("a provider ran with imports off / --no-edges (called=%v)", called)
	}
}

func TestImportsAProviderThatRunsTooLongIsStopped(t *testing.T) {
	root := tree(t, goFiles())
	st := openStore(t)
	env := imports.Env{Look: present, Cmd: func(ctx context.Context, _, _ string, _ ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	start := time.Now()
	res := runOpts(t, st, langCfg("go", "links", ".go"), indexer.Options{Root: root, ImportEnv: env, ImportTimeout: 150 * time.Millisecond})
	if time.Since(start) > 10*time.Second || res.ImportEdges != 0 {
		t.Fatalf("took %v, result %+v", time.Since(start), res)
	}
	found := false
	for _, n := range res.Notes {
		if strings.Contains(n, "go: imports:") && strings.Contains(n, "deadline") {
			found = true
		}
	}
	if !found {
		t.Errorf("notes %q", res.Notes)
	}
}

const tscRecorded = `src/server.ts(4,19): error TS2307: Cannot find module 'missing-pkg' or its corresponding type declarations.
src/store.ts
   Imported via './store.ts' from file 'src/server.ts'
node_modules/foo/index.d.ts
   Imported via 'foo' from file 'src/server.ts' with packageId 'foo/index.d.ts@1.0.0'
src/server.ts
   Matched by include pattern 'src' in 'tsconfig.json'
`

func TestImportsTypeScriptFromRecordedTscOutput(t *testing.T) {
	root := tree(t, map[string]string{"tsconfig.json": "{}", "src/server.ts": "function S {\n}\n", "src/store.ts": "function T {\n}\n"})
	st := openStore(t)
	env := imports.Env{Look: present, Cmd: func(_ context.Context, _, name string, args ...string) ([]byte, error) {
		if !strings.Contains(strings.Join(args, " "), "--explainFiles") {
			t.Errorf("args %v", args)
		}
		return []byte(tscRecorded), errors.New("exit status 2") // tsc exits non-zero on diagnostics
	}}
	res := runOpts(t, st, langCfg("typescript", "", ".ts"), indexer.Options{Root: root, ImportEnv: env})
	if res.ImportEdges != 3 || res.ImportExternal != 2 {
		t.Fatalf("result %+v notes %q", res, res.Notes)
	}
	wantLines(t, importLines(t, st),
		"src/server.ts:1 -> foo [tool exact exact external]",
		"src/server.ts:1 -> src/store.ts [tool exact exact -]",
		"src/server.ts:4 -> missing-pkg [tool exact exact external]")
}

func TestImportsTypeScriptWithoutTsconfigIsANote(t *testing.T) {
	root := tree(t, map[string]string{"src/server.ts": "function S {\n}\n"})
	st := openStore(t)
	env := imports.Env{Look: present, Cmd: func(context.Context, string, string, ...string) ([]byte, error) {
		t.Error("tsc must not run")
		return nil, nil
	}}
	res := runOpts(t, st, langCfg("typescript", "", ".ts"), indexer.Options{Root: root, ImportEnv: env})
	if res.ImportEdges != 0 || !strings.Contains(strings.Join(res.Notes, "\n"), "no tsconfig.json") {
		t.Fatalf("result %+v notes %q", res, res.Notes)
	}
}

func TestImportsPythonFromRecordedPyrightOutput(t *testing.T) {
	root := tree(t, map[string]string{"pkg/a.py": "function A {\n}\n", "pkg/b.py": "function B {\n}\n"})
	st := openStore(t)
	rec := "pkg/a.py\n Imports     3 files\n    " + lsp.PathToURI(filepath.Join(root, "pkg", "b.py")) + "\n    file:///opt/x/typeshed-fallback/stubs/requests/requests/__init__.pyi\n    file:///opt/x/typeshed-fallback/stdlib/os/__init__.pyi\n Imported by 0 files\n\n" +
		root + "/pkg/a.py\n  " + root + "/pkg/a.py:5:8 - error: Import \"numpy\" could not be resolved (reportMissingImports)\n"
	env := imports.Env{Look: present, Cmd: func(context.Context, string, string, ...string) ([]byte, error) {
		return []byte(rec), errors.New("exit status 1")
	}}
	res := runOpts(t, st, langCfg("python", "", ".py"), indexer.Options{Root: root, ImportEnv: env})
	if res.ImportEdges != 3 || res.ImportExternal != 2 {
		t.Fatalf("result %+v notes %q", res, res.Notes)
	}
	wantLines(t, importLines(t, st),
		"pkg/a.py:1 -> pkg/b.py [tool exact exact -]",
		"pkg/a.py:1 -> requests [tool exact exact external]",
		"pkg/a.py:5 -> numpy [tool exact exact external]")
}

func TestImportsCNeedsCompileCommandsAndMarksSystemHeaders(t *testing.T) {
	files := map[string]string{"a.c": "function Main {\n}\nuse b.h\nuse /usr/include/stdio.h\n", "b.h": "function B {\n}\n"}
	root := tree(t, files)
	st := openStore(t)
	env := imports.Env{Look: present}
	cfg := langCfg("c", "links", ".c", ".h")
	res := runOpts(t, st, cfg, indexer.Options{Root: root, ImportEnv: env})
	if res.ImportEdges != 0 {
		t.Fatalf("without compile_commands.json: %+v", res)
	}
	if err := os.WriteFile(filepath.Join(root, "compile_commands.json"), []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = runOpts(t, st, cfg, indexer.Options{Root: root, ImportEnv: env})
	if res.ImportEdges != 2 || res.ImportExternal != 1 {
		t.Fatalf("with compile_commands.json: %+v notes %q", res, res.Notes)
	}
	wantLines(t, importLines(t, st),
		"a.c:3 -> b.h [tool exact exact -]",
		"a.c:4 -> /usr/include/stdio.h [tool exact exact external]")
}
