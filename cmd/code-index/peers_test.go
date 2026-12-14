package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

// peerEnv is a sandbox for the multi-repo search tests: no language servers,
// the indexes are written straight into the database.
type peerEnv struct {
	home, cfgPath string
	central       map[string]any
}

func newPeerEnv(t *testing.T) *peerEnv {
	t.Helper()
	tmp := realDir(t)
	e := &peerEnv{home: tmp, cfgPath: filepath.Join(tmp, "config.json"), central: map[string]any{}}
	t.Setenv("CODE_INDEX_CONFIG", e.cfgPath)
	t.Setenv("CODE_INDEX_DB", "")
	t.Setenv("CODE_INDEX_PEERS", "")
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(tmp, "claude"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "cache"))
	t.Setenv("LocalAppData", filepath.Join(tmp, "localappdata"))
	e.write(t)
	return e
}

func (e *peerEnv) write(t *testing.T) {
	t.Helper()
	b, _ := json.Marshal(e.central)
	if err := os.WriteFile(e.cfgPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// repo makes a git repo directory named name under a fresh parent and returns its root.
func (e *peerEnv) repo(t *testing.T, name string) string {
	t.Helper()
	root := filepath.Join(realDir(t), name)
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

type seedSym struct{ path, name, text string }

// seed writes an index of root at db (the default location when db is "") with
// one file, symbol and chunk per entry. With vec set the chunks are embedded by
// the fake embedder under that fingerprint.
func seed(t *testing.T, root, db string, syms []seedSym, vecFP string) {
	t.Helper()
	if db == "" {
		db = filepath.Join(root, ".index", "code.db")
	}
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.SetMeta(ctx, "root", root); err != nil {
		t.Fatal(err)
	}
	if vecFP != "" {
		if err := st.EnsureVec(ctx, 64); err != nil {
			t.Fatal(err)
		}
		if err := st.SetMeta(ctx, "embed_fingerprint", vecFP); err != nil {
			t.Fatal(err)
		}
	}
	d := st.DB()
	for _, s := range syms {
		full := filepath.Join(root, filepath.FromSlash(s.path))
		os.MkdirAll(filepath.Dir(full), 0o755)
		body := []byte(s.text)
		if err := os.WriteFile(full, body, 0o644); err != nil {
			t.Fatal(err)
		}
		fi, _ := os.Stat(full)
		sum := sha256.Sum256(body)
		res, err := d.Exec(`INSERT INTO files(path, lang, sha256, mtime, size, status) VALUES (?, 'go', ?, ?, ?, 'ok')`, s.path, hex.EncodeToString(sum[:]), fi.ModTime().UnixNano(), fi.Size())
		if err != nil {
			t.Fatal(err)
		}
		fid, _ := res.LastInsertId()
		res, err = d.Exec(`INSERT INTO symbols(file_id, name, qualified_name, kind, start_line) VALUES (?, ?, ?, 'function', 0)`, fid, s.name, s.name)
		if err != nil {
			t.Fatal(err)
		}
		sid, _ := res.LastInsertId()
		d.Exec(`INSERT INTO name_fts(rowid, name, qualified_name, path) VALUES (?, ?, ?, ?)`, sid, s.name, s.name, s.path)
		res, err = d.Exec(`INSERT INTO chunks(target_kind, target_id, file_id, text, text_sha256) VALUES ('symbol', ?, ?, ?, 'x')`, sid, fid, s.text)
		if err != nil {
			t.Fatal(err)
		}
		cid, _ := res.LastInsertId()
		if _, err := d.Exec(`INSERT INTO chunk_fts(rowid, text) VALUES (?, ?)`, cid, s.text); err != nil {
			t.Fatal(err)
		}
		if vecFP != "" {
			if _, err := d.Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?, ?, 'function', 'go')`, cid, embed.VecBytes(embedtest.Vector(s.text, 64))); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Exec(`UPDATE chunks SET embedded_at = '2026-01-01T00:00:00Z', embed_fingerprint = ? WHERE id = ?`, vecFP, cid); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// widgets: n symbols of the repo whose text mentions "widget" with decreasing weight.
func widgets(prefix string, n int) []seedSym {
	var out []seedSym
	for i := 1; i <= n; i++ {
		out = append(out, seedSym{
			path: fmt.Sprintf("src/%s%d.go", prefix, i),
			name: fmt.Sprintf("%sWidget%d", prefix, i),
			text: strings.Repeat("widget ", n-i+1) + "helper code for " + prefix,
		})
	}
	return out
}

type jsonHit struct {
	Path      string  `json:"path"`
	Qualified string  `json:"qualified_name"`
	Repo      *string `json:"repo"`
	Root      *string `json:"root"`
	Score     float64 `json:"score"`
}

type jsonOut struct {
	Hits  []jsonHit `json:"hits"`
	Route string    `json:"route"`
	Repos []struct {
		Repo string `json:"repo"`
		Root string `json:"root"`
	} `json:"repos"`
}

func searchAt(t *testing.T, root string, args ...string) (jsonOut, string, string) {
	t.Helper()
	t.Chdir(root)
	code, out, errw := cli(t, append([]string{"search", "widget", "--mode", "fts", "--json"}, args...)...)
	if code != 0 {
		t.Fatalf("search %v: exit %d\n%s\n%s", args, code, out, errw)
	}
	var r jsonOut
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return r, out, errw
}

func quals(h []jsonHit) []string {
	var q []string
	for _, x := range h {
		q = append(q, x.Qualified)
	}
	return q
}

func TestSearchWithoutPeersIsUnchanged(t *testing.T) {
	e := newPeerEnv(t)
	cur, peer := e.repo(t, "cur"), e.repo(t, "peer")
	seed(t, cur, "", widgets("A", 3), "")
	seed(t, peer, "", widgets("B", 3), "")
	e.central["paths"] = map[string]any{"peers": []string{peer}}
	e.write(t)
	r, raw, errw := searchAt(t, cur)
	if len(r.Hits) != 3 || errw != "" || strings.Contains(raw, `"repo"`) || strings.Contains(raw, `"root"`) || strings.Contains(raw, `"repos"`) {
		t.Fatalf("a configured peer must not matter without --peers:\n%s\n%s", raw, errw)
	}
	for _, h := range r.Hits {
		if !strings.HasPrefix(h.Qualified, "A") {
			t.Errorf("hit %s from another repo", h.Qualified)
		}
	}
}

func TestPeersMergeByRankFusion(t *testing.T) {
	e := newPeerEnv(t)
	cur, p1, p2 := e.repo(t, "cur"), e.repo(t, "beta"), e.repo(t, "gamma")
	seed(t, cur, "", widgets("A", 3), "")
	seed(t, p1, "", widgets("B", 3), "")
	seed(t, p2, "", widgets("C", 3), "")
	e.central["paths"] = map[string]any{"peers": []string{p2, p1}}
	e.write(t)

	own := func(root string) []string {
		r, _, _ := searchAt(t, root)
		return quals(r.Hits)
	}
	a, b, c := own(cur), own(p1), own(p2)

	// every repo's best hit, then every repo's second; ties go to the current
	// repo, then the peers in path order (the parents differ, so sort by
	// canonical path rather than by name)
	r, _, errw := searchAt(t, cur, "--peers")
	if errw != "" {
		t.Errorf("stderr: %s", errw)
	}
	if len(r.Hits) != 9 {
		t.Fatalf("%d hits, want 9: %v", len(r.Hits), quals(r.Hits))
	}
	for i, h := range r.Hits {
		if h.Repo == nil || h.Root == nil || *h.Repo == "" {
			t.Fatalf("hit %d lacks repo/root: %+v", i, h)
		}
	}
	for rank := 0; rank < 3; rank++ {
		group := r.Hits[rank*3 : rank*3+3]
		want := map[string]bool{a[rank]: true, b[rank]: true, c[rank]: true}
		for _, h := range group {
			if !want[h.Qualified] {
				t.Errorf("rank %d group holds %s, want one of %v", rank, h.Qualified, want)
			}
		}
		if group[0].Qualified != a[rank] {
			t.Errorf("rank %d: the current repo must lead a tie, got %s", rank, group[0].Qualified)
		}
		if group[0].Score != group[1].Score || group[1].Score != group[2].Score {
			t.Errorf("same rank must give the same fused score: %+v", group)
		}
	}
	if !(r.Hits[0].Score > r.Hits[3].Score) {
		t.Error("scores must fall with rank")
	}
	if *r.Hits[0].Repo != "cur" || *r.Hits[0].Root != cur {
		t.Errorf("label/root of the current repo: %v %v", *r.Hits[0].Repo, *r.Hits[0].Root)
	}
	if len(r.Repos) != 3 || !strings.HasPrefix(r.Route, "rank fusion over 3 repos") {
		t.Errorf("route %q repos %v", r.Route, r.Repos)
	}

	// deterministic: the same call again, the peers given in another order, and
	// the same peers from --peer instead of the config, all give one list
	_, first, _ := searchAt(t, cur, "--peers")
	_, again, _ := searchAt(t, cur, "--peers")
	if first != again {
		t.Error("two identical searches differ")
	}
	e.central["paths"] = map[string]any{"peers": []string{p1, p2}}
	e.write(t)
	_, swapped, _ := searchAt(t, cur, "--peers")
	if swapped != first {
		t.Error("the order of paths.peers changed the merged list")
	}
	e.central["paths"] = map[string]any{}
	e.write(t)
	_, byFlag, _ := searchAt(t, cur, "--peer", p2, "--peer", p1)
	if byFlag != first {
		t.Error("--peer must give the same list as paths.peers")
	}

	// --k applies to the merged list
	r, _, _ = searchAt(t, cur, "--peer", p1, "--peer", p2, "--k", "4")
	if len(r.Hits) != 4 {
		t.Errorf("--k 4 gave %d hits", len(r.Hits))
	}
}

func TestPeerTextOutputNamesTheRepo(t *testing.T) {
	e := newPeerEnv(t)
	cur, peer := e.repo(t, "cur"), e.repo(t, "peer")
	seed(t, cur, "", widgets("A", 1), "")
	seed(t, peer, "", widgets("B", 1), "")
	t.Chdir(cur)
	out := mustOK(t, "search", "widget", "--mode", "fts", "--peer", peer)
	if !strings.Contains(out, "src/A1.go:1  (repo: cur)") || !strings.Contains(out, "src/B1.go:1  (repo: peer)") || !strings.Contains(out, "route: rank fusion over 2 repos") {
		t.Errorf("text output:\n%s", out)
	}
	// one repo: the output of today
	out = mustOK(t, "search", "widget", "--mode", "fts")
	if strings.Contains(out, "repo:") || strings.Contains(out, "rank fusion") {
		t.Errorf("single repo output changed:\n%s", out)
	}
}

func TestRepoLabels(t *testing.T) {
	sep := string(filepath.Separator)
	abs := func(p string) string { return filepath.Join(realDir(t), filepath.FromSlash(p)) }
	a, b, c := abs("one/proj"), abs("two/proj"), abs("solo")
	got := repoLabels([]string{a, b, c})
	if got[0] == got[1] || got[0] != "one/proj" || got[1] != "two/proj" || got[2] != "solo" {
		t.Errorf("labels = %v", got)
	}
	// the same base two levels up: the label keeps growing until it differs
	x, y := abs("g1/same/proj"), abs("g2/same/proj")
	got = repoLabels([]string{x, y})
	if got[0] != "g1/same/proj" || got[1] != "g2/same/proj" {
		t.Errorf("labels = %v", got)
	}
	if l := repoLabels([]string{filepath.Join(sep, "only")}); l[0] != "only" {
		t.Errorf("label = %v", l)
	}
}

func TestDuplicateBaseNamesAreDisambiguatedInOutput(t *testing.T) {
	e := newPeerEnv(t)
	cur, p1 := e.repo(t, "proj"), e.repo(t, "proj")
	seed(t, cur, "", widgets("A", 1), "")
	seed(t, p1, "", widgets("B", 1), "")
	r, _, _ := searchAt(t, cur, "--peer", p1)
	if len(r.Hits) != 2 || *r.Hits[0].Repo == *r.Hits[1].Repo {
		t.Fatalf("labels must differ: %+v", r.Hits)
	}
	for _, h := range r.Hits {
		if !strings.HasSuffix(*h.Repo, "/proj") || !strings.HasSuffix(filepath.ToSlash(*h.Root), *h.Repo) {
			t.Errorf("label %q does not end the root %q", *h.Repo, *h.Root)
		}
	}
}

func TestMissingAndUnindexedPeersAreSkipped(t *testing.T) {
	e := newPeerEnv(t)
	cur, good := e.repo(t, "cur"), e.repo(t, "good")
	missing := filepath.Join(realDir(t), "gone")
	empty := e.repo(t, "empty") // a repo with no index
	seed(t, cur, "", widgets("A", 2), "")
	seed(t, good, "", widgets("B", 2), "")
	r, _, errw := searchAt(t, cur, "--peer", missing, "--peer", empty, "--peer", good)
	if len(r.Hits) != 4 {
		t.Fatalf("the search must go on with the peers that work: %v", quals(r.Hits))
	}
	if strings.Count(errw, "skipped") != 2 || !strings.Contains(errw, missing+" does not exist") || !strings.Contains(errw, "no index at "+filepath.Join(empty, ".index", "code.db")) {
		t.Errorf("one note per skipped peer:\n%s", errw)
	}
	if exists(filepath.Join(empty, ".index")) || exists(missing) {
		t.Error("a peer's directory was created")
	}

	// every peer skipped: the output is the one of a single repo
	r, raw, errw := searchAt(t, cur, "--peer", missing)
	if len(r.Hits) != 2 || strings.Contains(raw, `"repo"`) || strings.Count(errw, "skipped") != 1 {
		t.Errorf("all peers skipped:\n%s\n%s", raw, errw)
	}
}

// treeSnapshot is every entry under dir with its bytes and mode.
func treeSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if fi.IsDir() {
			out[rel] = "dir"
			return nil
		}
		// a plain read-only open lets SQLite create the -wal and -shm files; the
		// main database and the sources must stay byte for byte the same
		if strings.HasSuffix(p, "-wal") || strings.HasSuffix(p, "-shm") {
			return nil
		}
		b, err := os.ReadFile(p)
		out[rel] = fmt.Sprintf("%d:%x", fi.Size(), sha256.Sum256(b))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPeerIsNeverWritten(t *testing.T) {
	e := newPeerEnv(t)
	cur, peer := e.repo(t, "cur"), e.repo(t, "peer")
	seed(t, cur, "", widgets("A", 2), "")
	seed(t, peer, "", widgets("B", 2), "")

	// a peer with an old layout that the current repo would migrate: .Wammy and code.sqlite
	legacy := e.repo(t, "legacy")
	os.MkdirAll(filepath.Join(legacy, ".Wammy"), 0o755)
	seed(t, legacy, filepath.Join(legacy, ".Wammy", "code.sqlite"), widgets("L", 2), "")
	legacy2 := e.repo(t, "legacy2")
	seed(t, legacy2, filepath.Join(legacy2, ".index", "code.sqlite"), widgets("M", 2), "")

	// a peer with an index in a configured place, found by its own repos entry
	custom := e.repo(t, "custom")
	seed(t, custom, filepath.Join(custom, ".index", "mine.sqlite"), widgets("U", 2), "")
	e.central["repos"] = map[string]any{custom: map[string]any{"paths": map[string]any{"db": "mine.sqlite"}}}
	e.write(t)
	// an old schema
	old := e.repo(t, "old")
	seed(t, old, "", widgets("O", 2), "")
	st, _ := store.Open(filepath.Join(old, ".index", "code.db"))
	st.DB().Exec(`DROP TABLE summaries`)
	st.DB().Exec(`CREATE TABLE summaries (id INTEGER PRIMARY KEY, text TEXT)`)
	st.Close()

	peers := []string{peer, legacy, legacy2, custom, old}
	before := map[string]map[string]string{}
	for _, p := range peers {
		before[p] = treeSnapshot(t, p)
	}
	curDB := filepath.Join(cur, ".index", "code.db")
	// the current repo's CODE_INDEX_DB must not point the peers at its database
	t.Setenv("CODE_INDEX_DB", curDB)
	var args []string
	for _, p := range peers {
		args = append(args, "--peer", p)
	}
	r, _, errw := searchAt(t, cur, args...)
	repos := map[string]bool{}
	for _, h := range r.Hits {
		repos[*h.Repo] = true
	}
	if !repos["cur"] || !repos["peer"] || !repos["custom"] || len(repos) != 3 {
		t.Errorf("repos in the result: %v\n%s", repos, errw)
	}
	for _, name := range []string{"legacy", "legacy2", "old"} {
		if !strings.Contains(errw, "peer "+name+" skipped") {
			t.Errorf("no skip note for %s:\n%s", name, errw)
		}
	}
	if strings.Contains(errw, "peer peer skipped") || strings.Contains(errw, "peer custom skipped") {
		t.Errorf("a good peer was skipped:\n%s", errw)
	}
	for _, p := range peers {
		if after := treeSnapshot(t, p); !reflect.DeepEqual(before[p], after) {
			t.Errorf("peer %s changed:\nbefore %v\nafter  %v", p, before[p], after)
		}
	}
	// no lock or state file in any peer
	for _, p := range peers {
		for _, n := range []string{"index.lock", "auto.lock", "auto.json", "embed.lock", "summarize.lock"} {
			if exists(filepath.Join(p, ".index", n)) {
				t.Errorf("%s appeared in %s", n, p)
			}
		}
	}
}

func TestPeerWithLiveWriterIsReadWithoutNewFiles(t *testing.T) {
	e := newPeerEnv(t)
	cur, peer := e.repo(t, "cur"), e.repo(t, "peer")
	seed(t, cur, "", widgets("A", 1), "")
	seed(t, peer, "", widgets("B", 1), "")
	w, err := store.Open(filepath.Join(peer, ".index", "code.db")) // another process keeps it open
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	names := func() []string {
		es, _ := os.ReadDir(filepath.Join(peer, ".index"))
		var n []string
		for _, x := range es {
			n = append(n, x.Name())
		}
		return n
	}
	before := names()
	r, _, errw := searchAt(t, cur, "--peer", peer)
	if len(r.Hits) != 2 || errw != "" {
		t.Fatalf("hits %v stderr %q", quals(r.Hits), errw)
	}
	if after := names(); !reflect.DeepEqual(before, after) {
		t.Errorf("files before %v after %v", before, after)
	}
}

func TestFingerprintMismatchSearchesPeerWithoutVectors(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := newPeerEnv(t)
	e.central["embed"] = map[string]any{"provider": "ollama", "base_url": srv.URL, "model": "fake", "dims": 64, "doc_prefix": "", "query_prefix": ""}
	t.Setenv("CODE_INDEX_EMBED", "")
	e.write(t)
	fp := provider.Fingerprint("ollama", "fake", 64, "")
	cur, same, other := e.repo(t, "cur"), e.repo(t, "same"), e.repo(t, "other")
	seed(t, cur, "", widgets("A", 2), fp)
	seed(t, same, "", widgets("B", 2), fp)
	seed(t, other, "", widgets("C", 2), provider.Fingerprint("ollama", "someone-else", 64, ""))
	t.Chdir(cur)
	run := func(args ...string) (jsonOut, string) {
		code, out, errw := cli(t, append([]string{"search", "widget helper", "--mode", "hybrid", "--json"}, args...)...)
		if code != 0 {
			t.Fatalf("exit %d\n%s\n%s", code, out, errw)
		}
		var r jsonOut
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatal(err)
		}
		return r, errw
	}
	srv.Requests.Store(0)
	r, errw := run("--peer", same)
	if len(r.Hits) != 4 || errw != "" {
		t.Fatalf("matching fingerprints: %d hits, stderr %q", len(r.Hits), errw)
	}
	if n := srv.Requests.Load(); n != 1 {
		t.Errorf("the query was embedded %d times for two indexes, want once", n)
	}
	if !strings.Contains(r.Route, "cur: hybrid (fts+vector)") || !strings.Contains(r.Route, "same: hybrid (fts+vector)") {
		t.Errorf("route %q", r.Route)
	}

	srv.Requests.Store(0)
	r, errw = run("--peer", same, "--peer", other)
	if len(r.Hits) != 6 {
		t.Fatalf("%d hits", len(r.Hits))
	}
	if !strings.Contains(errw, "peer other: embedded with") || !strings.Contains(errw, "searched without the vector leg") || strings.Contains(errw, "peer same") {
		t.Errorf("stderr:\n%s", errw)
	}
	if n := srv.Requests.Load(); n != 1 {
		t.Errorf("embedded %d times with three indexes, want once", n)
	}
	if !strings.Contains(r.Route, "other: hybrid (fts)") {
		t.Errorf("route %q", r.Route)
	}
}

func TestIncludePeersConfigAndFlags(t *testing.T) {
	e := newPeerEnv(t)
	cur, peer := e.repo(t, "cur"), e.repo(t, "peer")
	seed(t, cur, "", widgets("A", 1), "")
	seed(t, peer, "", widgets("B", 1), "")
	e.central["paths"] = map[string]any{"peers": []string{peer}}
	e.central["search"] = map[string]any{"include_peers": true}
	e.write(t)
	if r, _, _ := searchAt(t, cur); len(r.Hits) != 2 {
		t.Errorf("search.include_peers must search the peers: %v", quals(r.Hits))
	}
	if r, _, _ := searchAt(t, cur, "--peers=false"); len(r.Hits) != 1 {
		t.Errorf("--peers=false must switch it off: %v", quals(r.Hits))
	}
	// an untrusted repo file cannot turn it on
	e.central["search"] = map[string]any{}
	e.write(t)
	writeRepoFile(t, cur, map[string]any{"search": map[string]any{"include_peers": true}, "paths": map[string]any{"peers": []string{peer}}})
	r, _, errw := searchAt(t, cur)
	if len(r.Hits) != 1 {
		t.Errorf("an untrusted repo file turned include_peers on: %v", quals(r.Hits))
	}
	_ = errw
	code, _, errw := cli(t, "config")
	if code != 0 || !strings.Contains(errw, "ignored paths.peers") || !strings.Contains(errw, "ignored search.include_peers") {
		t.Errorf("config must say what it dropped: %d %q", code, errw)
	}
}

func TestConfigShowsResolvedPeers(t *testing.T) {
	e := newPeerEnv(t)
	cur := e.repo(t, "cur")
	t.Chdir(cur)
	e.central["paths"] = map[string]any{"peers": []string{"~/code/alpha"}}
	e.write(t)
	out := mustOK(t, "config")
	var v struct {
		Peers []string `json:"_peers"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(e.home, "code", "alpha")}; !reflect.DeepEqual(v.Peers, want) {
		t.Errorf("_peers = %v, want %v", v.Peers, want)
	}
	other := filepath.Join(realDir(t), "x")
	t.Setenv("CODE_INDEX_PEERS", other+string(os.PathListSeparator)+other)
	out = mustOK(t, "config")
	v.Peers = nil
	json.Unmarshal([]byte(out), &v)
	if !reflect.DeepEqual(v.Peers, []string{other}) {
		t.Errorf("CODE_INDEX_PEERS: _peers = %v", v.Peers)
	}
	// a relative entry is refused
	e.central["paths"] = map[string]any{"peers": []string{"relative/dir"}}
	e.write(t)
	t.Setenv("CODE_INDEX_PEERS", "")
	if code, _, errw := cli(t, "config"); code == 0 || !strings.Contains(errw, "must be an absolute path or start with ~/") {
		t.Errorf("relative peer: %d %q", code, errw)
	}
}

func TestMergeReposTieBreakAndLimit(t *testing.T) {
	h := func(n string) search.Hit { return search.Hit{Qualified: n, Score: 99} }
	res := []repoResult{
		{Label: "a", Hits: []search.Hit{h("a1"), h("a2")}},
		{Label: "b", Hits: []search.Hit{h("b1"), h("b2")}},
	}
	var got []string
	for _, x := range mergeRepos(60, res, 0) {
		got = append(got, x.Qualified)
	}
	if want := []string{"a1", "b1", "a2", "b2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("merge = %v, want %v", got, want)
	}
	if m := mergeRepos(60, res, 3); len(m) != 3 || m[0].RepoScore != 99 || m[0].Score == 99 {
		t.Errorf("limit/scores: %+v", m)
	}
	// raw scores are never compared: a huge score in b does not lift it
	res[1].Hits[0].Score = 1e9
	if m := mergeRepos(60, res, 1); m[0].Qualified != "a1" {
		t.Errorf("a raw score decided the order: %v", m[0].Qualified)
	}
}

func TestOnceEmbedderEmbedsEachQueryOnce(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "ollama", BaseURL: srv.URL, Model: "fake", Dims: 64}.Resolved())
	if err != nil {
		t.Fatal(err)
	}
	o := newOnceEmbedder(e)
	for i := 0; i < 3; i++ {
		if _, err := provider.Query(context.Background(), o, "same words"); err != nil {
			t.Fatal(err)
		}
	}
	if srv.Requests.Load() != 1 {
		t.Errorf("%d requests, want 1", srv.Requests.Load())
	}
	if _, err := provider.Query(context.Background(), o, "other words"); err != nil || srv.Requests.Load() != 2 {
		t.Errorf("a different query must be embedded: %v %d", err, srv.Requests.Load())
	}
	fail := &failingEmbedder{Embedder: e}
	f := newOnceEmbedder(fail)
	for i := 0; i < 2; i++ {
		if _, err := provider.Query(context.Background(), f, "third query"); err == nil {
			t.Fatal("expected the failure")
		}
	}
	if fail.calls != 1 {
		t.Errorf("a failed embedding must not be retried per index: %d calls", fail.calls)
	}
}

type failingEmbedder struct {
	provider.Embedder
	calls int
}

func (f *failingEmbedder) Embed(ctx context.Context, texts []string, prefix string) ([][]float32, error) {
	f.calls++
	return nil, provider.ErrDown
}

func TestEmbedTimeoutFallsBackToFullTextInEveryRepo(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	srv.Delay.Store(int64(400 * 1e6)) // 400 ms, far over the 30 ms the search allows
	e := newPeerEnv(t)
	e.central["embed"] = map[string]any{"provider": "ollama", "base_url": srv.URL, "model": "fake", "dims": 64, "doc_prefix": "", "query_prefix": ""}
	t.Setenv("CODE_INDEX_EMBED", "")
	e.central["search"] = map[string]any{"embed_timeout_ms": 30}
	e.write(t)
	fp := provider.Fingerprint("ollama", "fake", 64, "")
	cur, peer := e.repo(t, "cur"), e.repo(t, "peer")
	seed(t, cur, "", widgets("A", 2), fp)
	seed(t, peer, "", widgets("B", 2), fp)
	t.Chdir(cur)
	for _, mode := range []string{"auto", "hybrid"} {
		code, out, errw := cli(t, "search", "widget helper", "--mode", mode, "--json", "--peer", peer)
		if code != 0 {
			t.Fatalf("%s: exit %d\n%s", mode, code, errw)
		}
		var r jsonOut
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatal(err)
		}
		if len(r.Hits) != 4 || strings.Contains(errw, "skipped") {
			t.Errorf("%s: a slow embedder must not cost the peer its hits: %d hits\n%s", mode, len(r.Hits), errw)
		}
		if !strings.Contains(errw, "peer peer: the embedder timed out") {
			t.Errorf("%s: the peer's note must say why:\n%s", mode, errw)
		}
	}
}

func TestVectorModeSkipsMismatchedPeerWithOneReason(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := newPeerEnv(t)
	e.central["embed"] = map[string]any{"provider": "ollama", "base_url": srv.URL, "model": "fake", "dims": 64, "doc_prefix": "", "query_prefix": ""}
	t.Setenv("CODE_INDEX_EMBED", "")
	e.write(t)
	fp := provider.Fingerprint("ollama", "fake", 64, "")
	cur, other := e.repo(t, "cur"), e.repo(t, "other")
	seed(t, cur, "", widgets("A", 2), fp)
	seed(t, other, "", widgets("C", 2), provider.Fingerprint("ollama", "someone-else", 64, ""))
	t.Chdir(cur)
	code, out, errw := cli(t, "search", "widget helper", "--mode", "vector", "--json", "--peer", other)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errw)
	}
	if strings.Count(errw, "peer other") != 1 || !strings.Contains(errw, "skipped: embedded with") || strings.Contains(errw, "searched without") {
		t.Errorf("one note, with the reason:\n%s", errw)
	}
	if strings.Contains(out, `"repo"`) {
		t.Errorf("only the current repo was searched:\n%s", out)
	}
}

// seedSummaryVector gives the first chunk of the peer at root a summary with a
// vector made under fp, the way `index --embed` leaves it.
func seedSummaryVector(t *testing.T, root, fp, text string) {
	t.Helper()
	st, err := store.Open(filepath.Join(root, ".index", "code.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.EnsureVec(ctx, 64); err != nil {
		t.Fatal(err)
	}
	d := st.DB()
	res, err := d.Exec(`INSERT INTO summaries(content_key, kind, fingerprint, text, status) VALUES ('k1', 'function', 'f', ?, 'ok')`, text)
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := res.LastInsertId()
	if _, err := d.Exec(`UPDATE chunks SET summary_key = 'k1' WHERE id = (SELECT min(id) FROM chunks)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO summary_vec(rowid, embedding) VALUES (?, ?)`, sid, embed.VecBytes(embedtest.Vector(text, 64))); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO summary_embeds(summary_id, content_key, embed_fingerprint, embedded_at) VALUES (?, 'k1', ?, '2026-01-01T00:00:00Z')`, sid, fp); err != nil {
		t.Fatal(err)
	}
}

func TestPeerSummaryVectorLegAndOlderPeers(t *testing.T) {
	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := newPeerEnv(t)
	e.central["embed"] = map[string]any{"provider": "ollama", "base_url": srv.URL, "model": "fake", "dims": 64, "doc_prefix": "", "query_prefix": ""}
	t.Setenv("CODE_INDEX_EMBED", "")
	e.write(t)
	fp := provider.Fingerprint("ollama", "fake", 64, "")
	cur, withSum, noSum, other := e.repo(t, "cur"), e.repo(t, "withsum"), e.repo(t, "nosum"), e.repo(t, "other")
	seed(t, cur, "", widgets("A", 2), fp)
	seed(t, withSum, "", widgets("B", 2), fp)
	seed(t, noSum, "", widgets("C", 2), fp)
	seed(t, other, "", widgets("D", 2), provider.Fingerprint("ollama", "someone-else", 64, ""))
	seedSummaryVector(t, cur, fp, "widget helper summary")
	seedSummaryVector(t, withSum, fp, "widget helper summary")
	seedSummaryVector(t, other, provider.Fingerprint("ollama", "someone-else", 64, ""), "widget helper summary")
	// an index from before summary vectors: neither table exists
	seedSummaryVector(t, noSum, fp, "widget helper summary")
	nst, err := store.Open(filepath.Join(noSum, ".index", "code.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`DROP TABLE summary_vec`, `DROP TABLE summary_embeds`} {
		if _, err := nst.DB().Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	nst.Close()

	before := map[string]map[string]string{}
	for _, p := range []string{withSum, noSum, other} {
		before[p] = treeSnapshot(t, p)
	}
	t.Chdir(cur)
	code, out, errw := cli(t, "search", "widget helper", "--mode", "hybrid", "--json", "--peer", withSum, "--peer", noSum, "--peer", other)
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errw)
	}
	var r jsonOut
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"cur: hybrid (fts+vector+summaries)",
		"withsum: hybrid (fts+vector+summaries)",
		"nosum: hybrid (fts+vector)",
		"other: hybrid (fts)",
	} {
		if !strings.Contains(r.Route, want) {
			t.Errorf("route %q lacks %q", r.Route, want)
		}
	}
	if strings.Contains(r.Route, "nosum: hybrid (fts+vector+summaries)") || strings.Contains(r.Route, "other: hybrid (fts+vector") {
		t.Errorf("route %q", r.Route)
	}
	repos := map[string]int{}
	for _, h := range r.Hits {
		repos[*h.Repo]++
	}
	if repos["nosum"] == 0 || repos["other"] == 0 || repos["withsum"] == 0 {
		t.Errorf("a peer was not searched: %v\n%s", repos, errw)
	}
	if strings.Contains(errw, "nosum") || strings.Contains(errw, "withsum") {
		t.Errorf("unexpected note for a searchable peer:\n%s", errw)
	}
	if !strings.Contains(errw, "peer other: embedded with") {
		t.Errorf("no fingerprint note for other:\n%s", errw)
	}
	// nothing is migrated or written in any peer, and the old one stays old
	for p, b := range before {
		if after := treeSnapshot(t, p); !reflect.DeepEqual(b, after) {
			t.Errorf("peer %s changed:\nbefore %v\nafter  %v", p, b, after)
		}
	}
	ro, err := store.OpenReadOnly(filepath.Join(noSum, ".index", "code.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if store.HasTable(context.Background(), ro.DB(), "summary_embeds") || store.HasTable(context.Background(), ro.DB(), "summary_vec") {
		t.Error("the older peer was migrated")
	}
}
