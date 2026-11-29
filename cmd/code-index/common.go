package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/workspace"
)

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

// lookPath finds the language servers and extractors that zero-configuration
// discovery probes for; tests replace it so that a run does not depend on what
// is installed on the machine.
var lookPath = exec.LookPath

// discovery is the zero-configuration fallback: while no config file defines a
// language (and none sets "languages": {}) the effective languages are what config
// init would write for this machine.
func discovery() *config.Discovery { return &config.Discovery{Home: homeDir(), LookPath: lookPath} }

// configPath is the global config file.
func configPath() string { return config.Path(homeDir(), os.Getenv) }

// cwdRoot is the repo root of the working directory (for a non-git directory,
// the nearest ancestor that already has an index).
func cwdRoot() string {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	return workspace.FindIndexed(cwd)
}

// loadConfig returns the effective (resolved, validated) configuration for the
// repo at root: the central file, its repos entry for root and
// <root>/.index/config.json merged (config.LoadLayered). The notes say what the
// trust rule ignored; callers that print them use printNotes.
func loadConfig(root string) (config.Config, config.Sources, []string, error) {
	c, src, notes, err := config.LoadLayeredDiscover(configPath(), root, os.Getenv, discovery())
	if err != nil {
		return config.Config{}, nil, nil, err
	}
	c = c.Resolved()
	if err := c.Validate(); err != nil {
		return config.Config{}, nil, notes, fmt.Errorf("config: %w", err)
	}
	return c, src, notes, nil
}

// printNotes writes the config notes to w, one per line.
func printNotes(w io.Writer, notes []string) {
	for _, n := range notes {
		fmt.Fprintf(w, "note: %s\n", n)
	}
}

// newEmbedder builds the configured embedder, or nil when embeddings are not
// enabled. When the model's vector size is unknown and st is given, the
// index's stored size is used.
func newEmbedder(cfg config.Config, st *store.Store) (provider.Embedder, error) {
	if !cfg.EmbedEnabled() {
		return nil, nil
	}
	ec := cfg.Embed.EmbedConfig
	if ec.Dims == 0 && st != nil {
		if d, err := st.VecDims(context.Background()); err == nil {
			ec.Dims = d
		}
	}
	return provider.NewEmbedder(ec)
}

// dbFor is the index database of the repo at root: CODE_INDEX_DB, else paths.db
// of the layered config (so a repo file's paths count only when the repo is
// trusted, or when it is a bare file name), else <root>/.index/code.db. Only
// the files are read, not validated, so a mistake elsewhere in the config cannot
// move the database; a file that is not valid JSON is an error, and so is a
// paths.db bare name that cannot be a file name. When the configured database
// does not exist yet and the repo has one at the default location, that one is
// moved there (adoptDefaultDB). cfgNotes are what the trust rule ignored, mv.Notes
// what the move did or refused; callers print them (printNotes).
func dbFor(root string) (db string, cfgNotes []string, mv adoption, err error) {
	db, cfgNotes, err = resolveDB(root, os.Getenv)
	if err != nil {
		return "", cfgNotes, adoption{}, err
	}
	return db, cfgNotes, adoptDefaultDB(root, db), nil
}

// resolveDB is dbFor without the move: where the index of the repo at root is,
// by the layered config evaluated for that root and the variables getenv gives.
// It touches no file other than reading the config files.
func resolveDB(root string, getenv func(string) string) (db string, cfgNotes []string, err error) {
	c, _, cfgNotes, err := config.LoadLayered(configPath(), root, getenv)
	if err != nil {
		return "", nil, err
	}
	if err := workspace.ValidateDB(c.Paths.DB); err != nil {
		return "", cfgNotes, fmt.Errorf("config %s: %w", configPath(), err)
	}
	return workspace.DBPath(root, homeDir(), c.Paths.DB, getenv), cfgNotes, nil
}

// openExisting opens the index of the repo that contains the working
// directory (found by walking up to the nearest .git; its database is dbFor) and
// returns the repo root. Config notes and the notes of a database move go to errw.
func openExisting(errw io.Writer) (*store.Store, string, error) {
	root := cwdRoot()
	p, cfgNotes, mv, err := dbFor(root)
	printNotes(errw, cfgNotes)
	printNotes(errw, mv.Notes)
	if err != nil {
		return nil, "", err
	}
	if _, err := os.Stat(p); err != nil {
		return nil, "", fmt.Errorf("no index for %s (looked for %s); run `code-index index`", root, p)
	}
	st, err := store.Open(p)
	if err != nil {
		return nil, "", fmt.Errorf("open index: %w", err)
	}
	// The root recorded in the index is used only when the user chose the database
	// with CODE_INDEX_DB; an index found inside a repo (it can arrive with a clone)
	// never moves the root that config and source reads are resolved against.
	if r, _ := st.Meta(context.Background(), "root"); r != "" && os.Getenv("CODE_INDEX_DB") != "" {
		root = r
	}
	return st, root, nil
}

func fail(errw io.Writer, format string, a ...any) int {
	fmt.Fprintf(errw, format+"\n", a...)
	return 1
}
