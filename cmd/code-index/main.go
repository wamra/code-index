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
		"index":         {cmdIndex, "index [PATH] [--embed] [--summarize] [--force] [--no-edges] [--quiet]   |   index --hook [--stdin-hook] [--event session|edit] [--status] [PATH]   (automatic run, see index.auto)"},
		"sweep":         {cmdSweep, "sweep [--embed] [--summarize] [--force] [--no-edges] [--quiet]"},
		"summarize":     {cmdSummarize, "summarize [TARGET] [--kind function|chunk|all] [--limit N] [--force] [--dry-run] [--quiet]   (TARGET: a file, a directory or a SYMBOL; calls the configured model)"},
		"chunks":        {cmdChunks, "chunks TARGET [--limit 20] [--json]   (TARGET: SYMBOL, a file path or path:line; the indexed chunks and their summaries)"},
		"search":        {cmdSearch, "search QUERY [--mode auto|vector|fts|hybrid] [--kind KIND] [--lang LANG] [--path SUBSTR] [--k 10] [--json]"},
		"show":          {cmdShow, "show SYMBOL [--source] [--json]   (SYMBOL: qualified name, name or path:line)"},
		"callers":       {cmdCallers, "callers SYMBOL [--exact] [--json]   (who calls SYMBOL)"},
		"callees":       {cmdCallees, "callees SYMBOL [--exact] [--json]   (what SYMBOL calls)"},
		"impact":        {cmdImpact, "impact SYMBOL [--depth 3] [--exact] [--json]   |   impact --diff [REF] [--depth 3] [--limit N] [--exact] [--json]   (transitive callers; --diff: of the symbols changed against REF, default HEAD, in the working tree)"},
		"map":           {cmdMap, "map [--limit 10] [--resolution 1.0] [--exact] [--json]   |   map --report [FILE]   (subsystem map of the call graph: communities, hubs; the report defaults to <root>/.index/MAP.md)"},
		"path":          {cmdPath, "path FROM TO [--exact] [--json]   (shortest call path)"},
		"vacuum":        {cmdVacuum, "vacuum   (checkpoint and VACUUM the index database under the run locks)"},
		"stats":         {cmdStats, "stats [--brief]"},
		"doctor":        {cmdDoctor, "doctor"},
		"config":        {cmdConfig, "config [init [--force]]"},
		"install-skill": {cmdInstallSkill, "install-skill [--dir SKILLS_DIR] [--dry-run]   (writes the code-search skill, default ~/.claude/skills)"},
		"install-hooks": {cmdInstallHooks, "install-hooks [--settings PATH] [--binary PATH] [--dry-run] [--uninstall]   (Claude Code command hooks that run `index --hook`, for use without the mod)"},
		"install-mod":   {cmdInstallMod, "install-mod [--dir DIR] [--binary PATH] [--dry-run] [--uninstall]   (installs the Claude Code mod: search tools and /code; needs claude on PATH)"},
		"setup":         {cmdSetup, "setup [--no-mod] [--no-skill] [--write-config] [--dry-run] [--binary PATH]   (make this machine converge to one code-index, one plugin copy, one skill, one trigger; what the installer scripts run)"},
		"version":       {cmdVersion, "version"},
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
