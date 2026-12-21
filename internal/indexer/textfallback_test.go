package indexer_test

import (
	"os"
	"path/filepath"
	"testing"
)

// A source file no language covers is stored as plain text (lang "text": a
// files row, a file chunk and body windows, no symbols); when a language is
// configured for it later, or removed again, the next run re-indexes it.
func TestUncoveredSourceFilesAreIndexedAsText(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lib, err := os.ReadFile(filepath.Join(fixturePS, "lib.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	write("lib.ps1", string(lib))
	write("E.cs", "class Quokka { void Wibble() { /* zorblax */ } }\n")
	write("notes.txt", "not a source extension")
	write("bin.cs", "a\x00b")

	st := openStore(t)
	cfg := fakeCfg("", ".psm1") // no language reads .ps1 or .cs
	res := run(t, st, cfg, root, false)
	if res.Failed != 0 || res.Indexed != 2 {
		t.Fatalf("first run: %+v", res)
	}
	q := func(q string) string { return scalar(t, st, q) }
	if got := q(`SELECT group_concat(path || ':' || lang, ',') FROM (SELECT path, lang FROM files ORDER BY path)`); got != "E.cs:text,lib.ps1:text" {
		t.Errorf("files = %q", got)
	}
	if got := q(`SELECT count(*) FROM symbols`) + q(`SELECT count(*) FROM edges`); got != "00" {
		t.Errorf("symbols and edges = %q", got)
	}
	if got := q(`SELECT count(*) FROM chunks WHERE target_kind='file'`); got != "2" {
		t.Errorf("file chunks = %s", got)
	}
	if got := q(`SELECT count(*) FROM body_fts WHERE body_fts MATCH 'zorblax'`); got != "1" {
		t.Errorf("body windows with the word = %s", got)
	}
	if res := run(t, st, cfg, root, false); res.Indexed != 0 || res.Unchanged != 2 {
		t.Errorf("second run: %+v", res)
	}

	// a language for .ps1 appears: lib.ps1 is indexed properly, E.cs stays text
	cfg = fakeCfg("", ".ps1")
	res = run(t, st, cfg, root, false)
	if res.Failed != 0 {
		t.Fatalf("run with the language: %+v", res)
	}
	if got := q(`SELECT lang FROM files WHERE path='lib.ps1'`); got != "fake" {
		t.Errorf("lib.ps1 lang = %q", got)
	}
	if n := q(`SELECT count(*) FROM symbols s JOIN files f ON f.id=s.file_id WHERE f.path='lib.ps1'`); n == "0" {
		t.Error("lib.ps1 has no symbols after its language was configured")
	}
	if got := q(`SELECT lang FROM files WHERE path='E.cs'`); got != "text" {
		t.Errorf("E.cs lang = %q", got)
	}

	// and the language goes away again
	run(t, st, fakeCfg("", ".psm1"), root, false)
	if got := q(`SELECT lang FROM files WHERE path='lib.ps1'`); got != "text" {
		t.Errorf("lib.ps1 lang = %q after the language was removed", got)
	}
	if got := q(`SELECT count(*) FROM symbols`); got != "0" {
		t.Errorf("symbols left: %s", got)
	}

	// index.text_fallback false: the text files are dropped
	off := false
	cfg = fakeCfg("", ".psm1")
	cfg.Index.TextFallback = &off
	run(t, st, cfg, root, false)
	if got := q(`SELECT count(*) FROM files`); got != "0" {
		t.Errorf("files with the fallback off = %s", got)
	}
}
