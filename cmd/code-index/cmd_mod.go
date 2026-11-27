package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	codeindex "github.com/wamra/code-index"
)

const (
	modMarketplace = codeindex.MarketplaceName
	modPlugin      = codeindex.PluginName
	modPluginID    = modPlugin + "@" + modMarketplace
)

// modDir is the directory the mod's marketplace is written to: --dir, else
// $XDG_DATA_HOME/code-index/marketplace (~/.local/share/... when unset); on
// Windows %LOCALAPPDATA%\code-index\marketplace, next to the bin directory
// install.ps1 uses.
func modDir(flagDir string) string {
	if flagDir != "" {
		return flagDir
	}
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = filepath.Join(homeDir(), "AppData", "Local")
		}
		return filepath.Join(base, "code-index", "marketplace")
	}
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		base = filepath.Join(homeDir(), ".local", "share")
	}
	return filepath.Join(base, "code-index", "marketplace")
}

// isManagedModDir reports whether dir holds a marketplace this command wrote:
// .claude-plugin/marketplace.json with the name "code-index".
func isManagedModDir(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, ".claude-plugin", "marketplace.json"))
	if err != nil {
		return false
	}
	var m struct {
		Name string `json:"name"`
	}
	return json.Unmarshal(b, &m) == nil && m.Name == modMarketplace
}

func dirIsEmpty(dir string) bool {
	ents, err := os.ReadDir(dir)
	return err == nil && len(ents) == 0
}

// modFiles lists the embedded files (slash paths).
func modFiles() []string {
	var files []string
	fs.WalkDir(codeindex.Mod, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	return files
}

// writeMod writes the embedded marketplace to dir: into a sibling temp
// directory first, then swapped in by renames, so an older copy is replaced as
// a whole. A directory that is neither empty nor a copy of this marketplace is
// never replaced.
func writeMod(dir string) error {
	if _, err := os.Stat(dir); err == nil {
		if !isManagedModDir(dir) && !dirIsEmpty(dir) {
			return fmt.Errorf("%s exists and is not a code-index marketplace; use --dir or remove it", dir)
		}
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, old := dir+".new", dir+".old"
	os.RemoveAll(tmp)
	os.RemoveAll(old)
	for _, p := range modFiles() {
		b, _ := codeindex.Mod.ReadFile(p)
		dst := filepath.Join(tmp, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			os.RemoveAll(tmp)
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			os.RemoveAll(tmp)
			return err
		}
	}
	hadOld := false
	if _, err := os.Stat(dir); err == nil {
		if err := os.Rename(dir, old); err != nil {
			os.RemoveAll(tmp)
			return err
		}
		hadOld = true
	}
	if err := os.Rename(tmp, dir); err != nil {
		if hadOld {
			os.Rename(old, dir)
		}
		os.RemoveAll(tmp)
		return err
	}
	os.RemoveAll(old)
	return nil
}

// quoteArg quotes an argument for display so the printed command can be pasted.
func quoteArg(a string) string {
	if a != "" && !strings.ContainsAny(a, " \t\"'$`\\&|;<>()*?[]{}~#") {
		return a
	}
	if runtime.GOOS == "windows" {
		return `"` + strings.ReplaceAll(a, `"`, `\"`) + `"`
	}
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}

func claudeLine(args ...string) string {
	parts := []string{"claude"}
	for _, a := range args {
		parts = append(parts, quoteArg(a))
	}
	return strings.Join(parts, " ")
}

// modBinary is the binary the plugin runs: --binary, else this executable with
// symlinks resolved, as an absolute path.
func modBinary(flagBin string) (string, error) {
	p := flagBin
	if p == "" {
		exe, err := os.Executable()
		if err != nil {
			return "", err
		}
		if r, err := filepath.EvalSymlinks(exe); err == nil {
			exe = r
		}
		p = exe
	}
	return filepath.Abs(p)
}

func installCommands(dir, bin string) [][]string {
	return [][]string{
		{"plugin", "marketplace", "add", dir},
		{"plugin", "install", modPluginID, "--config", "binary=" + bin},
	}
}

func uninstallCommands() [][]string {
	return [][]string{
		{"plugin", "uninstall", modPluginID},
		{"plugin", "marketplace", "remove", modMarketplace},
	}
}

// claudeRunner runs the claude CLI found on PATH.
type claudeRunner struct {
	path      string
	out, errw io.Writer
}

// run echoes the command, then runs it with its output passed through.
func (c claudeRunner) run(stdin string, args ...string) error {
	fmt.Fprintf(c.out, "$ %s\n", claudeLine(args...))
	cmd := exec.Command(c.path, args...)
	cmd.Stdout, cmd.Stderr = c.out, c.errw
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	return cmd.Run()
}

// capture runs a read-only command and returns its stdout.
func (c claudeRunner) capture(args ...string) ([]byte, error) {
	var buf bytes.Buffer
	cmd := exec.Command(c.path, args...)
	cmd.Stdout = &buf
	err := cmd.Run()
	return buf.Bytes(), err
}

// marketplace is the registered marketplace named "code-index": whether it is
// there, and whether any field of its entry names dir (the field that holds a
// directory source is not documented, so every string value is compared).
func (c claudeRunner) marketplace(dir string) (found, atDir, known bool) {
	b, err := c.capture("plugin", "marketplace", "list", "--json")
	var entries []map[string]any
	if err != nil || json.Unmarshal(bytes.TrimSpace(b), &entries) != nil {
		return false, false, false
	}
	for _, e := range entries {
		if e["name"] != modMarketplace {
			continue
		}
		found = true
		for _, v := range e {
			if s, ok := v.(string); ok && s != "" && filepath.Clean(s) == filepath.Clean(dir) {
				atDir = true
			}
		}
	}
	return found, atDir, true
}

// pluginEntry is one installed plugin as `claude plugin list --json` reports it.
type pluginEntry struct {
	ID          string
	Scope       string
	InstallPath string
	Enabled     bool // false only when the listing says so
}

// plugins lists the installed plugins (every scope).
func (c claudeRunner) plugins() (list []pluginEntry, known bool) {
	b, err := c.capture("plugin", "list", "--json")
	var entries []struct {
		ID          string `json:"id"`
		Scope       string `json:"scope"`
		InstallPath string `json:"installPath"`
		Enabled     *bool  `json:"enabled"`
	}
	if err != nil || json.Unmarshal(bytes.TrimSpace(b), &entries) != nil {
		return nil, false
	}
	for _, e := range entries {
		list = append(list, pluginEntry{e.ID, e.Scope, e.InstallPath, e.Enabled == nil || *e.Enabled})
	}
	return list, true
}

// pluginInstalled reports whether code-index-search@code-index is installed.
func (c claudeRunner) pluginInstalled() (installed, known bool) {
	list, known := c.plugins()
	for _, e := range list {
		if e.ID == modPluginID {
			return true, true
		}
	}
	return false, known
}

// pluginOptions reads a plugin's options from `plugin configure --json`: the
// effective values (defaults included, as strings) and which options are set.
func (c claudeRunner) pluginOptions(id string) (inputs map[string]string, set map[string]bool, ok bool) {
	b, err := c.capture("plugin", "configure", id, "--json")
	var r struct {
		Inputs     map[string]string `json:"inputs"`
		Configured []string          `json:"configured"`
	}
	if err != nil || json.Unmarshal(bytes.TrimSpace(b), &r) != nil || r.Inputs == nil {
		return nil, nil, false
	}
	set = map[string]bool{}
	for _, k := range r.Configured {
		set[k] = true
	}
	return r.Inputs, set, true
}

// modDirMatches reports whether dir holds exactly the embedded marketplace:
// every embedded file with the same bytes and nothing else.
func modDirMatches(dir string) bool {
	want := map[string]bool{}
	for _, p := range modFiles() {
		b, _ := codeindex.Mod.ReadFile(p)
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil || !bytes.Equal(got, b) {
			return false
		}
		want[filepath.Clean(filepath.FromSlash(p))] = true
	}
	same := true
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if rel, rerr := filepath.Rel(dir, p); rerr != nil || !want[rel] {
			same = false
		}
		return nil
	})
	return same
}

func printCommands(w io.Writer, cmds [][]string) {
	for _, c := range cmds {
		fmt.Fprintln(w, "  "+claudeLine(c...))
	}
}

func cmdInstallMod(args []string, out, errw io.Writer) int {
	fs := newFlags("install-mod", errw)
	dirFlag := fs.String("dir", "", "marketplace directory (default $XDG_DATA_HOME/code-index/marketplace; %LOCALAPPDATA%\\code-index\\marketplace on Windows)")
	binFlag := fs.String("binary", "", "code-index binary the plugin runs (default: this executable)")
	dry := fs.Bool("dry-run", false, "print what would be written and the claude commands; change nothing")
	uninstall := fs.Bool("uninstall", false, "uninstall the plugin, remove the marketplace and delete the marketplace directory")
	if pos, err := parseInterspersed(fs, args); err != nil || len(pos) != 0 {
		return 2
	}
	dir, err := filepath.Abs(modDir(*dirFlag))
	if err != nil {
		return fail(errw, "install-mod: %v", err)
	}
	claudePath, lookErr := exec.LookPath("claude")

	if *uninstall {
		return uninstallMod(dir, claudePath, lookErr, *dry, out, errw)
	}

	bin, err := modBinary(*binFlag)
	if err != nil {
		return fail(errw, "install-mod: %v", err)
	}
	cmds := installCommands(dir, bin)
	if *dry {
		fmt.Fprintf(out, "dry run: the marketplace (%d files) would be written to %s\n", len(modFiles()), dir)
		for _, p := range modFiles() {
			fmt.Fprintf(out, "  %s\n", filepath.Join(dir, filepath.FromSlash(p)))
		}
		fmt.Fprintf(out, "plugin binary: %s\n", bin)
		if lookErr != nil {
			fmt.Fprintln(out, "claude was not found on PATH; these commands would have to be run by hand:")
		} else {
			fmt.Fprintf(out, "claude: %s\ncommands that would run (a repeat run lists the registrations first and updates instead of adding or installing again):\n", claudePath)
		}
		printCommands(out, cmds)
		return 0
	}
	if *binFlag != "" {
		if st, err := os.Stat(bin); err != nil || st.IsDir() {
			return fail(errw, "install-mod: --binary %s is not a file", bin)
		}
	}
	if err := writeMod(dir); err != nil {
		return fail(errw, "install-mod: %v", err)
	}
	fmt.Fprintf(out, "marketplace written: %s\n", dir)
	if lookErr != nil {
		fmt.Fprintln(out, "Run these commands to register it:")
		printCommands(out, cmds)
		return fail(errw, "install-mod: claude was not found on PATH; the files are written but the plugin is not installed")
	}
	c := claudeRunner{path: claudePath, out: out, errw: errw}
	if err := registerMarketplace(c, dir, cmds[0]); err != nil {
		return fail(errw, "install-mod: %v", err)
	}
	if err := installPlugin(c, bin, cmds[1]); err != nil {
		return fail(errw, "install-mod: %v", err)
	}
	fmt.Fprintf(out, "mod installed (plugin %s, binary %s).\nRestart Claude Code to load the search, show, callers, callees and impact tools and /code.\n", modPluginID, bin)
	return 0
}

// registerMarketplace adds the marketplace, or refreshes it when it is already
// registered from dir; one registered from another source is replaced.
func registerMarketplace(c claudeRunner, dir string, add []string) error {
	found, atDir, known := c.marketplace(dir)
	switch {
	case !known:
		// The registrations cannot be listed: add, and refresh when add refuses.
		if err := c.run("", add...); err != nil {
			if err := c.run("", "plugin", "marketplace", "update", modMarketplace); err != nil {
				return fmt.Errorf("marketplace add and update both failed: %w", err)
			}
		}
	case found && atDir:
		if err := c.run("", "plugin", "marketplace", "update", modMarketplace); err != nil {
			return fmt.Errorf("marketplace update: %w", err)
		}
	case found:
		fmt.Fprintf(c.out, "marketplace %s is registered from another source; replacing it\n", modMarketplace)
		if err := c.run("", "plugin", "marketplace", "remove", modMarketplace); err != nil {
			return fmt.Errorf("marketplace remove: %w", err)
		}
		fallthrough
	default:
		if err := c.run("", add...); err != nil {
			return fmt.Errorf("marketplace add: %w", err)
		}
	}
	return nil
}

// installPlugin installs the plugin with the binary option. An installed
// plugin is updated and its binary option is saved with `plugin configure`.
func installPlugin(c claudeRunner, bin string, install []string) error {
	installed, known := c.pluginInstalled()
	if !installed {
		err := c.run("", install...)
		if err == nil {
			return nil
		}
		if known {
			return fmt.Errorf("plugin install: %w", err)
		}
		// The installed plugins cannot be listed and install refused: treat it as installed already.
	}
	// The files are read from the marketplace directory; update is a refresh
	// and its failure does not stop the binary option from being saved.
	if err := c.run("", "plugin", "update", modPluginID); err != nil {
		fmt.Fprintf(c.errw, "install-mod: plugin update failed (%v); continuing\n", err)
	}
	vals, _ := json.Marshal(map[string]string{"binary": bin})
	if err := c.run(string(vals), "plugin", "configure", modPluginID, "--values-stdin"); err != nil {
		return fmt.Errorf("plugin configure: %w", err)
	}
	return nil
}

func uninstallMod(dir, claudePath string, lookErr error, dry bool, out, errw io.Writer) int {
	_, statErr := os.Stat(dir)
	exists := statErr == nil
	if exists && !isManagedModDir(dir) {
		return fail(errw, "install-mod: %s is not a code-index marketplace (no .claude-plugin/marketplace.json named %q); nothing deleted", dir, modMarketplace)
	}
	cmds := uninstallCommands()
	if dry {
		fmt.Fprintln(out, "dry run: would run")
		printCommands(out, cmds)
		if exists {
			fmt.Fprintf(out, "and delete %s\n", dir)
		} else {
			fmt.Fprintf(out, "%s does not exist; nothing to delete\n", dir)
		}
		return 0
	}
	if lookErr != nil {
		fmt.Fprintln(out, "Run these commands to unregister the mod, then delete the marketplace directory:")
		printCommands(out, cmds)
		fmt.Fprintf(out, "  directory: %s\n", dir)
		return fail(errw, "install-mod: claude was not found on PATH; nothing was changed")
	}
	c := claudeRunner{path: claudePath, out: out, errw: errw}
	installed, known := c.pluginInstalled()
	if installed || !known {
		if err := c.run("", cmds[0]...); err != nil {
			if known {
				return fail(errw, "install-mod: plugin uninstall: %v", err)
			}
			fmt.Fprintf(errw, "install-mod: plugin uninstall failed (%v); continuing\n", err)
		}
	}
	found, _, mknown := c.marketplace(dir)
	if found || !mknown {
		if err := c.run("", cmds[1]...); err != nil {
			if mknown {
				return fail(errw, "install-mod: marketplace remove: %v", err)
			}
			fmt.Fprintf(errw, "install-mod: marketplace remove failed (%v); continuing\n", err)
		}
	}
	if exists {
		if err := os.RemoveAll(dir); err != nil {
			return fail(errw, "install-mod: %v", err)
		}
		fmt.Fprintf(out, "deleted %s\n", dir)
	}
	fmt.Fprintln(out, "mod uninstalled. Restart Claude Code to unload the tools and /code.")
	return 0
}
