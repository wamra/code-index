package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// The fake claude is this test binary, copied to <dir>/claude(.exe) and put
// alone on PATH. It logs its argv and models the registrations in a state
// file. It is the strict model: add and install refuse a second time. The real
// CLI's behaviour on a repeat is not documented, so the installer must not
// depend on it either way.
const fakeClaudeEnv = "CODE_INDEX_FAKE_CLAUDE_DIR"

type fakeState struct {
	Marketplaces map[string]string            `json:"marketplaces"` // name -> directory
	Plugins      map[string]map[string]string `json:"plugins"`      // id -> options
	Paths        map[string]string            `json:"paths"`        // id -> install path (where the plugin's files are)
	Scopes       map[string]string            `json:"scopes"`       // id -> scope, "user" when absent
	Disabled     map[string]bool              `json:"disabled"`     // id -> disabled
}

func fakeClaudeMain() bool {
	dir := os.Getenv(fakeClaudeEnv)
	if dir == "" || !strings.HasPrefix(filepath.Base(os.Args[0]), "claude") {
		return false
	}
	args := os.Args[1:]
	if f, err := os.OpenFile(filepath.Join(dir, "argv.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		b, _ := json.Marshal(args)
		f.Write(append(b, '\n'))
		f.Close()
	}
	st := fakeState{Marketplaces: map[string]string{}, Plugins: map[string]map[string]string{}}
	if b, err := os.ReadFile(filepath.Join(dir, "state.json")); err == nil {
		json.Unmarshal(b, &st)
	}
	save := func() {
		b, _ := json.Marshal(st)
		os.WriteFile(filepath.Join(dir, "state.json"), b, 0o644)
	}
	die := func(msg string) bool { os.Stderr.WriteString(msg + "\n"); os.Exit(1); return true }
	if f := os.Getenv("CODE_INDEX_FAKE_CLAUDE_FAIL"); f != "" && strings.Contains(strings.Join(args, " "), f) {
		return die("fake claude: forced failure")
	}
	joined := strings.Join(args, " ")
	switch {
	case joined == "plugin marketplace list --json":
		var l []map[string]string
		for n, d := range st.Marketplaces {
			l = append(l, map[string]string{"name": n, "source": "directory", "path": d})
		}
		b, _ := json.Marshal(l)
		os.Stdout.Write(b)
	case joined == "plugin list --json":
		var l []map[string]any
		for id := range st.Plugins {
			e := map[string]any{"id": id, "scope": "user", "enabled": !st.Disabled[id]}
			if sc := st.Scopes[id]; sc != "" {
				e["scope"] = sc
			}
			if p := st.Paths[id]; p != "" {
				e["installPath"] = p
			}
			l = append(l, e)
		}
		b, _ := json.Marshal(l)
		os.Stdout.Write(b)
	case len(args) == 4 && args[1] == "configure" && args[3] == "--json":
		opts, ok := st.Plugins[args[2]]
		if !ok {
			return die("fake claude: not installed")
		}
		inputs := map[string]string{"binary": "", "auto_index": "true", "guidance": "true"} // the real one reports defaults too
		var set []string
		for k, v := range opts {
			inputs[k] = v
			set = append(set, k)
		}
		b, _ := json.Marshal(map[string]any{"pluginId": args[2], "inputs": inputs, "configured": set})
		os.Stdout.Write(b)
	case len(args) == 4 && joined[:len("plugin marketplace add")] == "plugin marketplace add":
		b, err := os.ReadFile(filepath.Join(args[3], ".claude-plugin", "marketplace.json"))
		var m struct{ Name string }
		if err != nil || json.Unmarshal(b, &m) != nil {
			return die("fake claude: not a marketplace: " + args[3])
		}
		if _, ok := st.Marketplaces[m.Name]; ok {
			return die("fake claude: marketplace already exists")
		}
		st.Marketplaces[m.Name] = args[3]
		save()
	case len(args) == 4 && args[2] == "update" && args[1] == "marketplace":
		if _, ok := st.Marketplaces[args[3]]; !ok {
			return die("fake claude: no such marketplace")
		}
	case len(args) == 4 && args[2] == "remove" && args[1] == "marketplace":
		if _, ok := st.Marketplaces[args[3]]; !ok {
			return die("fake claude: no such marketplace")
		}
		delete(st.Marketplaces, args[3])
		for id := range st.Plugins { // remove uninstalls the marketplace's plugins
			if strings.HasSuffix(id, "@"+args[3]) {
				delete(st.Plugins, id)
			}
		}
		save()
	case args[0] == "plugin" && len(args) >= 3 && args[1] == "install":
		id := args[2]
		if _, ok := st.Plugins[id]; ok {
			return die("fake claude: already installed")
		}
		if _, ok := st.Marketplaces[id[strings.Index(id, "@")+1:]]; !ok {
			return die("fake claude: marketplace not found")
		}
		opts := map[string]string{}
		for i := 3; i+1 < len(args); i++ {
			if args[i] == "--config" {
				k, v, _ := strings.Cut(args[i+1], "=")
				opts[k] = v
			}
		}
		st.Plugins[id] = opts
		if st.Paths == nil {
			st.Paths = map[string]string{}
		}
		if p := filepath.Join(st.Marketplaces[id[strings.Index(id, "@")+1:]], "plugins", id[:strings.Index(id, "@")]); dirExists(p) {
			st.Paths[id] = p
		}
		save()
	case len(args) == 3 && args[1] == "update":
		if _, ok := st.Plugins[args[2]]; !ok {
			return die("fake claude: not installed")
		}
	case len(args) == 4 && args[1] == "configure" && args[3] == "--values-stdin":
		opts, ok := st.Plugins[args[2]]
		if !ok {
			return die("fake claude: not installed")
		}
		in, _ := io.ReadAll(os.Stdin)
		var v map[string]string
		if json.Unmarshal(in, &v) != nil {
			return die("fake claude: bad stdin")
		}
		for k, x := range v {
			opts[k] = x
		}
		save()
	case len(args) >= 3 && args[1] == "uninstall":
		if _, ok := st.Plugins[args[2]]; !ok {
			return die("fake claude: not installed")
		}
		delete(st.Plugins, args[2])
		delete(st.Paths, args[2])
		save()
	default:
		return die("fake claude: unexpected command: " + joined)
	}
	os.Exit(0)
	return true
}

func dirExists(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

type fakeClaude struct {
	dir  string // state and log
	home string
	xdg  string
	cfg  string // CLAUDE_CONFIG_DIR: settings.json and skills/
}

// newFakeClaude puts a fake claude alone on PATH and points HOME and
// XDG_DATA_HOME at temp directories, so nothing real is read or written.
func newFakeClaude(t *testing.T) *fakeClaude {
	t.Helper()
	root := t.TempDir()
	f := &fakeClaude{dir: filepath.Join(root, "state"), home: filepath.Join(root, "home"), xdg: filepath.Join(root, "xdg"), cfg: filepath.Join(root, "claude")}
	bin := filepath.Join(root, "bin")
	for _, d := range []string{f.dir, f.home, f.xdg, f.cfg, bin} {
		os.MkdirAll(d, 0o755)
	}
	name := "claude"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	src, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(filepath.Join(bin, name), os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	dst.Close()
	t.Setenv("PATH", bin)
	t.Setenv("HOME", f.home)
	t.Setenv("USERPROFILE", f.home)
	t.Setenv("LOCALAPPDATA", f.xdg)
	t.Setenv("XDG_DATA_HOME", f.xdg)
	t.Setenv("CLAUDE_CONFIG_DIR", f.cfg)
	t.Setenv("CODE_INDEX_CONFIG", "")
	t.Setenv(fakeClaudeEnv, f.dir)
	return f
}

// calls returns the logged claude argvs, joined by spaces, since the last call.
func (f *fakeClaude) calls(t *testing.T) []string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(f.dir, "argv.log"))
	os.Remove(filepath.Join(f.dir, "argv.log"))
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var a []string
		json.Unmarshal([]byte(l), &a)
		out = append(out, strings.Join(a, " "))
	}
	return out
}

func (f *fakeClaude) state(t *testing.T) fakeState {
	t.Helper()
	st := fakeState{}
	b, err := os.ReadFile(filepath.Join(f.dir, "state.json"))
	if err == nil {
		json.Unmarshal(b, &st)
	}
	return st
}

func (f *fakeClaude) mutating(calls []string) []string {
	var m []string
	for _, c := range calls {
		if !strings.HasSuffix(c, "--json") { // list and configure --json only read
			m = append(m, c)
		}
	}
	return m
}

func fakeBinary(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "code-index-fake")
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInstallModFresh(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	dir := filepath.Join(f.xdg, "code-index", "marketplace")
	out := mustOK(t, "install-mod", "--binary", bin)
	for _, p := range []string{".claude-plugin/marketplace.json", "plugins/code-index-search/.claude-plugin/plugin.json", "plugins/code-index-search/hooks/hooks.json", "plugins/code-index-search/hooks/register.ts", "plugins/code-index-search/README.md"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "plugins", "code-index-search", "hooks", "register.test.ts")); err == nil {
		t.Error("the test file was written")
	}
	want := []string{
		"plugin marketplace add " + dir,
		"plugin install code-index-search@code-index --config binary=" + bin,
	}
	if got := f.mutating(f.calls(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("claude calls:\n got %q\nwant %q", got, want)
	}
	if st := f.state(t); st.Plugins["code-index-search@code-index"]["binary"] != bin {
		t.Errorf("state: %+v", st)
	}
	if !strings.Contains(out, "Restart Claude Code") {
		t.Errorf("no restart note: %s", out)
	}
	if _, err := os.Stat(dir + ".new"); err == nil {
		t.Error("temp dir left behind")
	}
}

func TestInstallModRepeatAndOtherBinary(t *testing.T) {
	f := newFakeClaude(t)
	bin1, bin2 := fakeBinary(t), fakeBinary(t)
	dir := filepath.Join(f.xdg, "code-index", "marketplace")
	mustOK(t, "install-mod", "--binary", bin1)
	f.calls(t)
	// an older copy with a stale file is replaced entirely
	stale := filepath.Join(dir, "stale.txt")
	os.WriteFile(stale, []byte("x"), 0o644)
	mustOK(t, "install-mod", "--binary", bin2)
	want := []string{
		"plugin marketplace update code-index",
		"plugin update code-index-search@code-index",
		"plugin configure code-index-search@code-index --values-stdin",
	}
	if got := f.mutating(f.calls(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("repeat calls:\n got %q\nwant %q", got, want)
	}
	if st := f.state(t); st.Plugins["code-index-search@code-index"]["binary"] != bin2 {
		t.Errorf("binary option not updated: %+v", st)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("stale file survived the swap")
	}
}

func TestInstallModReplacesOtherSource(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	dir := filepath.Join(f.xdg, "code-index", "marketplace")
	// a checkout registered earlier under the same marketplace name
	other := t.TempDir()
	os.MkdirAll(filepath.Join(other, ".claude-plugin"), 0o755)
	os.WriteFile(filepath.Join(other, ".claude-plugin", "marketplace.json"), []byte(`{"name":"code-index"}`), 0o644)
	if err := os.WriteFile(filepath.Join(f.dir, "state.json"), []byte(`{"marketplaces":{"code-index":`+quoteJSON(other)+`},"plugins":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mustOK(t, "install-mod", "--binary", bin)
	want := []string{
		"plugin marketplace remove code-index",
		"plugin marketplace add " + dir,
		"plugin install code-index-search@code-index --config binary=" + bin,
	}
	if got := f.mutating(f.calls(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("calls:\n got %q\nwant %q", got, want)
	}
}

func quoteJSON(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestInstallModDefaultBinaryIsThisExecutable(t *testing.T) {
	f := newFakeClaude(t)
	mustOK(t, "install-mod")
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	if got := f.state(t).Plugins["code-index-search@code-index"]["binary"]; got != exe {
		t.Errorf("binary = %q, want %q", got, exe)
	}
}

func TestInstallModDryRun(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	dir := filepath.Join(f.xdg, "code-index", "marketplace")
	out := mustOK(t, "install-mod", "--dry-run", "--binary", bin)
	for _, w := range []string{dir, "claude plugin marketplace add", "claude plugin install code-index-search@code-index --config " + quoteArg("binary="+bin)} {
		if !strings.Contains(out, w) {
			t.Errorf("dry run lacks %q:\n%s", w, out)
		}
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("dry run wrote the directory")
	}
	if c := f.calls(t); len(c) != 0 {
		t.Errorf("dry run called claude: %q", c)
	}
	out = mustOK(t, "install-mod", "--dry-run", "--uninstall")
	if !strings.Contains(out, "claude plugin uninstall code-index-search@code-index") || !strings.Contains(out, "claude plugin marketplace remove code-index") {
		t.Errorf("uninstall dry run:\n%s", out)
	}
}

func TestInstallModWithoutClaude(t *testing.T) {
	tmp := t.TempDir()
	empty := filepath.Join(tmp, "empty")
	os.MkdirAll(empty, 0o755)
	t.Setenv("PATH", empty)
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmp, "xdg"))
	t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "xdg"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(tmp, "claude"))
	t.Setenv("CODE_INDEX_CONFIG", "")
	t.Setenv(fakeClaudeEnv, "")
	bin := fakeBinary(t)
	code, out, errw := cli(t, "install-mod", "--binary", bin)
	dir := filepath.Join(tmp, "xdg", "code-index", "marketplace")
	if code == 0 || !strings.Contains(errw, "claude was not found on PATH") {
		t.Errorf("exit %d, stderr %q", code, errw)
	}
	if !strings.Contains(out, "claude plugin marketplace add "+quoteArg(dir)) || !strings.Contains(out, "claude plugin install code-index-search@code-index --config "+quoteArg("binary="+bin)) {
		t.Errorf("commands not printed:\n%s", out)
	}
	if !isManagedModDir(dir) {
		t.Error("files were not written")
	}
	// uninstall without claude changes nothing
	if code, _, _ := cli(t, "install-mod", "--uninstall"); code == 0 || !isManagedModDir(dir) {
		t.Errorf("uninstall without claude: exit %d, dir kept %v", code, isManagedModDir(dir))
	}
}

func TestInstallModUninstall(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	dir := filepath.Join(f.xdg, "code-index", "marketplace")
	mustOK(t, "install-mod", "--binary", bin)
	f.calls(t)
	mustOK(t, "install-mod", "--uninstall")
	want := []string{
		"plugin uninstall code-index-search@code-index",
		"plugin marketplace remove code-index",
	}
	if got := f.mutating(f.calls(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("calls:\n got %q\nwant %q", got, want)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("directory not deleted")
	}
	if st := f.state(t); len(st.Marketplaces)+len(st.Plugins) != 0 {
		t.Errorf("state not empty: %+v", st)
	}
	// nothing registered, nothing on disk: still fine, and no mutating calls
	mustOK(t, "install-mod", "--uninstall")
	if got := f.mutating(f.calls(t)); len(got) != 0 {
		t.Errorf("second uninstall mutated: %q", got)
	}
}

func TestInstallModNeverTouchesAnUnmanagedDir(t *testing.T) {
	f := newFakeClaude(t)
	bin := fakeBinary(t)
	dir := filepath.Join(t.TempDir(), "precious")
	os.MkdirAll(dir, 0o755)
	keep := filepath.Join(dir, "notes.txt")
	os.WriteFile(keep, []byte("mine"), 0o644)
	if code, _, errw := cli(t, "install-mod", "--dir", dir, "--binary", bin); code == 0 || !strings.Contains(errw, "not a code-index marketplace") {
		t.Errorf("install over unmanaged dir: %d %q", code, errw)
	}
	if code, _, errw := cli(t, "install-mod", "--dir", dir, "--uninstall"); code == 0 || !strings.Contains(errw, "nothing deleted") {
		t.Errorf("uninstall of unmanaged dir: %d %q", code, errw)
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "mine" {
		t.Errorf("user file touched: %v %q", err, b)
	}
	if c := f.calls(t); len(c) != 0 {
		t.Errorf("claude was called: %q", c)
	}
	// a marketplace.json with another name is not ours either
	os.MkdirAll(filepath.Join(dir, ".claude-plugin"), 0o755)
	os.WriteFile(filepath.Join(dir, ".claude-plugin", "marketplace.json"), []byte(`{"name":"other"}`), 0o644)
	if code, _, _ := cli(t, "install-mod", "--dir", dir, "--uninstall"); code == 0 {
		t.Error("uninstall accepted a marketplace named other")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("user file deleted")
	}
}

func TestInstallModClaudeFailureIsReported(t *testing.T) {
	newFakeClaude(t)
	t.Setenv("CODE_INDEX_FAKE_CLAUDE_FAIL", "plugin install")
	code, _, errw := cli(t, "install-mod", "--binary", fakeBinary(t))
	if code == 0 || !strings.Contains(errw, "plugin install") {
		t.Errorf("exit %d, stderr %q", code, errw)
	}
}

func TestInstallModMissingBinary(t *testing.T) {
	newFakeClaude(t)
	if code, _, errw := cli(t, "install-mod", "--binary", filepath.Join(t.TempDir(), "nope")); code == 0 || !strings.Contains(errw, "is not a file") {
		t.Errorf("exit %d, stderr %q", code, errw)
	}
}
