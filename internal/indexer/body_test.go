package indexer_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/store"
)

func bodyCfg(idx config.Index, exts ...string) config.Config {
	c := fakeCfg("", exts...)
	c.Index = idx
	return c.Resolved()
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root, _ = filepath.EvalSymlinks(root)
	return root
}

func bodyPaths(t *testing.T, st *store.Store) string {
	t.Helper()
	rows, err := st.DB().Query("SELECT DISTINCT f.path FROM body_chunks b JOIN files f ON f.id = b.file_id ORDER BY f.path")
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

func TestBodyTextSkipsSecretsIgnoredAndOversizedFiles(t *testing.T) {
	root := writeTree(t, map[string]string{
		".gitignore":        "gen/\n",
		"app.sh":            "# connect with retry and backoff\nconnect --retry 3\n",
		".env":              "TOPSECRET_TOKEN=abc123 retry backoff\n",
		".env.local":        "TOPSECRET_TOKEN=abc123\n",
		"server.pem":        "TOPSECRET_PEM retry\n",
		"tls.key":           "TOPSECRET_KEY\n",
		"credentials.sh":    "TOPSECRET_CRED=1\n",
		".aws/config.sh":    "TOPSECRET_AWS=1\n",
		"gen/out.sh":        "# generated retry backoff\n",
		"huge.sh":           "# over the global cap " + strings.Repeat("x", 3000) + "\n",
		"midsize.sh":        "# over the body cap only " + strings.Repeat("y", 1200) + "\n",
		"node_modules/a.sh": "# vendored\n",
	})
	st := openStore(t)
	cfg := bodyCfg(config.Index{MaxFileSize: 2500, BodyMaxFileSize: 1000}, ".sh", ".env", ".local", ".pem", ".key")
	res := run(t, st, cfg, root, false)
	if res.Failed != 0 {
		t.Fatalf("failed: %v", res.FileErrors)
	}
	if got := bodyPaths(t, st); got != "app.sh" {
		t.Errorf("files with body text = %q, want app.sh only", got)
	}
	if n := scalar(t, st, "SELECT count(*) FROM body_fts WHERE text LIKE '%TOPSECRET%'"); n != "0" {
		t.Errorf("secret text reached body_fts (%s rows)", n)
	}
	// the over-cap file is still an indexed file, without body text and without a marker
	if got := scalar(t, st, "SELECT COALESCE(body_sha,'none') FROM files WHERE path='midsize.sh'"); got != "none" {
		t.Errorf("midsize.sh body_sha = %q", got)
	}
	if got := scalar(t, st, "SELECT count(*) FROM files WHERE path='midsize.sh'"); got != "1" {
		t.Errorf("midsize.sh is not an indexed file")
	}
	run(t, st, cfg, root, true)
	if got := bodyPaths(t, st); got != "app.sh" {
		t.Errorf("after --force: %q", got)
	}
}

// chunkSnapshot is everything an index holds about chunks, symbols and files,
// so a test can show that a step left it alone.
func chunkSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var sb strings.Builder
	rows, err := st.DB().Query("SELECT id, target_kind, target_id, file_id, text_sha256, COALESCE(embedded_at,''), COALESCE(summary_key,'') FROM chunks ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, tid, fid int64
		var k, sha, emb, key string
		rows.Scan(&id, &k, &tid, &fid, &sha, &emb, &key)
		sb.WriteString(strings.Join([]string{k, sha, emb, key}, "|") + ";")
	}
	rows.Close()
	files, err := st.DB().Query("SELECT id, path, indexed_at, sha256 FROM files ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	for files.Next() {
		var id int64
		var p, at, sha string
		files.Scan(&id, &p, &at, &sha)
		sb.WriteString(p + "@" + at + "@" + sha + ";")
	}
	files.Close()
	return sb.String() + scalar(t, st, "SELECT group_concat(id) FROM chunks") + "/" + scalar(t, st, "SELECT count(*) FROM symbols")
}

func TestBodyFillsAnExistingIndexWithoutReindexing(t *testing.T) {
	root := copyTree(t, fixturePS)
	st := openStore(t)
	off := false
	cfgOff := bodyCfg(config.Index{BodySearch: &off}, psExts...)
	if res := run(t, st, cfgOff, root, false); res.Indexed != 5 || res.BodyFilled != 0 {
		t.Fatalf("first run: %+v", res)
	}
	if n := scalar(t, st, "SELECT count(*) FROM body_chunks"); n != "0" {
		t.Fatalf("body rows with body search off: %s", n)
	}
	before := chunkSnapshot(t, st)

	cfgOn := bodyCfg(config.Index{}, psExts...)
	res := run(t, st, cfgOn, root, false)
	if res.Indexed != 0 || res.Unchanged != 5 || res.BodyFilled != 5 {
		t.Fatalf("filling run: indexed %d unchanged %d filled %d", res.Indexed, res.Unchanged, res.BodyFilled)
	}
	if got := chunkSnapshot(t, st); got != before {
		t.Errorf("filling the body text touched the chunks or files:\nbefore %s\nafter  %s", before, got)
	}
	if n := scalar(t, st, "SELECT count(*) FROM body_chunks"); n == "0" {
		t.Fatal("no body windows were stored")
	}
	if a, b := scalar(t, st, "SELECT count(*) FROM body_chunks"), scalar(t, st, "SELECT count(*) FROM body_fts"); a != b {
		t.Errorf("body_chunks %s vs body_fts %s", a, b)
	}
	if n := scalar(t, st, "SELECT count(*) FROM body_fts WHERE body_fts MATCH 'unterminated'"); n != "1" {
		t.Errorf("literal from bad.ps1 found %s times", n)
	}
	if res := run(t, st, cfgOn, root, false); res.BodyFilled != 0 || res.Indexed != 0 {
		t.Errorf("third run: %+v", res)
	}

	// a change to one file replaces its windows; a deleted file leaves none behind
	os.WriteFile(filepath.Join(root, "lib.ps1"), []byte("# Dot-sourced by main.ps1.\n# brandnewmarker here\nfunction Invoke-Helper {\n}\n"), 0o644)
	os.Remove(filepath.Join(root, "bad.ps1"))
	res = run(t, st, cfgOn, root, false)
	if res.Indexed != 1 || res.Deleted != 1 {
		t.Fatalf("change run: %+v", res)
	}
	if n := scalar(t, st, "SELECT count(*) FROM body_fts WHERE body_fts MATCH 'brandnewmarker'"); n != "1" {
		t.Errorf("new text not searchable: %s", n)
	}
	if n := scalar(t, st, "SELECT count(*) FROM body_fts WHERE body_fts MATCH 'unterminated'"); n != "0" {
		t.Errorf("deleted file's text still searchable: %s", n)
	}
	if n := scalar(t, st, "SELECT count(*) FROM body_chunks WHERE file_id NOT IN (SELECT id FROM files)"); n != "0" {
		t.Errorf("%s orphan windows", n)
	}
	if a, b := scalar(t, st, "SELECT count(*) FROM body_chunks"), scalar(t, st, "SELECT count(*) FROM body_fts"); a != b {
		t.Errorf("body_chunks %s vs body_fts %s", a, b)
	}

	// switching it off removes the text, switching it on fills it again
	if res = run(t, st, cfgOff, root, false); res.Indexed != 0 {
		t.Errorf("off run: %+v", res)
	}
	if n := scalar(t, st, "SELECT count(*) FROM body_chunks") + scalar(t, st, "SELECT count(*) FROM body_fts"); n != "00" {
		t.Errorf("body text left with body search off: %s", n)
	}
	if res = run(t, st, cfgOn, root, false); res.BodyFilled != 4 {
		t.Errorf("refill: %+v", res)
	}
	// a different window layout (a newer release) starts over
	if err := st.SetMeta(context.Background(), "body_layout", "old"); err != nil {
		t.Fatal(err)
	}
	if res = run(t, st, cfgOn, root, false); res.BodyFilled != 4 || res.Indexed != 0 {
		t.Errorf("layout change: %+v", res)
	}
}

func TestBodySizeCapChangesApplyToIndexedFiles(t *testing.T) {
	root := writeTree(t, map[string]string{"small.sh": "# small retry\n", "bigger.sh": "# bigger retry " + strings.Repeat("z", 600) + "\n"})
	st := openStore(t)
	run(t, st, bodyCfg(config.Index{}, ".sh"), root, false)
	if got := bodyPaths(t, st); got != "bigger.sh,small.sh" {
		t.Fatalf("default cap: %q", got)
	}
	if res := run(t, st, bodyCfg(config.Index{BodyMaxFileSize: 100}, ".sh"), root, false); res.Indexed != 0 {
		t.Fatalf("lowering the cap re-indexed files: %+v", res)
	}
	if got := bodyPaths(t, st); got != "small.sh" {
		t.Errorf("lowered cap: %q", got)
	}
	if res := run(t, st, bodyCfg(config.Index{}, ".sh"), root, false); res.BodyFilled != 1 || res.Indexed != 0 {
		t.Errorf("raised cap: %+v", res)
	}
	if got := bodyPaths(t, st); got != "bigger.sh,small.sh" {
		t.Errorf("raised cap: %q", got)
	}
}

// An index made before body search has no body tables and no files.body_sha;
// Open adds them and the next run fills them.
func TestOldSchemaUpgradesInPlace(t *testing.T) {
	root := copyTree(t, fixturePS)
	path := filepath.Join(t.TempDir(), "db", "index.sqlite")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := bodyCfg(config.Index{}, psExts...)
	run(t, st, cfg, root, false)
	for _, q := range []string{"DROP TABLE body_fts", "DROP TABLE body_chunks", "ALTER TABLE files DROP COLUMN body_sha", "DELETE FROM meta WHERE key = 'body_layout'"} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	before := chunkSnapshot(t, st)
	st.Close()

	st, err = store.Open(path)
	if err != nil {
		t.Fatalf("open an index without body tables: %v", err)
	}
	defer st.Close()
	if n := scalar(t, st, "SELECT count(*) FROM body_chunks"); n != "0" {
		t.Fatalf("body rows after the upgrade: %s", n)
	}
	res, err := indexer.Run(context.Background(), st, cfg, indexer.Options{Root: root, EmptyRetryDelays: fast})
	if err != nil {
		t.Fatal(err)
	}
	if res.Indexed != 0 || res.BodyFilled != 5 {
		t.Fatalf("run after the upgrade: %+v", res)
	}
	if got := chunkSnapshot(t, st); got != before {
		t.Errorf("the upgrade touched the chunks or files")
	}
}
