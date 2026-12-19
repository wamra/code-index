package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/workspace"
)

// cmdConfig prints the effective configuration, or with `init` writes a
// starter config file with the language servers found on this machine (the
// same languages and extractors the effective configuration uses on its own
// while no file defines a language). `upgrade` shows (and with --write
// applies) the removal of the embedder pin an older `init` wrote.
func cmdConfig(args []string, out, errw io.Writer) int {
	fs := newFlags("config", errw)
	force := fs.Bool("force", false, "init: overwrite an existing config file")
	write := fs.Bool("write", false, "upgrade: write the upgraded file (the old one is kept as a .bak); without it only the diff is shown")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	path := configPath()
	switch {
	case len(pos) == 0:
		c, src, notes, err := config.LoadLayeredDiscover(path, cwdRoot(), envWithPluginOptions, discovery())
		printNotes(errw, notes)
		if err != nil {
			return fail(errw, "config: %v", err)
		}
		if err := c.Resolved().Validate(); err != nil {
			return fail(errw, "config: %v", err)
		}
		root := cwdRoot()
		out.Write(config.Effective(c, src, os.Getenv, workspace.DBPath(root, homeDir(), c.Paths.DB, os.Getenv)))
		return 0
	case len(pos) == 1 && pos[0] == "init":
		if _, err := os.Stat(path); err == nil && !*force {
			return fail(errw, "config init: %s exists (use --force to overwrite)", path)
		}
		if err := writeStarterConfig(path, out); err != nil {
			return fail(errw, "config init: %v", err)
		}
		return 0
	case len(pos) == 1 && pos[0] == "upgrade":
		return configUpgrade(path, *write, out, errw)
	}
	fmt.Fprintln(errw, "config: usage: config [init [--force] | upgrade [--write]]")
	return 2
}

// writeStarterConfig writes a starter config file at path (replacing any file
// there; callers check first) with the language servers found on this machine,
// and tells what it found on out.
func writeStarterConfig(path string, out io.Writer) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	langs, exs := config.Discover(homeDir(), lookPath)
	if err := os.WriteFile(path, config.Init(langs, exs), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(out, "wrote %s\n", path)
	if len(langs) == 0 {
		fmt.Fprintln(out, "no known language server found on PATH; add entries under \"languages\" by hand")
	}
	resolved := config.Config{Languages: langs, Extractors: exs}
	for _, n := range sortedKeys(langs) {
		var parts []string
		for _, ne := range resolved.ExtractorsFor(n) {
			parts = append(parts, fmt.Sprintf("%s (%s: %s)", ne.Name, ne.Type, ne.Argv[0]))
		}
		fmt.Fprintf(out, "  language %s: %s\n", n, strings.Join(parts, ", "))
	}
	return nil
}
