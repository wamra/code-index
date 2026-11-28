package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/wamra/code-index/internal/hooks"
)

// claudeDir is Claude Code's settings folder: $CLAUDE_CONFIG_DIR, else ~/.claude.
func claudeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".claude")
}

func cmdInstallHooks(args []string, out, errw io.Writer) int {
	fs := newFlags("install-hooks", errw)
	settings := fs.String("settings", "", "settings.json to edit (default: $CLAUDE_CONFIG_DIR or ~/.claude, then settings.json)")
	binary := fs.String("binary", "", "binary the hooks run (default: this executable)")
	dry := fs.Bool("dry-run", false, "print the diff and change nothing")
	uninstall := fs.Bool("uninstall", false, "remove the code-index hooks (and nothing else)")
	force := fs.Bool("force", false, "write the hooks even though the code-index-search plugin is enabled and runs the index itself (every trigger would then start two runs)")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 0 {
		return 2
	}
	path := *settings
	if path == "" {
		path = filepath.Join(claudeDir(), "settings.json")
	}
	var after []byte
	var changed bool
	if *uninstall {
		after, changed, err = hooks.RenderUninstall(path)
	} else {
		if on, auto := modAutoState(pluginSettingsFiles(path)...); on && auto && !*force {
			return fail(errw, "install-hooks: the %s plugin is enabled and already starts the index runs (session start, after edits); these hooks would start every run twice. Manage the plugin with /plugin (or `claude plugin update|disable|uninstall %s@<marketplace>`). Use --force to write the hooks anyway, or turn the plugin option auto_index off first", modPluginName, modPluginName)
		}
		var bin string
		if bin, err = modBinary(*binary); err != nil {
			return fail(errw, "install-hooks: %v", err)
		}
		after, changed, err = hooks.Render(path, bin)
	}
	if err != nil {
		return fail(errw, "install-hooks: %v (the file was not changed)", err)
	}
	verb := "installed"
	if *uninstall {
		verb = "removed"
	}
	if !changed {
		if *uninstall {
			fmt.Fprintf(out, "%s: no code-index hooks to remove\n", path)
		} else {
			fmt.Fprintf(out, "%s: the code-index hooks are already installed (SessionStart, PostToolUse); nothing to do\n", path)
		}
		return 0
	}
	if *dry {
		before, _ := os.ReadFile(path)
		fmt.Fprintf(out, "dry run: %s would change; nothing was written\n", path)
		hooks.Diff(out, path, before, after)
		return 0
	}
	if err := hooks.Write(path, after); err != nil {
		return fail(errw, "install-hooks: %v", err)
	}
	fmt.Fprintf(out, "%s: %s the code-index hooks\n", path, verb)
	if !*uninstall {
		fmt.Fprintln(out, "use these OR the mod's automatic runs, not both (both is harmless, the lock and debounce keep it cheap, but wasteful); `code-index doctor` shows which is active")
	}
	return 0
}
