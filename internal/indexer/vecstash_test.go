package indexer_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
)

const vecDims = 32

func testEmbedder(t *testing.T, url, model string) provider.Embedder {
	t.Helper()
	e, err := provider.NewEmbedder(provider.EmbedConfig{
		Provider: provider.Ollama, BaseURL: url, Model: model, Dims: vecDims,
		DocPrefix: provider.Str(""), QueryPrefix: provider.Str(""),
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// drain embeds what is pending and returns how many texts reached the server.
func drain(t *testing.T, st *store.Store, srv *embedtest.Server, model string) int64 {
	t.Helper()
	before := srv.Texts.Load()
	if _, err := embed.Drain(context.Background(), st, testEmbedder(t, srv.URL, model), embed.Opts{}); err != nil {
		t.Fatal(err)
	}
	return srv.Texts.Load() - before
}

func count(t *testing.T, st *store.Store, q string) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// chunkHashes maps a chunk's owner (qualified symbol name, or "file:<path>") to its text hash.
func chunkHashes(t *testing.T, st *store.Store) map[string]string {
	t.Helper()
	rows, err := st.DB().Query(`SELECT COALESCE(s.qualified_name, 'file:' || f.path), c.text_sha256
		FROM chunks c JOIN files f ON f.id = c.file_id LEFT JOIN symbols s ON c.target_kind='symbol' AND s.id = c.target_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, h string
		rows.Scan(&k, &h)
		out[k] = h
	}
	return out
}

// topHit returns the owner of the chunk whose vector is nearest to q.
func topHit(t *testing.T, st *store.Store, q string) string {
	t.Helper()
	near, err := store.Nearest(context.Background(), st.DB(), store.ChunkVecTable, embedtest.Vector(q, vecDims), 1, store.VecFilter{})
	if err != nil || len(near) != 1 {
		t.Fatalf("nearest: %v %v", near, err)
	}
	id := near[0].ID
	var owner string
	if err := st.DB().QueryRow(`SELECT COALESCE(s.qualified_name, 'file:' || f.path)
		FROM chunks c JOIN files f ON f.id = c.file_id LEFT JOIN symbols s ON c.target_kind='symbol' AND s.id = c.target_id WHERE c.id=?`, id).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	return owner
}

// assertVectorsConsistent: every chunk is embedded, chunk_vec holds exactly those rows, no orphans.
func assertVectorsConsistent(t *testing.T, st *store.Store) {
	t.Helper()
	chunks := count(t, st, `SELECT count(*) FROM chunks`)
	embedded := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`)
	vecs := count(t, st, `SELECT count(*) FROM chunk_vec`)
	orphans := count(t, st, `SELECT count(*) FROM chunk_vec WHERE rowid NOT IN (SELECT id FROM chunks)`)
	if embedded != chunks || vecs != embedded || orphans != 0 {
		t.Errorf("chunks=%d embedded=%d chunk_vec rows=%d orphans=%d", chunks, embedded, vecs, orphans)
	}
}

func vecCfg(version string) config.Config { return withExtractor(fakeCfg("refs", ".ps1"), version) }

func vecRun(t *testing.T, st *store.Store, cfg config.Config, root string, force bool) indexer.Result {
	t.Helper()
	return runOpts(t, st, cfg, indexer.Options{Root: root, Force: force, Extract: noExec})
}

func vecTree(t *testing.T) string {
	return tree(t, map[string]string{"a.ps1": srcA, "b.ps1": srcB})
}

func TestForceReindexKeepsVectors(t *testing.T) {
	srv := embedtest.New(vecDims, "m1", "m2")
	defer srv.Close()
	root, st := vecTree(t), openStore(t)
	vecRun(t, st, vecCfg("1"), root, false)
	first := drain(t, st, srv, "m1")
	total := count(t, st, `SELECT count(*) FROM chunks`)
	if first == 0 || int(first) != total {
		t.Fatalf("first embed: %d texts for %d chunks", first, total)
	}
	hit := topHit(t, st, "Beta")
	oldIDs := scalar(t, st, `SELECT group_concat(id) FROM chunks`)

	if res := vecRun(t, st, vecCfg("1"), root, true); res.Indexed != 2 {
		t.Fatalf("--force result: %+v", res)
	}
	if scalar(t, st, `SELECT group_concat(id) FROM chunks`) == oldIDs {
		t.Fatal("the chunks were not rewritten, the test would prove nothing")
	}
	if n := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`); n != 0 {
		t.Errorf("%d chunk(s) pending after the re-index", n)
	}
	if got := drain(t, st, srv, "m1"); got != 0 {
		t.Errorf("second embed sent %d text(s), want 0", got)
	}
	assertVectorsConsistent(t, st)
	if got := topHit(t, st, "Beta"); got != hit {
		t.Errorf("top hit %q, was %q", got, hit)
	}
	if n := count(t, st, `SELECT count(*) FROM chunk_vec c JOIN chunks k ON k.id=c.rowid WHERE k.embed_fingerprint IS NULL`); n != 0 {
		t.Errorf("%d vector(s) without a fingerprint", n)
	}
}

func TestExtractorChangeKeepsVectors(t *testing.T) {
	srv := embedtest.New(vecDims, "m1")
	defer srv.Close()
	root, st := vecTree(t), openStore(t)
	vecRun(t, st, vecCfg("1"), root, false)
	drain(t, st, srv, "m1")
	if res := vecRun(t, st, vecCfg("2"), root, false); res.Indexed != 2 {
		t.Fatalf("version 2 result: %+v", res)
	}
	if got := drain(t, st, srv, "m1"); got != 0 {
		t.Errorf("embed after an extractor change sent %d text(s), want 0", got)
	}
	assertVectorsConsistent(t, st)
}

func TestEditEmbedsOnlyChangedChunks(t *testing.T) {
	srv := embedtest.New(vecDims, "m1")
	defer srv.Close()
	root, st := vecTree(t), openStore(t)
	vecRun(t, st, vecCfg("1"), root, false)
	drain(t, st, srv, "m1")
	before := chunkHashes(t, st)

	// Alpha now also calls Gamma: Alpha's "calls" line and Gamma's "called by" line change
	if err := os.WriteFile(filepath.Join(root, "a.ps1"), []byte("function Alpha {\n  Beta\n  Gamma\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vecRun(t, st, vecCfg("1"), root, false)
	after := chunkHashes(t, st)
	var changed []string
	for k, h := range after {
		if before[k] != h {
			changed = append(changed, k)
		}
	}
	sort.Strings(changed)
	if strings.Join(changed, ",") != "Alpha,Gamma" {
		t.Fatalf("chunks whose text changed: %v", changed)
	}
	if got := drain(t, st, srv, "m1"); got != 2 {
		t.Errorf("embed sent %d text(s), want exactly 2 (Alpha, Gamma)", got)
	}
	assertVectorsConsistent(t, st)
}

func TestEmbedderChangeStillReembedsEverything(t *testing.T) {
	srv := embedtest.New(vecDims, "m1", "m2")
	defer srv.Close()
	root, st := vecTree(t), openStore(t)
	vecRun(t, st, vecCfg("1"), root, false)
	drain(t, st, srv, "m1")
	vecRun(t, st, vecCfg("1"), root, true)
	total := count(t, st, `SELECT count(*) FROM chunks`)
	if got := drain(t, st, srv, "m2"); int(got) != total {
		t.Errorf("a new model embedded %d of %d chunks", got, total)
	}
	assertVectorsConsistent(t, st)
}

func TestDeletedFileLeavesNoVectors(t *testing.T) {
	srv := embedtest.New(vecDims, "m1")
	defer srv.Close()
	root, st := vecTree(t), openStore(t)
	vecRun(t, st, vecCfg("1"), root, false)
	drain(t, st, srv, "m1")
	vecRun(t, st, vecCfg("1"), root, true) // a stash exists after a re-index
	drain(t, st, srv, "m1")
	if err := os.Remove(filepath.Join(root, "b.ps1")); err != nil {
		t.Fatal(err)
	}
	if res := vecRun(t, st, vecCfg("1"), root, false); res.Deleted != 1 {
		t.Fatalf("result: %+v", res)
	}
	drain(t, st, srv, "m1")
	assertVectorsConsistent(t, st)
	if n := count(t, st, `SELECT count(*) FROM chunks c JOIN files f ON f.id=c.file_id WHERE f.path='b.ps1'`); n != 0 {
		t.Errorf("%d chunk(s) of the deleted file", n)
	}
	if n := stashRows(t, st); n != 0 {
		t.Errorf("%d stashed vector row(s) left", n)
	}
}

func stashRows(t *testing.T, st *store.Store) int {
	t.Helper()
	if count(t, st, `SELECT count(*) FROM sqlite_master WHERE name='vec_stash'`) == 0 {
		return 0
	}
	return count(t, st, `SELECT count(*) FROM vec_stash`)
}

// A file that fails during a re-index loses its rows but not its vectors: they
// wait in the stash and come back, without an embedding request, when the file
// indexes again.
func TestFailedFileKeepsItsVectorsForTheRetry(t *testing.T) {
	srv := embedtest.New(vecDims, "m1")
	defer srv.Close()
	root := tree(t, map[string]string{"good.ps1": "function Good {\n}\n", "broken.ps1": "function Broken {\n}\n"})
	st := openStore(t)
	run(t, st, fakeCfg("", ".ps1"), root, false)
	drain(t, st, srv, "m1")

	res := run(t, st, fakeCfg("failpath=broken", ".ps1"), root, true)
	if res.Failed != 1 {
		t.Fatalf("result: %+v", res)
	}
	if got := drain(t, st, srv, "m1"); got != 0 {
		t.Errorf("embed after the partial re-index sent %d text(s), want 0 (good.ps1 is unchanged)", got)
	}
	assertVectorsConsistent(t, st)

	if res := run(t, st, fakeCfg("", ".ps1"), root, false); res.Indexed != 1 || res.Failed != 0 {
		t.Fatalf("retry: %+v", res)
	}
	if got := drain(t, st, srv, "m1"); got != 0 {
		t.Errorf("embed after the retry sent %d text(s), want 0 (broken.ps1 content is unchanged)", got)
	}
	assertVectorsConsistent(t, st)
	if n := stashRows(t, st); n != 0 {
		t.Errorf("%d stashed vector row(s) left after a clean run", n)
	}
}

func TestNoEmbedderNoVectorTables(t *testing.T) {
	root, st := vecTree(t), openStore(t)
	vecRun(t, st, vecCfg("1"), root, false)
	vecRun(t, st, vecCfg("2"), root, false)
	vecRun(t, st, vecCfg("2"), root, true)
	if n := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`); n != count(t, st, `SELECT count(*) FROM chunks`) || n == 0 {
		t.Errorf("pending chunks: %d", n)
	}
	if n := count(t, st, `SELECT count(*) FROM sqlite_master WHERE name='chunk_vec'`); n != 0 {
		t.Errorf("chunk_vec exists without an embedder")
	}
	if n := stashRows(t, st); n != 0 {
		t.Errorf("%d stashed row(s) without an embedder", n)
	}
}

// Alias symbols (made with the edges) and the links lines of their targets are
// rewritten on every edge rebuild; their vectors come back too.
func TestForceReindexKeepsAliasAndLinkVectors(t *testing.T) {
	srv := embedtest.New(vecDims, "m1")
	defer srv.Close()
	root, st := copyTree(t, fixturePS), openStore(t)
	cfg := astCfg("refs")
	o := indexer.Options{Root: root, Extract: astSample(t, root)}
	runOpts(t, st, cfg, o)
	if n := count(t, st, `SELECT count(*) FROM symbols WHERE kind='alias'`); n != 1 {
		t.Fatalf("aliases: %d", n)
	}
	drain(t, st, srv, "m1")
	o.Force = true
	runOpts(t, st, cfg, o)
	if got := drain(t, st, srv, "m1"); got != 0 {
		t.Errorf("embed after --force sent %d text(s), want 0", got)
	}
	assertVectorsConsistent(t, st)
}

// A change elsewhere in the language rebuilds its edges and alias symbols
// without rewriting the other files: the alias chunk keeps its vector.
func TestEdgeRebuildKeepsAliasVectors(t *testing.T) {
	srv := embedtest.New(vecDims, "m1")
	defer srv.Close()
	root, st := copyTree(t, fixturePS), openStore(t)
	cfg := astCfg("refs")
	o := indexer.Options{Root: root, Extract: astSample(t, root)}
	runOpts(t, st, cfg, o)
	drain(t, st, srv, "m1")
	if err := os.WriteFile(filepath.Join(root, "extra.ps1"), []byte("function Extra-Thing {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	aliasID := scalar(t, st, `SELECT c.id FROM chunks c JOIN symbols s ON s.id=c.target_id WHERE c.target_kind='symbol' AND s.kind='alias'`)
	if res := runOpts(t, st, cfg, o); res.Indexed != 1 || res.Aliases != 1 {
		t.Fatalf("result: %+v", res)
	}
	if scalar(t, st, `SELECT c.id FROM chunks c JOIN symbols s ON s.id=c.target_id WHERE c.target_kind='symbol' AND s.kind='alias'`) == aliasID {
		t.Fatal("the alias chunk was not rewritten, the test would prove nothing")
	}
	if got := drain(t, st, srv, "m1"); got != 2 { // Extra-Thing and its file chunk
		t.Errorf("embed sent %d text(s), want 2", got)
	}
	assertVectorsConsistent(t, st)
}
