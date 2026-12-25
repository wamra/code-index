// Command code-index indexes the symbols of a source tree through language
// servers and searches them.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"runtime/pprof"
	"sort"
)

// version is set at release time with -ldflags "-X main.version=...".
var version = ""

// versionString is the version `code-index version` prints.
func versionString() string {
	v := version
	if v == "" {
		v = "dev"
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			v = bi.Main.Version
		}
	}
	return v
}

func cmdVersion(_ []string, out, _ io.Writer) int {
	fmt.Fprintln(out, "code-index", versionString())
	return 0
}

type command struct {
	run  func(args []string, out, errw io.Writer) int
	help string
}

var commands map[string]command

func init() {
	commands = map[string]command{
		"index":     {cmdIndex, "index [PATH] [--embed | --no-embed] [--summarize] [--force] [--no-edges] [--quiet]   |   index --hook [--stdin-hook] [--event session|edit] [--status] [PATH]   (automatic run, see index.auto)   (embeds by itself only with the built-in local embedder, while Ollama answers: --no-embed skips it, --embed also embeds with a configured embedder)"},
		"sweep":     {cmdSweep, "sweep [--embed | --no-embed] [--summarize] [--force] [--no-edges] [--quiet]"},
		"summarize": {cmdSummarize, "summarize [TARGET] [--kind function|chunk|all] [--limit N] [--force] [--dry-run] [--quiet]   (TARGET: a file, a directory or a SYMBOL; calls the configured model)"},
		"chunks":    {cmdChunks, "chunks TARGET [--limit 20] [--json]   (TARGET: SYMBOL, a file path or path:line; the indexed chunks and their summaries)"},
		"search":    {cmdSearch, "search QUERY [--mode auto|vector|fts|hybrid] [--kind KIND] [--lang LANG] [--path TEXT|GLOB|re:REGEX] [--k 10] [--within SYMBOL [--within-dir in|out|both] [--within-depth 3]] [--rank-centrality] [--json [--explain [--explain-terms]]]   (--within: only hits in the call-graph neighbourhood of SYMBOL; --rank-centrality: add a call-graph fan-in leg to the ranking)"},
		"similar":   {cmdSimilar, "similar SYMBOL [--k 10] [--path TEXT|GLOB|re:REGEX] [--same-file] [--json]   (the code nearest to SYMBOL by stored vector, for duplicate detection; its own file is left out unless --same-file)"},
		"show":      {cmdShow, "show SYMBOL [--source] [--json]   (SYMBOL: qualified name, name or path:line)"},
		"callers":   {cmdCallers, "callers SYMBOL [--exact] [--json]   (who calls SYMBOL)"},
		"callees":   {cmdCallees, "callees SYMBOL [--exact] [--json]   (what SYMBOL calls)"},
		"impact":    {cmdImpact, "impact SYMBOL [--depth 3] [--kinds calls,implements,extends,imports] [--exact] [--json]   |   impact --diff [REF] [--depth 3] [--kinds calls,implements,extends,imports] [--limit N] [--exact] [--json]   (transitive callers; --diff: of the symbols changed against REF, default HEAD, in the working tree; --kinds adds type relations and the files that import the symbol's file or package, default calls)"},
		"map":       {cmdMap, "map [--limit 10] [--resolution 1.0] [--exact] [--json]   |   map --report [FILE]   (subsystem map of the call graph: communities, hubs; the report defaults to <root>/.index/MAP.md)"},
		"graph":     {cmdGraph, "graph TARGET [--dir in|out|both] [--depth 2] [--cap 25] [--level symbol|file|package] [--kinds calls,implements,extends,uses (imports too with --level file|package)] [--tests] [--exact] [--budget 10000] [--json]   (neighbourhood of TARGET in the call graph and the type relations, both directions, one edge per pair; --kinds implements,extends: the type hierarchy (--dir out supertypes, --dir in subtypes); --level file|package: dependencies between files or directories from call edges; --tests: the tests that reach TARGET)"},
		"usages":    {cmdUsages, "usages SYMBOL [--kind call,read,write,type,other] [--path TEXT|GLOB|re:REGEX] [--cap 50] [--budget 10000] [--via-implementations] [--json]   (every site that uses SYMBOL, grouped by kind (call, read, write, type, other) and file, with the enclosing symbol, and a line that says whether the answer is complete for the workspace; use it before a rename; reads and writes come from the language server's references, filled by `index` while index.usages is true)"},
		"deps":      {cmdDeps, "deps TARGET [--dir in|out|both] [--depth 2] [--level file|package] [--kinds imports,calls,implements,extends] [--external] [--cycles] [--cap 25] [--budget 10000] [--exact] [--json]   (what TARGET depends on and who depends on it, rolled up from import edges and symbol edges; every dependency says which kinds and how many; --external: modules outside the workspace; --cycles: dependency cycles under TARGET, a directory, . for all)"},
		"path":      {cmdPath, "path FROM TO [--exact] [--json]   (shortest call path)"},
		"repos":     {cmdRepos, "repos [--json]   (every indexed repo on this machine, from the repos.d registry beside the config file; entries whose database is gone are skipped)"},
		"vacuum":    {cmdVacuum, "vacuum   (checkpoint and VACUUM the index database under the run locks)"},
		"stats":     {cmdStats, "stats [--brief]"},
		"status":    {cmdStatus, "status [--json] [--detail]"},
		"vectors":   {cmdVectors, "vectors [--json] [--limit 20000] [--dims 2]   (a sample of the stored chunk vectors reduced by PCA, for a map; caches the projection basis beside the index)"},
		"doctor":    {cmdDoctor, "doctor"},
		"config":    {cmdConfig, "config [--json]   |   config init [--force]   |   config upgrade [--write]   |   config set [--global] [--json] KEY=VALUE...   (--json: the effective config and the settable keys; upgrade: a config file written by an older `config init` pins embeddings off, shows the fix as a diff, --write applies it and keeps a .bak; set: changes whitelisted keys in the central file for this repo, or every repo with --global, validates first, keeps a .bak, an empty VALUE removes the key)"},
		"version":   {cmdVersion, "version"},
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: code-index <command> [flags]")
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintln(w, "  "+commands[n].help)
	}
	fmt.Fprintln(w, "path patterns (index.include, index.ignore in the config; search --path): a gitignore-style glob, or re:REGEX for a Go regular expression tested unanchored on the slash-separated path from the repo root; see `code-index config init`")
}

func run(args []string, out, errw io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		usage(errw)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	c, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(errw, "code-index: unknown command %q\n", args[0])
		usage(errw)
		return 2
	}
	return c.run(args[1:], out, errw)
}

func main() { os.Exit(runProfiled(os.Args[1:], os.Stdout, os.Stderr)) }

// EnvCPUProfile names a file to which a run writes a CPU profile (read it with
// `go tool pprof -top code-index FILE`).
const EnvCPUProfile = "CODE_INDEX_CPUPROFILE"

// runProfiled is run with a CPU profile written to $CODE_INDEX_CPUPROFILE when
// that is set. A file that cannot be created or a profile that cannot start is
// reported on errw and the command runs unprofiled.
func runProfiled(args []string, out, errw io.Writer) int {
	path := os.Getenv(EnvCPUProfile)
	if path == "" {
		return run(args, out, errw)
	}
	f, err := os.Create(path)
	if err != nil {
		fmt.Fprintf(errw, "code-index: %s: %v\n", EnvCPUProfile, err)
		return run(args, out, errw)
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		fmt.Fprintf(errw, "code-index: %s: %v\n", EnvCPUProfile, err)
		f.Close()
		return run(args, out, errw)
	}
	code := run(args, out, errw)
	pprof.StopCPUProfile()
	if err := f.Close(); err != nil {
		fmt.Fprintf(errw, "code-index: %s: %v\n", EnvCPUProfile, err)
	}
	return code
}

func newFlags(name string, errw io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errw)
	return fs
}

// parseInterspersed parses flags that may appear before or after positional
// arguments and returns the positionals. A "--" ends the flags: everything
// after it is positional, even when it starts with a dash.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	var tail []string
	for i, a := range args {
		if a == "--" {
			args, tail = args[:i:i], args[i+1:]
			break
		}
	}
	got, err := parseLeading(fs, args, pos)
	if err != nil {
		return nil, err
	}
	return append(got, tail...), nil
}

func parseLeading(fs *flag.FlagSet, args []string, pos []string) ([]string, error) {
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}
