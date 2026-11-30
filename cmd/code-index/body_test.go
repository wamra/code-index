package main

import (
	"archive/tar"
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/embedtest"
	"github.com/wamra/code-index/internal/store"
)

func TestSearchKindText(t *testing.T) {
	e := setup(t, "")
	mustOK(t, "index", e.root, "--quiet")

	out := mustOK(t, "search", "--kind", "text", "dynamic call: the target is only known at run time")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if !strings.Contains(lines[0], "text  main.ps1:") || !strings.HasSuffix(lines[len(lines)-1], "route: body") {
		t.Fatalf("output:\n%s", out)
	}
	if !strings.Contains(lines[1], ": # dynamic call: the target is only known at run time") {
		t.Errorf("snippet line:\n%s", out)
	}
	for _, l := range lines {
		if len(l) > 400 {
			t.Errorf("line of %d bytes: %.80s...", len(l), l)
		}
	}

	var res struct {
		Hits  []map[string]any `json:"hits"`
		Route string           `json:"route"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "search", "--kind", "text", "--json", "--k", "2", "the target is only known")), &res); err != nil {
		t.Fatal(err)
	}
	h := res.Hits[0]
	if res.Route != "body" || len(res.Hits) > 2 || h["target_kind"] != "text" || h["path"] != "main.ps1" || h["end_line"] == nil || h["match_line"] == nil || h["snippet"] == nil {
		t.Errorf("json = %+v", res)
	}

	// plain language without --kind: the body leg joins the fusion and the route says so
	out = mustOK(t, "search", "--mode", "fts", "the target is only known at run time")
	if !strings.Contains(out, "text  main.ps1:") || !strings.Contains(out, "route: fts+body") {
		t.Errorf("fts search:\n%s", out)
	}

	// --kind text is in the help text
	if _, _, errw := cli(t, "search", "--help"); !strings.Contains(errw, "text (only body text") {
		t.Errorf("search --help does not describe --kind text:\n%s", errw)
	}
}

func TestBodySearchOffInTheConfig(t *testing.T) {
	e := setup(t, "")
	var cfg map[string]any
	b, _ := os.ReadFile(e.cfgPath)
	json.Unmarshal(b, &cfg)
	cfg["index"] = map[string]any{"body_search": false}
	b, _ = json.Marshal(cfg)
	os.WriteFile(e.cfgPath, b, 0o644)

	mustOK(t, "index", e.root, "--quiet")
	code, _, errw := cli(t, "search", "--kind", "text", "the target is only known")
	if code != 1 || !strings.Contains(errw, "index.body_search") {
		t.Errorf("--kind text with body search off: %d %q", code, errw)
	}
	out := mustOK(t, "search", "--mode", "fts", "the target is only known at run time")
	if strings.Contains(out, "text  ") || strings.Contains(out, "+body") {
		t.Errorf("body leg ran with body search off:\n%s", out)
	}
	if out := mustOK(t, "stats"); !strings.Contains(out, "body text:   0 window(s) in 0 file(s)") {
		t.Errorf("stats:\n%s", out)
	}
	// turning it on fills the index without indexing the files again
	cfg["index"] = map[string]any{}
	b, _ = json.Marshal(cfg)
	os.WriteFile(e.cfgPath, b, 0o644)
	if out := mustOK(t, "index", e.root, "--quiet"); !strings.Contains(out, "indexed 0 ") || !strings.Contains(out, "body text added for 5 unchanged file(s)") {
		t.Errorf("filling run: %s", out)
	}
	if out := mustOK(t, "search", "--kind", "text", "the target is only known"); !strings.Contains(out, "main.ps1") {
		t.Errorf("after filling:\n%s", out)
	}
	if out := mustOK(t, "doctor"); !strings.Contains(out, "ok    body rows") || !strings.Contains(out, "ok    body_fts") {
		t.Errorf("doctor:\n%s", out)
	}
}

// untar extracts a tar stream into dir (regular files and directories only).
func untar(t *testing.T, r io.Reader, dir string) {
	t.Helper()
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, filepath.FromSlash(h.Name))
		switch h.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(p), 0o755)
			f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, os.FileMode(h.Mode)&0o777|0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(f, tr); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
	}
}

func scalarDB(t *testing.T, path, q string) string {
	t.Helper()
	st, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var s sql.NullString
	if err := st.DB().QueryRow(q).Scan(&s); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return s.String
}

// An index built by the v0.7.1 binary (built here from `git archive v0.7.1`) opens
// with this binary; the next index fills the body tables and re-indexes and re-embeds nothing.
// Skipped when git, go or the tag is not available (a shallow clone, an offline module cache).
func TestMigrationFromAV071Index(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("builds the old binary with a Unix toolchain layout")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain")
	}
	repo, _ := filepath.Abs("../..")
	if err := exec.Command(git, "-C", repo, "rev-parse", "--verify", "-q", "v0.7.1^{commit}").Run(); err != nil {
		t.Skip("tag v0.7.1 is not in this clone")
	}
	arch := exec.Command(git, "-C", repo, "archive", "--format=tar", "v0.7.1")
	var tarball bytes.Buffer
	arch.Stdout = &tarball
	if err := arch.Run(); err != nil {
		t.Skipf("git archive: %v", err)
	}
	src := t.TempDir()
	untar(t, &tarball, src)
	oldBin := filepath.Join(t.TempDir(), "code-index-v071")
	build := exec.Command(goBin, "build", "-o", oldBin, "./cmd/code-index")
	build.Dir = src
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("cannot build v0.7.1 here: %v\n%s", err, out)
	}

	srv := embedtest.New(64, "fake")
	defer srv.Close()
	e := setup(t, srv.URL)

	old := exec.Command(oldBin, "index", e.root, "--embed", "--quiet")
	old.Dir = e.root
	old.Env = os.Environ()
	if out, err := old.CombinedOutput(); err != nil {
		t.Fatalf("v0.7.1 index: %v\n%s", err, out)
	}
	if scalarDB(t, e.dbPath, "SELECT count(*) FROM pragma_table_info('files') WHERE name = 'body_sha'") != "0" ||
		scalarDB(t, e.dbPath, "SELECT count(*) FROM sqlite_master WHERE name LIKE 'body_%'") != "0" {
		t.Fatal("the v0.7.1 index already has body tables")
	}
	snapshot := func() string {
		return scalarDB(t, e.dbPath, `SELECT (SELECT group_concat(id || ':' || text_sha256 || ':' || COALESCE(embedded_at,'') || ':' || COALESCE(embed_fingerprint,''), ';') FROM (SELECT * FROM chunks ORDER BY id))
			|| '#' || (SELECT group_concat(path || '@' || indexed_at || '@' || sha256, ';') FROM (SELECT * FROM files ORDER BY id))
			|| '#' || (SELECT count(*) FROM symbols) || '#' || (SELECT count(*) FROM edges)`)
	}
	before := snapshot()
	if scalarDB(t, e.dbPath, "SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'") == "0" {
		t.Fatalf("the v0.7.1 run embedded nothing: %.200s", before)
	}

	// this binary: search works at once (no body leg yet), the next index fills the body tables
	if out := mustOK(t, "search", "--mode", "fts", "returns a widget by name"); !strings.Contains(out, "route: fts\n") {
		t.Errorf("search on the old index:\n%s", out)
	}
	out := mustOK(t, "index", e.root, "--quiet")
	if !strings.Contains(out, "indexed 0 ") || !strings.Contains(out, "unchanged 5") || !strings.Contains(out, "body text added for 5 unchanged file(s)") {
		t.Fatalf("index after the upgrade: %s", out)
	}
	if n := scalarDB(t, e.dbPath, "SELECT count(*) FROM body_chunks"); n == "0" {
		t.Fatal("no body windows after the upgrade")
	}
	if after := snapshot(); after != before {
		t.Errorf("the upgrade changed chunks, files, symbols or edges:\nbefore %.300s\nafter  %.300s", before, after)
	}
	// the embedder was not asked again: nothing is pending and a second index adds nothing
	if got := scalarDB(t, e.dbPath, "SELECT count(*) FROM chunks WHERE embedded_at IS NULL"); got != "0" {
		t.Errorf("%s chunks pending embedding", got)
	}
	if out := mustOK(t, "index", e.root, "--quiet"); strings.Contains(out, "body text added") || !strings.Contains(out, "indexed 0 ") {
		t.Errorf("second index: %s", out)
	}
	if out := mustOK(t, "search", "--kind", "text", "the target is only known at run time"); !strings.Contains(out, "main.ps1") {
		t.Errorf("text search after the upgrade:\n%s", out)
	}
}
