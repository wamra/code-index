package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	codeindex "github.com/wamra/code-index"
	"github.com/wamra/code-index/internal/hooks"
)

// publishedPluginID is the plugin the GitHub `plugin` branch publishes, with
// the binaries bundled.
const publishedPluginID = modPlugin + "@" + codeindex.PublishedMarketplaceName

// setup is what the installer scripts run after they have put the binary in
// place. It converges the machine to exactly one of each: this binary, one copy
// of the code-index plugin, one code-search skill, one trigger for the
// automatic runs. The decisions live here so install.sh and install.ps1 stay
// thin and behave the same. Every run prints one line per item, and ends with
// "setup: no changes" when it changed nothing.
type setupRun struct {
	out, errw io.Writer
	dry       bool
	changes   int
	restart   bool
	failed    bool
}

func (s *setupRun) item(name, format string, a ...any) {
	fmt.Fprintf(s.out, "%-8s%s\n", name+":", fmt.Sprintf(format, a...))
}

func (s *setupRun) sub(kind, format string, a ...any) {
	fmt.Fprintf(s.out, "  %s: %s\n", kind, fmt.Sprintf(format, a...))
}

// mark counts a change.
func (s *setupRun) mark() { s.changes++ }

// did marks a change and picks the wording of a real run or a dry run.
func (s *setupRun) did(done, plan string) string {
	s.mark()
	if s.dry {
		return plan
	}
	return done
}

func (s *setupRun) fail(name, format string, a ...any) {
	s.failed = true
	s.item(name, "FAILED: "+format, a...)
}

// modState is the plugin copy that serves the machine after the plugin step.
type modState struct {
	id       string // "" when none
	active   bool   // enabled
	hasSkill bool   // its files carry skills/code-search/SKILL.md
	fresh    bool   // a dry run assumes it is installed; it is not yet
}

func cmdSetup(args []string, out, errw io.Writer) int {
	fs := newFlags("setup", errw)
	noMod := fs.Bool("no-mod", false, "leave the Claude Code plugins alone")
	noSkill := fs.Bool("no-skill", false, "leave the standalone code-search skill alone")
	writeConfig := fs.Bool("write-config", false, "write a starter config file when none exists (never overwrites)")
	dry := fs.Bool("dry-run", false, "print the plan and change nothing")
	binFlag := fs.String("binary", "", "the installed code-index binary (default: this executable)")
	prev := fs.String("previous-version", "", "version the installer found installed before it swapped this binary in (empty: none); the scripts pass it")
	prevSame := fs.Bool("previous-identical", false, "the previous binary was byte-identical to this one; the scripts pass it")
	if pos, err := parseInterspersed(fs, args); err != nil || len(pos) != 0 {
		return 2
	}
	prevSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "previous-version" {
			prevSet = true
		}
	})
	bin, err := modBinary(*binFlag)
	if err != nil {
		return fail(errw, "setup: %v", err)
	}
	if st, err := os.Stat(bin); !*dry && (err != nil || st.IsDir()) {
		return fail(errw, "setup: %s is not a file", bin)
	}
	s := &setupRun{out: out, errw: errw, dry: *dry}

	s.binary(bin, prevSet, *prev, *prevSame)

	var c *claudeRunner
	if p, err := exec.LookPath("claude"); err == nil {
		c = &claudeRunner{path: p, out: out, errw: errw}
	}
	st := s.plugin(c, bin, *noMod)
	s.skill(st, *noSkill)
	if !*noMod || !*noSkill { // declining both leaves ~/.claude, settings.json included, alone
		s.hooks(c, st)
	}
	s.config(*writeConfig)

	switch {
	case s.failed:
		fmt.Fprintf(out, "setup: finished with errors (%d change(s) made)\n", s.changes)
	case s.changes == 0:
		fmt.Fprintln(out, "setup: no changes")
	case s.dry:
		fmt.Fprintf(out, "setup: dry run, %d change(s) would be made\n", s.changes)
	default:
		fmt.Fprintf(out, "setup: %d change(s) made\n", s.changes)
	}
	if s.restart && !s.dry {
		fmt.Fprintln(out, "Restart Claude Code to load the plugin changes.")
	}
	if s.failed {
		return 1
	}
	return 0
}

func sameFile(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	sa, ea := os.Stat(a)
	sb, eb := os.Stat(b)
	return ea == nil && eb == nil && os.SameFile(sa, sb)
}

func (s *setupRun) binary(bin string, prevSet bool, prev string, same bool) {
	v := versionString()
	switch {
	case !prevSet:
		s.item("binary", "%s at %s", v, bin)
	case prev == "":
		s.item("binary", "%s %s at %s", s.did("installed", "would install"), v, bin)
	case same:
		s.item("binary", "already at %s (%s)", v, bin)
	case prev == v:
		s.item("binary", "%s %s at %s (same version string, different build)", s.did("reinstalled", "would reinstall"), v, bin)
	default:
		s.item("binary", "%s %s → %s (%s)", s.did("upgraded", "would upgrade"), prev, v, bin)
	}
	on, err := exec.LookPath("code-index")
	switch {
	case err != nil:
		s.sub("note", "code-index is not on PATH; add %s to your shell profile", filepath.Dir(bin))
	case !sameFile(on, bin):
		other := ""
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if b, err := exec.CommandContext(ctx, on, "version").Output(); err == nil {
			other = " (" + strings.TrimSpace(string(b)) + ")"
		}
		cancel()
		s.sub("WARN", "another code-index comes first on PATH: %s%s; the one just installed is %s; shells and hooks that say `code-index` run the other one: remove it or put %s earlier on PATH", on, other, bin, filepath.Dir(bin))
	}
}

// detectModPlugins lists the installed copies of the plugin: from claude when
// it is on PATH and answers, else from enabledPlugins in settings.json.
func detectModPlugins(c *claudeRunner) (ours []pluginEntry, claudeKnown bool) {
	var all []pluginEntry
	if c != nil {
		all, claudeKnown = c.plugins()
	}
	if !claudeKnown {
		all = nil
		b, err := os.ReadFile(filepath.Join(claudeDir(), "settings.json"))
		var st struct {
			EnabledPlugins map[string]bool `json:"enabledPlugins"`
		}
		if err == nil && json.Unmarshal(b, &st) == nil {
			for id, on := range st.EnabledPlugins {
				all = append(all, pluginEntry{ID: id, Scope: "user", Enabled: on})
			}
		}
	}
	for _, e := range all {
		if hooks.IsPluginKey(e.ID) {
			ours = append(ours, e)
		}
	}
	return ours, claudeKnown
}

func findPlugin(list []pluginEntry, id string) *pluginEntry {
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}

// serving picks the copy that serves the machine: the published one, else the
// local one, else any other.
func serving(list []pluginEntry) modState {
	e := findPlugin(list, publishedPluginID)
	if e == nil {
		e = findPlugin(list, modPluginID)
	}
	if e == nil && len(list) > 0 {
		e = &list[0]
	}
	if e == nil {
		return modState{}
	}
	has := e.ID == modPluginID // the local marketplace is written from the embedded files
	if e.InstallPath != "" {
		_, err := os.Stat(filepath.Join(e.InstallPath, "skills", "code-search", "SKILL.md"))
		has = err == nil
	}
	return modState{id: e.ID, active: e.Enabled, hasSkill: has}
}

func (s *setupRun) plugin(c *claudeRunner, bin string, noMod bool) modState {
	list, claudeKnown := detectModPlugins(c)
	gh, local := findPlugin(list, publishedPluginID), findPlugin(list, modPluginID)
	var ids []string
	for _, e := range list {
		ids = append(ids, e.ID)
	}
	have := "none installed"
	if len(ids) > 0 {
		have = "installed: " + strings.Join(ids, ", ")
	}
	if noMod {
		s.item("plugin", "left alone (--no-mod); %s", have)
		if gh != nil && local != nil {
			s.sub("WARN", "both copies are installed (the tools, prompt section and automatic runs are doubled); run setup without --no-mod to remove %s", modPluginID)
		}
		return serving(list)
	}
	if c == nil {
		s.item("plugin", "skipped: claude is not on PATH (%s); install Claude Code, then run `code-index setup` again", have)
		return serving(list)
	}
	if !claudeKnown {
		s.item("plugin", "skipped: `claude plugin list` failed (%s)", have)
		return serving(list)
	}
	dir, err := filepath.Abs(modDir(""))
	if err != nil {
		s.fail("plugin", "%v", err)
		return serving(list)
	}
	// code-index@code-index whose marketplace is registered from somewhere other than our
	// directory is not the copy this command wrote (the published plugin under the shared
	// name, or a checkout): leave it
	if local != nil && gh == nil {
		if found, atDir, known := c.marketplace(dir); known && found && !atDir {
			gh, local = local, nil
		}
	}
	for _, e := range list {
		if hooks.IsLegacyPluginKey(e.ID) {
			s.sub("WARN", "%s", hooks.LegacyPluginMessage(e.ID))
		}
	}
	switch {
	case gh != nil && local != nil:
		s.removeLocal(*c, dir, local, gh)
	case gh != nil:
		s.item("plugin", "%s in use (bundled binary, updated by `claude plugin update %s`); the local marketplace is not used", gh.ID, gh.ID)
	case local != nil:
		s.refreshLocal(*c, dir, bin)
	case len(list) > 0:
		s.item("plugin", "%s is installed from another marketplace; no second copy added", list[0].ID)
	default:
		s.installLocal(*c, dir, bin)
	}
	if s.dry {
		if gh == nil && local == nil && len(list) == 0 {
			return modState{id: modPluginID, active: true, hasSkill: true, fresh: true}
		}
		if gh != nil && local != nil {
			return serving([]pluginEntry{*gh})
		}
		return serving(list)
	}
	after, _ := detectModPlugins(c)
	return serving(after)
}

// removeLocal uninstalls the local-marketplace copy when the published one is
// installed too: only the copy this command wrote (marketplace code-index at
// our directory, whose marketplace.json carries that name) is removed with its
// marketplace and directory.
func (s *setupRun) removeLocal(c claudeRunner, dir string, local, gh *pluginEntry) {
	if s.dry {
		s.item("plugin", "%s in use; %s the duplicate %s", gh.ID, s.did("removed", "would remove"), local.ID)
		return
	}
	uninstall := []string{"plugin", "uninstall", modPluginID}
	if local.Scope != "" && local.Scope != "user" {
		uninstall = append(uninstall, "--scope", local.Scope)
	}
	if err := c.run("", uninstall...); err != nil {
		s.fail("plugin", "uninstall %s: %v", modPluginID, err)
		return
	}
	found, atDir, known := c.marketplace(dir)
	switch {
	case !known || !found:
	case atDir && isManagedModDir(dir):
		if err := c.run("", "plugin", "marketplace", "remove", modMarketplace); err != nil {
			s.fail("plugin", "marketplace remove: %v", err)
			return
		}
		if err := os.RemoveAll(dir); err != nil {
			s.fail("plugin", "%v", err)
			return
		}
	default:
		s.sub("note", "marketplace %s is registered from somewhere other than %s; left registered", modMarketplace, dir)
	}
	s.restart = true
	s.item("plugin", "%s in use; %s the duplicate %s", gh.ID, s.did("removed", "would remove"), local.ID)
}

// optionBinary is the binary option the local plugin has set, "" when unset or
// unreadable.
func optionBinary(c claudeRunner) string {
	inputs, set, ok := c.pluginOptions(modPluginID)
	if !ok || !set["binary"] {
		return ""
	}
	return inputs["binary"]
}

// repointNote says what happens to the binary option.
func (s *setupRun) repointNote(cur, bin string) {
	if cur == "" || sameFile(cur, bin) {
		return
	}
	if st, err := os.Stat(cur); err == nil && !st.IsDir() {
		s.sub("WARN", "the mod's binary option pointed at %s, a different binary that still exists; it now points at %s", cur, bin)
	} else {
		s.sub("note", "the mod's binary option was %s (not a file); it now points at %s", cur, bin)
	}
}

func (s *setupRun) installLocal(c claudeRunner, dir, bin string) {
	if s.dry {
		s.item("plugin", "%s %s (binary %s)", s.did("installed", "would install"), modPluginID, bin)
		return
	}
	if err := s.writeAndInstall(c, dir, bin); err != nil {
		s.fail("plugin", "%v", err)
		return
	}
	s.restart = true
	s.item("plugin", "%s %s (binary %s)", s.did("installed", "would install"), modPluginID, bin)
}

func (s *setupRun) writeAndInstall(c claudeRunner, dir, bin string) error {
	cmds := installCommands(dir, bin)
	if err := writeMod(dir); err != nil {
		return err
	}
	if err := registerMarketplace(c, dir, cmds[0]); err != nil {
		return err
	}
	return installPlugin(c, bin, cmds[1])
}

func (s *setupRun) refreshLocal(c claudeRunner, dir, bin string) {
	cur := optionBinary(c)
	found, atDir, known := c.marketplace(dir)
	dirOK := isManagedModDir(dir) && modDirMatches(dir)
	registered := known && found && atDir
	binOK := cur != "" && sameFile(cur, bin)
	switch {
	case dirOK && registered && binOK:
		s.item("plugin", "%s up to date (binary %s)", modPluginID, bin)
	case dirOK && registered:
		s.repointNote(cur, bin)
		if s.dry {
			s.mark()
			s.item("plugin", "%s: would point the binary option at %s", modPluginID, bin)
			return
		}
		vals, _ := json.Marshal(map[string]string{"binary": bin})
		if err := c.run(string(vals), "plugin", "configure", modPluginID, "--values-stdin"); err != nil {
			s.fail("plugin", "configure: %v", err)
			return
		}
		s.restart = true
		s.mark()
		s.item("plugin", "%s: binary option set to %s", modPluginID, bin)
	default:
		s.repointNote(cur, bin)
		if s.dry {
			s.mark()
			s.item("plugin", "%s: would refresh the marketplace and the plugin (binary %s)", modPluginID, bin)
			return
		}
		if err := s.writeAndInstall(c, dir, bin); err != nil {
			s.fail("plugin", "%v", err)
			return
		}
		s.restart = true
		s.mark()
		s.item("plugin", "%s refreshed (marketplace rewritten, plugin updated, binary %s)", modPluginID, bin)
	}
}

func (s *setupRun) skill(st modState, noSkill bool) {
	target := filepath.Join(skillsDir(""), "code-search", "SKILL.md")
	if noSkill {
		s.item("skill", "left alone (--no-skill)")
		return
	}
	cur, err := os.ReadFile(target)
	if err != nil && !os.IsNotExist(err) {
		s.fail("skill", "%v", err)
		return
	}
	exists := err == nil
	embedded, _ := codeindex.Mod.ReadFile(codeindex.SkillPath)
	if st.id != "" && st.active && st.hasSkill {
		switch {
		case !exists:
			s.item("skill", "provided by the plugin %s (no standalone copy)", st.id)
		case skillIsOurs(cur):
			if !s.dry {
				if err := os.Remove(target); err != nil {
					s.fail("skill", "%v", err)
					return
				}
				os.Remove(filepath.Dir(target)) // only when empty
			}
			s.item("skill", "%s the standalone copy %s (the plugin %s carries code-search)", s.did("removed", "would remove"), target, st.id)
		default:
			s.item("skill", "kept %s: it differs from every version this binary shipped, so it is not provably ours; the plugin %s carries code-search too, so the skill is listed twice until you delete that file", target, st.id)
		}
		return
	}
	why := "no plugin"
	if st.id != "" {
		why = "the plugin " + st.id + " is disabled or has no code-search skill"
	}
	switch {
	case !exists:
		if !s.dry {
			if err := writeSkill(target, embedded); err != nil {
				s.fail("skill", "%v", err)
				return
			}
		}
		s.item("skill", "%s %s (%s)", s.did("installed", "would install"), target, why)
	case string(cur) == string(embedded):
		s.item("skill", "%s is current (%s)", target, why)
	case skillIsOurs(cur):
		if !s.dry {
			if err := writeSkill(target, embedded); err != nil {
				s.fail("skill", "%v", err)
				return
			}
		}
		s.item("skill", "%s %s (an older shipped version)", s.did("updated", "would update"), target)
	default:
		s.item("skill", "kept %s: it differs from every version this binary shipped, so it is not overwritten", target)
	}
}

func writeSkill(target string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, body, 0o644)
}

// autoIndexOn reports whether the serving plugin's automatic runs are on, and
// whether that is known. A plugin installed in this run has its default (on).
func autoIndexOn(c *claudeRunner, st modState, settings string) (on, known bool) {
	if c != nil {
		if inputs, _, ok := c.pluginOptions(st.id); ok {
			return inputs["auto_index"] != "false", true
		}
	}
	enabled, auto := modAutoState(settings)
	return auto, enabled
}

func (s *setupRun) hooks(c *claudeRunner, st modState) {
	settings := filepath.Join(claudeDir(), "settings.json")
	events := hooks.Active(settings)
	list := strings.Join(events, ", ")
	if st.id == "" || !st.active {
		switch {
		case len(events) > 0:
			s.item("hooks", "kept (%s in %s trigger the automatic runs; no active plugin)", list, settings)
		default:
			s.item("hooks", "none; no active plugin, so nothing refreshes the index by itself: `code-index install-hooks` adds the command hooks")
		}
		return
	}
	on, known := true, true // a plugin that a dry run would install has the default
	if !st.fresh {
		on, known = autoIndexOn(c, st, settings)
	}
	switch {
	case len(events) == 0:
		s.item("hooks", "none (the plugin's automatic runs trigger the index)")
	case !known:
		s.item("hooks", "kept (%s in %s); cannot tell whether the plugin's auto_index is on", list, settings)
	case !on:
		s.item("hooks", "kept (%s in %s): the plugin's auto_index is off, so the hooks are the trigger", list, settings)
	default:
		after, changed, err := hooks.RenderUninstall(settings)
		if err != nil {
			s.item("hooks", "kept (%s in %s): %v", list, settings, err)
			return
		}
		if !changed {
			s.item("hooks", "none (the plugin's automatic runs trigger the index)")
			return
		}
		if !s.dry {
			if err := hooks.Write(settings, after); err != nil {
				s.fail("hooks", "%v", err)
				return
			}
		}
		s.item("hooks", "%s the code-index command hooks (%s) from %s; the plugin's automatic runs replace them", s.did("removed", "would remove"), list, settings)
	}
}

func (s *setupRun) config(write bool) {
	path := configPath()
	_, err := os.Stat(path)
	exists := err == nil
	switch {
	case exists:
		s.item("config", "%s exists; not modified", path)
	case !write:
		s.item("config", "no file at %s (languages are discovered on each run; --write-config writes one)", path)
	case s.dry:
		s.mark()
		s.item("config", "would write a starter config to %s", path)
	default:
		var buf strings.Builder
		if err := writeStarterConfig(path, &buf); err != nil {
			s.fail("config", "%v", err)
			return
		}
		s.mark()
		s.item("config", "wrote a starter config to %s", path)
		for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n")[1:] {
			fmt.Fprintf(s.out, "  %s\n", strings.TrimSpace(l))
		}
	}
}
