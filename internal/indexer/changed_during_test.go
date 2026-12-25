package indexer_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wamra/code-index/internal/extractest"
	"github.com/wamra/code-index/internal/indexer"
)

// ghostExtract is an extractor that sees lib/util.sh after an editor appended
// a function to it: it writes that function to the file, reports it, and (with
// revert) puts the hashed text back before it returns.
func ghostExtract(t *testing.T, root string, revert bool) indexer.ExtractFunc {
	util := filepath.Join(root, "lib", "util.sh")
	golden, err := os.ReadFile(wammybashOut)
	if err != nil {
		t.Fatal(err)
	}
	return func(_ context.Context, _ string, files []string) ([]byte, error) {
		out, err := extractest.Rewrite(golden, root, files)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if f != util {
				continue
			}
			orig, err := os.ReadFile(util)
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(util, append(append([]byte{}, orig...), "\nghost_fn() { :; }\n"...), 0o644); err != nil {
				return nil, err
			}
			name, _ := json.Marshal(util)
			out = append(out, `{"col":1,"endCol":5,"endLine":1,"file":`+string(name)+`,"line":1,"name":"ghost_fn","t":"func"}`+"\n"...)
			if revert {
				if err := os.WriteFile(util, orig, 0o644); err != nil {
					return nil, err
				}
			}
		}
		return out, nil
	}
}

// A file that is edited after the run hashed it and before the extractor read
// it is not stored from that run: the extractor's answer describes a text the
// run did not hash. Putting the hashed text back afterwards must not leave the
// function of the edit in the index.
func TestFileEditedBetweenHashAndExtractIsReadAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		revert bool // the editor puts the text back while the extractor still runs
	}{
		{"reverted after the run", false},
		{"edited and reverted during the extraction", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := copyTree(t, fixtureBash)
			st := openStore(t)
			cfg := bashExecCfg()
			util := filepath.Join(root, "lib", "util.sh")
			orig, err := os.ReadFile(util)
			if err != nil {
				t.Fatal(err)
			}
			res := runOpts(t, st, cfg, indexer.Options{Root: root, Extract: ghostExtract(t, root, tc.revert)})
			if res.Changed != 1 || res.Failed != 0 || res.Indexed != 8 {
				t.Errorf("first run: changed %d, failed %d, indexed %d; want 1, 0, 8", res.Changed, res.Failed, res.Indexed)
			}
			if got := scalar(t, st, `SELECT count(*) FROM symbols WHERE name='ghost_fn'`); got != "0" {
				t.Errorf("ghost_fn symbols after the first run = %s, want 0", got)
			}
			// the editor puts the hashed text back; the catch-up reads the file again
			if err := os.WriteFile(util, orig, 0o644); err != nil {
				t.Fatal(err)
			}
			res = runOpts(t, st, cfg, indexer.Options{Root: root, Extract: goldenExtract(t, root)})
			if res.Changed != 0 || res.Failed != 0 || res.Indexed != 1 {
				t.Errorf("catch-up: changed %d, failed %d, indexed %d; want 0, 0, 1", res.Changed, res.Failed, res.Indexed)
			}
			if got := scalar(t, st, `SELECT count(*) FROM symbols WHERE name='ghost_fn'`); got != "0" {
				t.Errorf("ghost_fn symbols after the catch-up = %s, want 0: the index keeps a function the file does not have", got)
			}
			if got := scalar(t, st, `SELECT count(*) FROM symbols s JOIN files f ON f.id=s.file_id WHERE f.path='lib/util.sh' AND s.name='log'`); got != "1" {
				t.Errorf("log symbols of lib/util.sh after the catch-up = %s, want 1", got)
			}
		})
	}
}

// An index that already has the file keeps its rows of the last good run when
// the file changes under the extractor, and the next run replaces them.
func TestFileEditedDuringExtractKeepsTheOldRowsUntilTheNextRun(t *testing.T) {
	root := copyTree(t, fixtureBash)
	st := openStore(t)
	cfg := bashExecCfg()
	util := filepath.Join(root, "lib", "util.sh")
	runOpts(t, st, cfg, indexer.Options{Root: root, Extract: goldenExtract(t, root)})
	orig, _ := os.ReadFile(util)
	// a real edit, so the next run reads the file again
	if err := os.WriteFile(util, append(append([]byte{}, orig...), "\n# a comment\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	res := runOpts(t, st, cfg, indexer.Options{Root: root, Extract: ghostExtract(t, root, false)})
	if res.Changed != 1 || res.Failed != 0 || res.Indexed != 0 {
		t.Errorf("run during the edit: changed %d, failed %d, indexed %d; want 1, 0, 0", res.Changed, res.Failed, res.Indexed)
	}
	if got := scalar(t, st, `SELECT count(*) FROM symbols s JOIN files f ON f.id=s.file_id WHERE f.path='lib/util.sh' AND s.name='log'`); got != "1" {
		t.Errorf("log symbols of lib/util.sh while the file waits = %s, want 1 (the rows of the last good run)", got)
	}
	if got := scalar(t, st, `SELECT count(*) FROM symbols WHERE name='ghost_fn'`); got != "0" {
		t.Errorf("ghost_fn symbols = %s, want 0", got)
	}
	if len(res.Notes) == 0 {
		t.Errorf("no note says that a file changed while it was indexed")
	}
}
