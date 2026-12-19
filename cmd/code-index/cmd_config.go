package main

import (
	"encoding/json"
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
	asJSON := fs.Bool("json", false, "print config/1 JSON: the effective configuration and the keys `config set` can change, with their values; with set, the result")
	global := fs.Bool("global", false, "set: write the top level of the central file (every repo) instead of this repo's entry")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	path := configPath()
	switch {
	case len(pos) == 0 && *asJSON:
		return configJSON(path, out, errw)
	case len(pos) > 0 && pos[0] == "set":
		return configSet(path, pos[1:], *global, *asJSON, out, errw)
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
	fmt.Fprintln(errw, "config: usage: config [--json] | init [--force] | upgrade [--write] | set [--global] [--json] KEY=VALUE...")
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

// configJSON prints the config/1 document: the effective configuration as
// `config` prints it, and for each settable key its type, current value and default.
func configJSON(path string, out, errw io.Writer) int {
	root := cwdRoot()
	c, src, notes, err := config.LoadLayeredDiscover(path, root, os.Getenv, discovery())
	printNotes(errw, notes)
	if err != nil {
		return fail(errw, "config: %v", err)
	}
	r := c.Resolved()
	if err := r.Validate(); err != nil {
		return fail(errw, "config: %v", err)
	}
	type settable struct {
		Key     string   `json:"key"`
		Type    string   `json:"type"`
		Enum    []string `json:"enum,omitempty"`
		Value   any      `json:"value"`
		Default any      `json:"default"`
		// Source says where the value comes from: env:NAME, repo file, central
		// file (repos entry), central file, preset (the capacity preset's
		// default) or default. Only an explicit key is ever written by config set.
		Source string `json:"source"`
		Help   string `json:"help"`
	}
	sources := config.KeySources(path, root, r, os.Getenv)
	var keys []settable
	for _, s := range config.Settable {
		keys = append(keys, settable{s.Key, s.Type, s.Enum, s.Current(r), s.Default(), sources[s.Key], s.Help})
	}
	doc := struct {
		Schema    string          `json:"schema"`
		File      string          `json:"file"`
		Effective json.RawMessage `json:"effective"`
		Preset    string          `json:"preset"`
		Settable  []settable      `json:"settable"`
	}{"config/1", path, config.Effective(c, src, os.Getenv, workspace.DBPath(root, homeDir(), c.Paths.DB, os.Getenv)), r.PresetLine(), keys}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return fail(errw, "config: %v", err)
	}
	return 0
}

// configSet is `config set [--global] KEY=VALUE...`: it changes whitelisted keys
// in the central config file (see config.ApplyPairs). An empty VALUE removes the
// key. An unknown key or a value of the wrong shape exits 2 and writes nothing.
func configSet(path string, args []string, global, asJSON bool, out, errw io.Writer) int {
	pairs, err := config.ParsePairs(args)
	if err != nil {
		fmt.Fprintf(errw, "config set: %v\n", err)
		return 2
	}
	res, err := config.ApplyPairs(path, cwdRoot(), global, pairs)
	if err != nil {
		return fail(errw, "config set: %v", err)
	}
	if asJSON {
		type change struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}
		doc := struct {
			Schema  string   `json:"schema"`
			File    string   `json:"file"`
			Scope   string   `json:"scope"`
			Repo    string   `json:"repo,omitempty"`
			Backup  string   `json:"backup,omitempty"`
			Changed []change `json:"changed"`
		}{"config-set/1", res.File, res.Scope, res.Entry, res.Backup, []change{}}
		for _, p := range res.Changed {
			doc.Changed = append(doc.Changed, change{p.Key, p.Value})
		}
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		_ = enc.Encode(doc)
		return 0
	}
	where := "for every repo"
	if res.Scope == "repo" {
		where = "for " + res.Entry
	}
	for _, p := range res.Changed {
		if p.Value == "" {
			fmt.Fprintf(out, "removed %s %s\n", p.Key, where)
		} else {
			fmt.Fprintf(out, "set %s=%s %s\n", p.Key, p.Value, where)
		}
	}
	fmt.Fprintf(out, "wrote %s", res.File)
	if res.Backup != "" {
		fmt.Fprintf(out, " (previous file kept as %s)", res.Backup)
	}
	fmt.Fprintln(out)
	return 0
}
