package indexer_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/matrixtest"
	"github.com/wamra/code-index/internal/store"
)

// Steps shared by the incremental matrix and the tests around it.

// fixturePaths are the files of testdata/fixture-ps that belong to the fake language.
var fixturePaths = []string{"Widgets/Widgets.psd1", "Widgets/Widgets.psm1", "bad.ps1", "lib.ps1", "main.ps1"}

// givenIndexedWorkspace copies the PowerShell fixture, adds one file of no
// configured language (notes.txt) and indexes it once.
func givenIndexedWorkspace(t *testing.T) (root string, st *store.Store, cfg config.Config) {
	t.Helper()
	root = copyTree(t, fixturePS)
	givenWorkspaceFile(t, root, "notes.txt", "function Invoke-Note {\n}\n")
	st = openStore(t)
	cfg = fakeCfg("", psExts...)
	if res := run(t, st, cfg, root, false); res.Indexed != len(fixturePaths) || res.Failed != 0 {
		t.Fatalf("first run = %+v, want %d indexed", res, len(fixturePaths))
	}
	return root, st, cfg
}

func givenWorkspaceFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// givenIgnored writes a root .gitignore that names the given files.
func givenIgnored(t *testing.T, root string, rels ...string) {
	t.Helper()
	givenWorkspaceFile(t, root, ".gitignore", strings.Join(rels, "\n")+"\n")
}

const editedBody = "function Invoke-Renamed {\n}\n"

// whenFileChanges applies one kind of change to a file of the workspace and
// returns every name the file has or had (the names an ignore rule must list).
func whenFileChanges(t *testing.T, root, rel, change string) []string {
	t.Helper()
	abs := filepath.Join(root, rel)
	ext := filepath.Ext(rel)
	var err error
	switch change {
	case "unchanged":
	case "touched":
		future := time.Now().Add(time.Hour)
		err = os.Chtimes(abs, future, future)
	case "edited":
		err = os.WriteFile(abs, []byte(editedBody), 0o644)
	case "deleted":
		err = os.Remove(abs)
	case "new":
		givenWorkspaceFile(t, root, "extra"+ext, editedBody)
		return []string{"extra" + ext}
	case "moved":
		err = os.Rename(abs, filepath.Join(root, "moved"+ext))
		if err != nil {
			t.Fatal(err)
		}
		return []string{rel, "moved" + ext}
	default:
		t.Fatalf("unknown change %q", change)
	}
	if err != nil {
		t.Fatal(err)
	}
	return []string{rel}
}

// thenIndexedPaths checks the paths of the files table, in order.
func thenIndexedPaths(t *testing.T, st *store.Store, want []string) {
	t.Helper()
	rows, err := st.DB().Query(`SELECT path FROM files ORDER BY path`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		got = append(got, p)
	}
	want = append([]string(nil), want...)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("indexed paths = %v, want %v", got, want)
	}
}

// incrementalWant is what the second run must report and leave behind.
type incrementalWant struct {
	scanned, indexed, unchanged, deleted int
	paths                                []string // the files table afterwards
	renamed                              bool     // the symbol of editedBody is indexed
}

// expectedIncremental is the oracle of the matrix, from the comments of Run
// and Result: Scanned counts "files of configured languages found"; a file is
// "unchanged, or needs indexing" by its content, so a new modification time
// alone is not a change; files that "vanished, became ignored, or lost their
// language" are dropped. A moved file is one file gone and one file found.
func expectedIncremental(change, ignored string) incrementalWant {
	n := len(fixturePaths)
	same := incrementalWant{scanned: n, unchanged: n, paths: fixturePaths}
	without := func(drop string) []string {
		var out []string
		for _, p := range fixturePaths {
			if p != drop {
				out = append(out, p)
			}
		}
		return out
	}
	gone := incrementalWant{scanned: n - 1, unchanged: n - 1, deleted: 1, paths: without("lib.ps1")}
	if ignored == "yes" {
		if change == "new" {
			return same // never indexed, and not found now
		}
		return gone
	}
	switch change {
	case "unchanged", "touched":
		return same
	case "edited":
		return incrementalWant{scanned: n, indexed: 1, unchanged: n - 1, paths: fixturePaths, renamed: true}
	case "deleted":
		return gone
	case "new":
		return incrementalWant{scanned: n + 1, indexed: 1, unchanged: n, paths: append(without(""), "extra.ps1"), renamed: true}
	case "moved":
		return incrementalWant{scanned: n, indexed: 1, unchanged: n - 1, deleted: 1, paths: append(without("lib.ps1"), "moved.ps1")}
	}
	panic("no expectation for " + change)
}

// thenIncremental checks the result of a second run and the index it left.
func thenIncremental(t *testing.T, st *store.Store, res indexer.Result, want incrementalWant) {
	t.Helper()
	if res.Scanned != want.scanned || res.Indexed != want.indexed || res.Unchanged != want.unchanged || res.Deleted != want.deleted {
		t.Errorf("scanned/indexed/unchanged/deleted = %d/%d/%d/%d, want %d/%d/%d/%d",
			res.Scanned, res.Indexed, res.Unchanged, res.Deleted, want.scanned, want.indexed, want.unchanged, want.deleted)
	}
	if res.Failed != 0 || len(res.LangErrors) != 0 {
		t.Errorf("failed = %d, language errors = %v", res.Failed, res.LangErrors)
	}
	thenIndexedPaths(t, st, want.paths)
	wantRenamed := "0"
	if want.renamed {
		wantRenamed = "1"
	}
	if n := scalar(t, st, `SELECT count(*) FROM symbols WHERE name='Invoke-Renamed'`); n != wantRenamed {
		t.Errorf("symbols named Invoke-Renamed = %s, want %s", n, wantRenamed)
	}
	// no row may outlive its file, in any table
	for _, q := range []string{
		`SELECT count(*) FROM symbols WHERE file_id NOT IN (SELECT id FROM files)`,
		`SELECT count(*) FROM chunks WHERE file_id NOT IN (SELECT id FROM files)`,
	} {
		if n := scalar(t, st, q); n != "0" {
			t.Errorf("%s = %s", q, n)
		}
	}
	if a, b := scalar(t, st, `SELECT count(*) FROM chunks`), scalar(t, st, `SELECT count(*) FROM chunk_fts`); a != b {
		t.Errorf("chunks %s vs chunk_fts %s", a, b)
	}
}

func TestIncrementalRunMatrix(t *testing.T) {
	// Full: 12 combinations, and the conditions interact (an ignore rule
	// overrides what the change alone would do).
	m := matrixtest.Matrix{
		Name: "incremental run by file change",
		Dims: []matrixtest.Dim{
			{Name: "change", Levels: []string{"unchanged", "touched", "edited", "deleted", "new", "moved"}},
			{Name: "ignored", Levels: []string{"no", "yes"}},
		},
		Strategy: matrixtest.Full,
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		root, st, cfg := givenIndexedWorkspace(t)
		names := whenFileChanges(t, root, "lib.ps1", c.Get("change"))
		if c.Is("ignored", "yes") {
			givenIgnored(t, root, names...)
		}

		res := run(t, st, cfg, root, false)

		thenIncremental(t, st, res, expectedIncremental(c.Get("change"), c.Get("ignored")))
	})
}

// A file of no configured language is never a candidate: whatever happens to
// it, and whether or not it is ignored, the second run finds nothing to do.
func TestFilesOfNoConfiguredLanguageAreLeftAlone(t *testing.T) {
	nothing := incrementalWant{scanned: len(fixturePaths), unchanged: len(fixturePaths), paths: fixturePaths}
	for _, change := range []string{"edited", "deleted", "new", "moved"} {
		t.Run(change, func(t *testing.T) {
			root, st, cfg := givenIndexedWorkspace(t)
			names := whenFileChanges(t, root, "notes.txt", change)
			thenIncremental(t, st, run(t, st, cfg, root, false), nothing)
			givenIgnored(t, root, names...)
			thenIncremental(t, st, run(t, st, cfg, root, false), nothing)
		})
	}
}

// A forced run re-indexes every file, changed or not.
func TestForcedRunReindexesEveryFile(t *testing.T) {
	root, st, cfg := givenIndexedWorkspace(t)
	res := run(t, st, cfg, root, true)
	if res.Indexed != len(fixturePaths) || res.Unchanged != 0 || res.Deleted != 0 {
		t.Fatalf("forced run = %+v", res)
	}
	thenIndexedPaths(t, st, fixturePaths)
}

// A file with a NUL byte in its first 8 KiB is binary: counted, never indexed.
// A NUL byte further in does not make a file binary.
func TestBinaryFilesAreCountedNotIndexed(t *testing.T) {
	root, st, cfg := givenIndexedWorkspace(t)
	givenWorkspaceFile(t, root, "blob.ps1", "function Invoke-Blob {\n}\n\x00\x01\x02")
	givenWorkspaceFile(t, root, "late.ps1", "function Invoke-Late {\n}\n"+strings.Repeat("# padding\n", 900)+"\x00")

	res := run(t, st, cfg, root, false)

	if res.Binary != 1 || res.Indexed != 1 || res.Scanned != len(fixturePaths)+2 || res.Failed != 0 {
		t.Fatalf("result = %+v, want 1 binary and 1 indexed of %d scanned", res, len(fixturePaths)+2)
	}
	thenIndexedPaths(t, st, append(append([]string(nil), fixturePaths...), "late.ps1"))
	if n := scalar(t, st, `SELECT count(*) FROM symbols WHERE name='Invoke-Blob'`); n != "0" {
		t.Errorf("symbols of the binary file = %s", n)
	}
}

// One database indexes one workspace.
func TestRunRefusesAnotherRoot(t *testing.T) {
	root, st, cfg := givenIndexedWorkspace(t)
	other := copyTree(t, fixturePS)

	_, err := indexer.Run(context.Background(), st, cfg, indexer.Options{Root: other, Log: io.Discard, EmptyRetryDelays: fast})

	if err == nil || err.Error() != "this database indexes "+root+", not "+other {
		t.Fatalf("err = %v", err)
	}
	thenIndexedPaths(t, st, fixturePaths)
	if got := scalar(t, st, `SELECT value FROM meta WHERE key='root'`); got != root {
		t.Errorf("meta root = %q, want %q", got, root)
	}
}

// Edges skipped by --no-edges are owed: the next run computes them without
// indexing a file again.
func TestEdgesOwedAfterNoEdgesAreComputedByTheNextRun(t *testing.T) {
	root := copyTree(t, fixturePS)
	st := openStore(t)
	cfg := fakeCfg("refs", psExts...)
	edgesMeta := func() string { return scalar(t, st, `SELECT value FROM meta WHERE key='edges_lang:fake'`) }

	res, err := indexer.Run(context.Background(), st, cfg, indexer.Options{Root: root, NoEdges: true, Log: io.Discard, EmptyRetryDelays: fast})
	if err != nil || res.Indexed != len(fixturePaths) || res.EdgeLangs != 0 || res.Edges != 0 {
		t.Fatalf("run without edges = %+v, %v", res, err)
	}
	if got := edgesMeta(); got != "" || scalar(t, st, `SELECT count(*) FROM edges`) != "0" {
		t.Fatalf("after --no-edges: marker %q, want empty (owed) and no edge stored", got)
	}

	res = run(t, st, cfg, root, false)
	if res.Unchanged != len(fixturePaths) || res.Indexed != 0 || res.EdgeLangs != 1 || res.Edges == 0 {
		t.Fatalf("run that owes edges = %+v, want the edges of one language and no file indexed", res)
	}
	if got := scalar(t, st, `SELECT count(*) FROM edges`); got != strconv.Itoa(res.Edges) || edgesMeta() == "" {
		t.Errorf("%s edge(s) stored for %d reported, marker %q; want them equal and a fingerprint", got, res.Edges, edgesMeta())
	}
	// nothing is owed afterwards
	if res = run(t, st, cfg, root, false); res.EdgeLangs != 0 || res.Edges != 0 || res.Unchanged != len(fixturePaths) {
		t.Errorf("a run with nothing to do = %+v", res)
	}
}

// A language server that cannot start when no file needs indexing fails no
// file: the run leaves the index as it is and notes that the LSP edges were
// skipped (extractors/README.md, the table of notes).
func TestMissingServerWithNothingToIndexIsANote(t *testing.T) {
	// indexed without edges, so that the language owes edges and nothing else:
	// a marker of another configuration would make every file due again
	root := copyTree(t, fixturePS)
	st := openStore(t)
	if res, err := indexer.Run(context.Background(), st, fakeCfg("", psExts...), indexer.Options{Root: root, NoEdges: true, Log: io.Discard, EmptyRetryDelays: fast}); err != nil || res.Indexed != len(fixturePaths) {
		t.Fatalf("first run = %+v, %v", res, err)
	}
	broken := config.Config{Languages: map[string]config.Language{
		"fake": {Command: "no-such-language-server-anywhere", Extensions: psExts, LanguageID: "fake", StartupTimeoutS: 20, RequestTimeoutS: 10},
	}}.Resolved()

	res := run(t, st, broken, root, false)

	if res.Unchanged != len(fixturePaths) || res.Indexed != 0 || res.Failed != 0 || len(res.LangErrors) != 0 || len(res.FileErrors) != 0 {
		t.Fatalf("result = %+v, want every file unchanged and none failed", res)
	}
	noted := 0
	for _, n := range res.Notes {
		if strings.HasPrefix(n, "fake: no language server (") && strings.HasSuffix(n, "); LSP edges skipped") && strings.Contains(n, "no-such-language-server-anywhere") {
			noted++
		}
	}
	if noted != 1 {
		t.Errorf("notes = %q, want one that says the LSP edges were skipped and why", res.Notes)
	}
	thenIndexedPaths(t, st, fixturePaths)
	if got := scalar(t, st, `SELECT count(*) FROM files WHERE status='ok'`); got != strconv.Itoa(len(fixturePaths)) {
		t.Errorf("%s file(s) still ok, want all %d", got, len(fixturePaths))
	}
}

// A run that is cancelled returns the context's error and indexes nothing more.
func TestRunStopsWhenCancelled(t *testing.T) {
	root := copyTree(t, fixturePS)
	st := openStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := indexer.Run(ctx, st, fakeCfg("", psExts...), indexer.Options{Root: root, Log: io.Discard, EmptyRetryDelays: fast})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v (result %+v), want the cancellation", err, res)
	}
	if got := scalar(t, st, `SELECT count(*) FROM files WHERE status='ok'`); got != "0" {
		t.Errorf("%s file(s) indexed by a cancelled run", got)
	}
}
