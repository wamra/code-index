//go:build !windows

package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// installSh runs scripts/install.sh with no network and no real claude: the
// test binary stands in for the built code-index (CODE_INDEX_TEST_CLI=1) and,
// behind a wrapper script on PATH that sets the fake's state directory for
// itself alone, for claude.
type installSh struct {
	bash   string
	f      *fakeClaude
	binDir string
	copy   string // the "built" code-index
	env    []string
}

func newInstallSh(t *testing.T) *installSh {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found")
	}
	f := newFakeClaude(t) // temp HOME, XDG, CLAUDE_CONFIG_DIR and a fake claude in its own bin dir
	root := filepath.Dir(f.dir)
	fakeBin := filepath.Join(root, "claude-bin")
	os.MkdirAll(fakeBin, 0o755)
	wrapper := "#!/bin/sh\nCODE_INDEX_FAKE_CLAUDE_DIR='" + f.dir + "' exec '" + filepath.Join(root, "bin", "claude") + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "claude"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	cp := filepath.Join(root, "built", "code-index")
	os.MkdirAll(filepath.Dir(cp), 0o755)
	src, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(cp, os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	dst.Close()
	s := &installSh{bash: bash, f: f, binDir: filepath.Join(root, "installed"), copy: cp}
	s.env = []string{
		"HOME=" + f.home, "CLAUDE_CONFIG_DIR=" + f.cfg, "XDG_DATA_HOME=" + f.xdg,
		"PATH=" + fakeBin + ":/usr/bin:/bin:/usr/sbin:/sbin",
		"CODE_INDEX_TEST_CLI=1", "CODE_INDEX_CONFIG=",
	}
	return s
}

func (s *installSh) run(t *testing.T, args ...string) (int, string) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(s.bash, append([]string{script, "--binary", s.copy, "--bin-dir", s.binDir}, args...)...)
	cmd.Env = s.env
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err = cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, buf.String()
}

func TestInstallShTwiceInstallsOnce(t *testing.T) {
	s := newInstallSh(t)
	f := s.f
	code, out := s.run(t, "--yes")
	if code != 0 {
		t.Fatalf("first run: exit %d\n%s", code, out)
	}
	for _, w := range []string{"binary: installed ", "plugin: installed code-index-search@code-index", "setup: 2 change(s) made", "== health check"} {
		if !strings.Contains(out, w) {
			t.Errorf("first run lacks %q:\n%s", w, out)
		}
	}
	if st, err := os.Stat(filepath.Join(s.binDir, "code-index")); err != nil || st.Mode()&0o111 == 0 {
		t.Errorf("installed binary: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.binDir, "code-index.new")); err == nil {
		t.Error("temp file left in the bin dir")
	}
	if st := f.state(t); len(st.Plugins) != 1 || len(st.Marketplaces) != 1 {
		t.Errorf("state after the first run: %+v", st)
	}
	if _, err := os.Stat(f.skillFile()); err == nil {
		t.Error("a standalone skill next to the plugin")
	}
	f.calls(t)
	before := f.snapshot(t)
	beforeBin, _ := os.ReadFile(filepath.Join(s.binDir, "code-index"))

	code, out = s.run(t, "--yes")
	if code != 0 {
		t.Fatalf("second run: exit %d\n%s", code, out)
	}
	for _, w := range []string{"binary: already at ", "plugin: code-index-search@code-index up to date", "setup: no changes"} {
		if !strings.Contains(out, w) {
			t.Errorf("second run lacks %q:\n%s", w, out)
		}
	}
	if got := f.mutating(f.calls(t)); len(got) != 0 {
		t.Errorf("second run called claude to change something: %q", got)
	}
	if !reflect.DeepEqual(before, f.snapshot(t)) {
		t.Error("second run changed files")
	}
	if afterBin, _ := os.ReadFile(filepath.Join(s.binDir, "code-index")); !bytes.Equal(beforeBin, afterBin) {
		t.Error("second run rewrote the binary")
	}
}

func TestInstallShConvergesFromTheOldState(t *testing.T) {
	s := newInstallSh(t)
	f := s.f
	// the old install: standalone skill, command hooks, and the local plugin
	f.writeSkill(t, embeddedSkill(t))
	seedHooks(t, f)
	mustOK(t, "install-mod", "--binary", fakeBinary(t))
	f.calls(t)

	before := f.snapshot(t)
	code, out := s.run(t, "--dry-run")
	if code != 0 || !strings.Contains(out, "setup: dry run, ") {
		t.Fatalf("dry run: exit %d\n%s", code, out)
	}
	if !reflect.DeepEqual(before, f.snapshot(t)) {
		t.Error("--dry-run changed files")
	}
	if _, err := os.Stat(filepath.Join(s.binDir, "code-index")); err == nil {
		t.Error("--dry-run installed the binary")
	}

	code, out = s.run(t, "--yes")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	for _, w := range []string{"removed the standalone copy", "removed the code-index command hooks"} {
		if !strings.Contains(out, w) {
			t.Errorf("run lacks %q:\n%s", w, out)
		}
	}
	if _, err := os.Stat(f.skillFile()); err == nil {
		t.Error("standalone skill still there")
	}
	if b, _ := os.ReadFile(f.settings()); string(b) != unrelatedSettings {
		t.Errorf("settings.json:\n%s", b)
	}
	if code, out = s.run(t, "--yes"); code != 0 || !strings.Contains(out, "setup: no changes") {
		t.Errorf("rerun: exit %d\n%s", code, out)
	}
}

func TestInstallShFlags(t *testing.T) {
	s := newInstallSh(t)
	code, out := s.run(t, "--no-mod", "--no-skill")
	if code != 0 || !strings.Contains(out, "plugin: left alone (--no-mod)") || !strings.Contains(out, "skill:  left alone (--no-skill)") {
		t.Errorf("exit %d\n%s", code, out)
	}
	if _, err := os.Stat(s.f.configFile()); err == nil {
		t.Error("a config file without --write-config")
	}
	if code, out = s.run(t, "--yes", "--no-mod", "--write-config"); code != 0 || !strings.Contains(out, "wrote a starter config") {
		t.Errorf("--write-config: exit %d\n%s", code, out)
	}
	cmd := exec.Command(s.bash, filepath.Join("..", "..", "scripts", "install.sh"), "--bogus")
	cmd.Env = s.env
	if err := cmd.Run(); err == nil {
		t.Error("an unknown flag was accepted")
	}
}
