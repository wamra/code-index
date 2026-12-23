// Package config loads the code-index configuration: an optional JSON file
// overridden by environment variables.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/ignore"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/workspace"
)

// DefaultMaxFileSize is index.max_file_size when unset (bytes).
const DefaultMaxFileSize = 1 << 20

// DefaultBodyMaxFileSize is index.body_max_file_size when unset (bytes): files larger
// than this are indexed as usual but get no body text.
const DefaultBodyMaxFileSize = 256 << 10

// DefaultIgnore are the index.ignore globs used when the file sets none.
var DefaultIgnore = []string{".git", "node_modules", "vendor", "dist", "build", "__pycache__", ".venv", "target"}

// DefaultSecretIgnore are file and directory patterns that are never indexed
// unless the central config replaces the list with index.secret_ignore. They
// are matched separately from .gitignore and index.ignore, so a negation in
// either cannot bring them back. Matching is case-insensitive.
var DefaultSecretIgnore = []string{".env", ".env.*", "*.pem", "*.key", "id_rsa*", "id_ed25519*", "*.p12", "*.pfx",
	".npmrc", ".netrc", "credentials*", "*.kdbx", ".aws/", ".ssh/"}

// SecretPatterns returns the secret-file patterns in force.
func (i Index) SecretPatterns() []string {
	if i.SecretIgnore != nil {
		return append([]string(nil), *i.SecretIgnore...)
	}
	return append([]string(nil), DefaultSecretIgnore...)
}

// Embed is the "embed" section: the provider settings plus an on/off switch.
// Enabled left unset means "on" when a provider or model is given. With neither
// (and no base_url beyond this machine) it means the built-in default: a local
// Ollama with the default model, used only while it answers and has the model
// (see Config.EmbedImplicit). embed.enabled false, or CODE_INDEX_EMBED=off,
// turns embeddings off.
type Embed struct {
	Enabled *bool `json:"enabled,omitempty"`
	// Summaries (default true) also embeds the LLM summaries, so search finds code by what its summary says;
	// false embeds chunks only and leaves existing summary vectors out of search.
	Summaries *bool `json:"summaries,omitempty"`
	provider.EmbedConfig
}

// Language is one language server entry; same shape as a Claude Code plugin's
// .lsp.json entry plus the fields below.
type Language struct {
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	// Env adds environment variables for the server process (like .lsp.json "env").
	Env             map[string]string `json:"env,omitempty"`
	Extensions      []string          `json:"extensions"`
	LanguageID      string            `json:"language_id,omitempty"`
	StartupTimeoutS int               `json:"startup_timeout_s,omitempty"`
	RequestTimeoutS int               `json:"request_timeout_s,omitempty"`
	// Extractor names the extractor(s) of the language: one name or an array
	// of names, defined in Config.Extractors or built in ("powershell-ast": call
	// graph, aliases and dynamic calls from the PowerShell parser). With the
	// legacy Command field set, the language server is an implicit lsp
	// extractor that runs first (extractors/README.md).
	Extractor ExtractorNames `json:"extractor,omitempty"`
}

// DefaultDB is paths.db when unset: the index database of a repo.
const DefaultDB = "{root}/.index/code.db"

// Paths is the "paths" section. An empty value means the default. A bare name
// (no path separator, not "~", no "{root}": "myindex.sqlite") is a file inside
// <root>/.index/. Any other value is a path: a leading "~" is the home
// directory, "{root}" the repo root and a relative value is relative to the repo
// root. CODE_INDEX_DB overrides db and is always read as a path.
type Paths struct {
	DB string `json:"db,omitempty"` // the index database of the repo
	// Peers are other repo roots whose indexes `search --peers` also searches
	// (absolute or "~/" paths; see ExpandPeer). CODE_INDEX_PEERS replaces the list.
	// An untrusted repo file cannot set it. nil means "not set", [] clears an earlier list.
	Peers []string `json:"peers,omitempty"`
}

// Defaults of the search section.
const (
	DefaultSearchK              = 10
	DefaultRRFK                 = 60
	DefaultCandidateMultiplier  = 3
	DefaultMinCandidates        = 30
	DefaultPathFilterMultiplier = 5
	DefaultPathFilterMax        = 1000
	DefaultEmbedTimeoutMS       = 3000
	DefaultMaxTerms             = 24
)

// SearchConfig is the "search" section: the knobs that change no stored data.
// Zero means the default. The --k flag of `search` wins over default_k.
type SearchConfig struct {
	DefaultK             int `json:"default_k,omitempty"`              // hits when --k is not given
	RRFK                 int `json:"rrf_k,omitempty"`                  // reciprocal-rank-fusion constant
	CandidateMultiplier  int `json:"candidate_multiplier,omitempty"`   // candidates per leg: this times k ...
	MinCandidates        int `json:"min_candidates,omitempty"`         // ... but at least this many
	PathFilterMultiplier int `json:"path_filter_multiplier,omitempty"` // vector candidates are multiplied by this when --path filters afterwards ...
	PathFilterMax        int `json:"path_filter_max,omitempty"`        // ... up to this many
	EmbedTimeoutMS       int `json:"embed_timeout_ms,omitempty"`       // how long a query waits for its embedding before falling back to full text
	MaxTerms             int `json:"max_terms,omitempty"`              // query terms used for full-text matching
	// IncludePeers makes `search` also search paths.peers without --peers (default false).
	// An untrusted repo file cannot turn it on.
	IncludePeers *bool `json:"include_peers,omitempty"`
	// RankCentrality adds a call-graph fan-in leg to the rank fusion (default false; `search --rank-centrality` turns it on for one call).
	RankCentrality *bool `json:"rank_centrality,omitempty"`
}

// IncludePeersOn reports whether search.include_peers is on (default false).
func (s SearchConfig) IncludePeersOn() bool { return s.IncludePeers != nil && *s.IncludePeers }

// RankCentralityOn reports whether search.rank_centrality is on (default false).
func (s SearchConfig) RankCentralityOn() bool { return s.RankCentrality != nil && *s.RankCentrality }

// Resolved returns s with the defaults filled in.
func (s SearchConfig) Resolved() SearchConfig {
	def := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	def(&s.DefaultK, DefaultSearchK)
	def(&s.RRFK, DefaultRRFK)
	def(&s.CandidateMultiplier, DefaultCandidateMultiplier)
	def(&s.MinCandidates, DefaultMinCandidates)
	def(&s.PathFilterMultiplier, DefaultPathFilterMultiplier)
	def(&s.PathFilterMax, DefaultPathFilterMax)
	def(&s.EmbedTimeoutMS, DefaultEmbedTimeoutMS)
	def(&s.MaxTerms, DefaultMaxTerms)
	return s
}

// validate rejects negative values; prefix names the enclosing entry.
func (s SearchConfig) validate(prefix string) error {
	for _, n := range []struct {
		key string
		v   int
	}{{"default_k", s.DefaultK}, {"rrf_k", s.RRFK}, {"candidate_multiplier", s.CandidateMultiplier},
		{"min_candidates", s.MinCandidates}, {"path_filter_multiplier", s.PathFilterMultiplier}, {"path_filter_max", s.PathFilterMax},
		{"embed_timeout_ms", s.EmbedTimeoutMS}, {"max_terms", s.MaxTerms}} {
		if n.v < 0 {
			return fmt.Errorf("%ssearch.%s must not be negative, got %d", prefix, n.key, n.v)
		}
	}
	return nil
}

// Values of index.auto.
const (
	AutoOff     = "off"     // no automatic runs
	AutoSession = "session" // at session start only
	AutoEdit    = "edit"    // at session start and after file edits
)

// Defaults of the automatic-run keys of the index section.
const (
	DefaultAuto           = AutoEdit
	DefaultAutoDebounceMS = 10000
	DefaultAutoDeadlineS  = 120
	DefaultAutoModelS     = 600
)

// Index is the "index" section. The auto* keys steer `index --hook` (the
// automatic runs started by the plugin); a manual `index` is
// not affected by them. AutoEmbed and AutoSummarize spend money or compute, so
// an untrusted repo file cannot set them (gateLayer); they are pointers so that
// "not set" differs from false.
type Index struct {
	// Ignore are path patterns skipped in addition to .gitignore: gitignore-style
	// globs, or regular expressions written "re:<RE2>" (tested unanchored against
	// the slash-separated path relative to the repo root, files and directories).
	// Layers add up: a later layer's patterns are appended to the earlier list
	// (duplicates dropped, later patterns win); a layer that leaves the key out
	// changes nothing; "ignore": [] clears the defaults and the earlier list when
	// it comes from a trusted file, and does nothing in an untrusted repo file.
	Ignore []string `json:"ignore,omitempty"`
	// Include, when not empty, restricts indexing to files whose relative path
	// matches at least one pattern (a glob or "re:<RE2>", same syntax as Ignore).
	// It only narrows: a file must still be of a configured language and pass
	// .gitignore, Ignore and SecretIgnore. nil means no restriction; a layer that
	// leaves the key out keeps the earlier list, and an explicit empty list in a
	// trusted file clears it.
	Include        []string `json:"include,omitempty"`
	MaxFileSize    int64    `json:"max_file_size,omitempty"`
	Auto           string   `json:"auto,omitempty"`             // off, session or edit (default edit)
	AutoDebounceMS int      `json:"auto_debounce_ms,omitempty"` // minimum gap between automatic runs for one repo
	AutoEmbed      *bool    `json:"auto_embed,omitempty"`       // automatic runs also embed (default false)
	AutoSummarize  *bool    `json:"auto_summarize,omitempty"`   // automatic runs also summarize (default false)
	AutoDeadlineS  int      `json:"auto_deadline_s,omitempty"`  // wall-clock bound of one automatic run
	AutoModelS     int      `json:"auto_model_s,omitempty"`     // time limit of the embed and summarize stages of one automatic run (0 = plugin option, else 600)
	// AutoCreate lets an automatic run build the index of a git repo that has
	// none yet (default true). An untrusted repo file can only switch it off.
	AutoCreate *bool `json:"auto_create,omitempty"`
	// SecretIgnore replaces DefaultSecretIgnore when set (an empty list turns the
	// secret-file ignores off). Only the central file may set it; a repo file
	// that does is told it was ignored.
	SecretIgnore *[]string `json:"secret_ignore,omitempty"`
	// BodySearch (default true) stores the text of every indexed file in line windows
	// that search matches, comments and literals included. A repo file can only switch
	// it off.
	BodySearch *bool `json:"body_search,omitempty"`
	// BodyMaxFileSize is the largest file (bytes, default DefaultBodyMaxFileSize) that
	// gets body text. A repo file can only lower it.
	BodyMaxFileSize int64 `json:"body_max_file_size,omitempty"`
	// TextFallback (default true) indexes the files of common source-code extensions that
	// no configured language covers as plain text (lang "text": full-text and vector search,
	// no symbols, no edges). A repo file can only switch it off.
	TextFallback *bool `json:"text_fallback,omitempty"`
	// Usages (default true) stores the non-call references of every symbol, for the
	// `usages` command. false stops refreshing them and removes nothing. A repo file
	// can only switch it off.
	Usages *bool `json:"usages,omitempty"`
	// Imports (default true) runs the import providers (go list and gopls, tsc, pyright, clangd, swiftc) after the
	// symbols and stores the imports of each file as `imports` edges. A repo file can only switch it off.
	Imports *bool `json:"imports,omitempty"`
}

// UsagesOn reports whether usages are collected (default true).
func (x Index) UsagesOn() bool { return x.Usages == nil || *x.Usages }

// BodySearchOn reports whether body text is indexed and searched (default true).
func (x Index) BodySearchOn() bool { return x.BodySearch == nil || *x.BodySearch }

// TextFallbackOn reports whether uncovered source files are indexed as plain text (default true).
func (x Index) TextFallbackOn() bool { return x.TextFallback == nil || *x.TextFallback }

// ImportsOn reports whether the import providers run (default true).
func (x Index) ImportsOn() bool { return x.Imports == nil || *x.Imports }

// resolved fills the defaults of the index section.
func (x Index) resolved() Index {
	if x.BodyMaxFileSize <= 0 {
		x.BodyMaxFileSize = DefaultBodyMaxFileSize
	}
	if x.BodySearch == nil {
		t := true
		x.BodySearch = &t
	}
	if x.TextFallback == nil {
		t := true
		x.TextFallback = &t
	}
	if x.Usages == nil {
		t := true
		x.Usages = &t
	}
	if x.Imports == nil {
		t := true
		x.Imports = &t
	}
	if x.Ignore == nil {
		x.Ignore = append([]string(nil), DefaultIgnore...)
	}
	if x.MaxFileSize <= 0 {
		x.MaxFileSize = DefaultMaxFileSize
	}
	if x.Auto == "" {
		x.Auto = DefaultAuto
	}
	if x.AutoDebounceMS == 0 {
		x.AutoDebounceMS = DefaultAutoDebounceMS
	}
	if x.AutoDeadlineS == 0 {
		x.AutoDeadlineS = DefaultAutoDeadlineS
	}
	if x.AutoModelS == 0 {
		x.AutoModelS = DefaultAutoModelS
	}
	if x.AutoCreate == nil {
		t := true
		x.AutoCreate = &t
	}
	f := false
	if x.AutoEmbed == nil {
		x.AutoEmbed = &f
	}
	if x.AutoSummarize == nil {
		x.AutoSummarize = &f
	}
	return x
}

// IgnoreMatcher compiles Ignore (globs and "re:" regular expressions).
func (x Index) IgnoreMatcher() (*ignore.Matcher, error) {
	m, err := ignore.ParseList(x.Ignore)
	if err != nil {
		return nil, fmt.Errorf("index.ignore: %w", err)
	}
	return m, nil
}

// IncludeMatcher compiles Include; the matcher is nil when Include is empty
// (no restriction).
func (x Index) IncludeMatcher() (*ignore.Matcher, error) {
	if len(x.Include) == 0 {
		return nil, nil
	}
	m, err := ignore.ParseList(x.Include)
	if err != nil {
		return nil, fmt.Errorf("index.include: %w", err)
	}
	return m, nil
}

// PatternCounts is how many index.include and index.ignore patterns are set and
// how many of each are regular expressions.
func (x Index) PatternCounts() (include, includeRegex, ign, ignRegex int) {
	count := func(l []string) (n, re int) {
		for _, p := range l {
			n++
			if ignore.IsRegex(p) {
				re++
			}
		}
		return
	}
	include, includeRegex = count(x.Include)
	ign, ignRegex = count(x.Ignore)
	return
}

// validate checks the auto* keys and the path patterns; prefix names the
// enclosing entry.
func (x Index) validate(prefix string) error {
	if _, err := ignore.ParseList(x.Ignore); err != nil {
		return fmt.Errorf("%sindex.ignore: %w", prefix, err)
	}
	if _, err := ignore.ParseList(x.Include); err != nil {
		return fmt.Errorf("%sindex.include: %w", prefix, err)
	}
	switch x.Auto {
	case "", AutoOff, AutoSession, AutoEdit:
	default:
		return fmt.Errorf("%sindex.auto must be %q, %q or %q, got %q", prefix, AutoOff, AutoSession, AutoEdit, x.Auto)
	}
	if x.AutoDebounceMS < 0 {
		return fmt.Errorf("%sindex.auto_debounce_ms must not be negative, got %d", prefix, x.AutoDebounceMS)
	}
	if x.AutoDeadlineS < 0 {
		return fmt.Errorf("%sindex.auto_deadline_s must not be negative, got %d", prefix, x.AutoDeadlineS)
	}
	if x.AutoModelS < 0 {
		return fmt.Errorf("%sindex.auto_model_s must not be negative, got %d", prefix, x.AutoModelS)
	}
	return nil
}

// Config is the contents of config.json.
type Config struct {
	Comment string `json:"_comment,omitempty"`
	// Preset is the capacity preset: auto (default when absent), lite, standard,
	// full or custom. It supplies defaults only, see preset.go. Allowed in the
	// central file and in a repos entry; a repo's own untrusted file cannot set it.
	Preset string `json:"preset,omitempty"`
	// SummaryCache moves ("path") or disables ("off") the machine-wide summary
	// cache. Only the top level of the central file and CODE_INDEX_SUMMARY_CACHE
	// can set it (see SummaryCachePath).
	SummaryCache string                   `json:"summary_cache,omitempty"`
	Paths        Paths                    `json:"paths"`
	Embed        Embed                    `json:"embed"`
	Summarize    provider.SummarizeConfig `json:"summarize"`
	Search       SearchConfig             `json:"search"`
	Languages    map[string]Language      `json:"languages,omitempty"`
	Extractors   map[string]Extractor     `json:"extractors,omitempty"`
	Index        Index                    `json:"index"`
	// Warmup says whether a run loads its model first and how long that may take.
	Warmup Warmup `json:"warmup"`
	// Repos holds per-repo settings in the central file, keyed by repo root
	// path (a leading "~/" is the home directory). An entry has the shape of the
	// file itself except that it cannot nest "repos"; it is trusted, so it may
	// define commands. See LoadLayered.
	Repos map[string]Config `json:"repos,omitempty"`
	// TrustRepoConfig, in a repos entry, lets <repo>/.index/config.json define
	// commands. In a loaded (merged) Config it is the effective trust of the repo.
	TrustRepoConfig bool `json:"trust_repo_config,omitempty"`

	// gate maps "extractors.<name>" and "languages.<name>.command" to the note
	// about a repo-file key LoadLayered dropped, so Validate can say why a name
	// is undefined.
	gate map[string]string

	// embedImplicit is set by the loader when embed.enabled, provider and model
	// are all unset: the default local embedder (see Embed).
	embedImplicit bool
	// autoModelFromOption is set by the loader when index.auto_model_s comes from the
	// plugin option auto_time_limit_minutes (no config layer set it).
	autoModelFromOption bool
	// warmupModeFromOption and warmupTimeoutFromOption are set by the loader when
	// warmup.mode and warmup.timeout_s come from the plugin options.
	warmupModeFromOption, warmupTimeoutFromOption bool

	// preset is what the loader decided (see applyPreset).
	preset presetState
}

// Path returns the config file path: $CODE_INDEX_CONFIG, else
// <home>/.config/code-index/config.json.
func Path(home string, getenv func(string) string) string {
	if p := getenv("CODE_INDEX_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(home, ".config", "code-index", "config.json")
}

// readFile decodes one config file. sections names the top-level sections the
// file contains and entrySections the keys of each repos entry. A missing file
// is not an error (found is false).
func readFile(path string) (c Config, sections map[string]bool, entrySections map[string]map[string]bool, found bool, err error) {
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		return Config{}, nil, nil, false, nil
	default:
		return Config{}, nil, nil, false, fmt.Errorf("config %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, nil, nil, true, fmt.Errorf("config %s: %w", path, err)
	}
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(b, &raw)
	sections = map[string]bool{}
	for k := range raw {
		sections[k] = true
	}
	var repos map[string]map[string]json.RawMessage
	_ = json.Unmarshal(raw["repos"], &repos)
	entrySections = map[string]map[string]bool{}
	for key, e := range repos {
		entrySections[key] = map[string]bool{}
		for k := range e {
			entrySections[key][k] = true
		}
	}
	return c, sections, entrySections, true, nil
}

// Load reads the file at path (a missing file means defaults) and applies the
// environment overrides. The result is NOT resolved: call Resolved for the
// effective values. found reports whether the file existed.
//
// Environment, applied over the file: CODE_INDEX_EMBED_{PROVIDER,MODEL,BASE_URL},
// CODE_INDEX_SUMMARIZE_{PROVIDER,MODEL,BASE_URL}, CODE_INDEX_OLLAMA (both base URLs
// while the provider is ollama), CODE_INDEX_AUTO (index.auto) and CODE_INDEX_AUTO_CREATE (index.auto_create), CODE_INDEX_EMBED (off or on: embed.enabled). CODE_INDEX_SUMMARY_CACHE (summary_cache).
// CODE_INDEX_PEERS (paths.peers, entries separated by the OS path-list separator, replaces the list from the files).
func Load(path string, getenv func(string) string) (c Config, found bool, err error) {
	c, _, _, found, err = readFile(path)
	if err != nil {
		return Config{}, found, err
	}
	finish(&c, getenv)
	return c, found, nil
}

// Sources says which file each section of a layered config came from:
// keys "paths", "embed", "summarize", "search", "index","languages.<name>" and
// "extractors.<name>"; the value is a file path (<file>#repos.<key> for an entry
// of the central file's repos section), or "default" when no file set it
// ("built-in" for a built-in extractor in the effective config). The key
// "repos" is present when a repos entry matched the repo.
type Sources map[string]string

func finish(c *Config, getenv func(string) string) {
	applyEnv(c, getenv)
	applyPreset(c, getenv)
	applyWarmupOptions(c, getenv)
	if c.Embed.Enabled == nil {
		on := c.Embed.Provider != "" || c.Embed.Model != ""
		// nothing chosen, nothing pointing off this machine: the default local embedder
		if !on && (c.Embed.BaseURL == "" || provider.LocalHost(c.Embed.BaseURL)) {
			on, c.embedImplicit = true, true
		}
		c.Embed.Enabled = &on
	}
}

func applyEnv(c *Config, getenv func(string) string) {
	set := func(dst *string, key string) {
		if v := getenv(key); v != "" {
			*dst = v
		}
	}
	set(&c.Embed.Provider, "CODE_INDEX_EMBED_PROVIDER")
	set(&c.Summarize.Provider, "CODE_INDEX_SUMMARIZE_PROVIDER")
	// CODE_INDEX_OLLAMA is one address for both sections while their provider is ollama
	// (or unset, which resolves to ollama); the specific *_BASE_URL variables below win.
	if v := getenv("CODE_INDEX_OLLAMA"); v != "" {
		if c.Embed.Provider == "" || c.Embed.Provider == provider.Ollama {
			c.Embed.BaseURL = v
		}
		if c.Summarize.Provider == "" || c.Summarize.Provider == provider.Ollama {
			c.Summarize.BaseURL = v
		}
	}
	set(&c.Embed.Model, "CODE_INDEX_EMBED_MODEL")
	set(&c.Embed.BaseURL, "CODE_INDEX_EMBED_BASE_URL")
	set(&c.Summarize.Model, "CODE_INDEX_SUMMARIZE_MODEL")
	set(&c.Summarize.BaseURL, "CODE_INDEX_SUMMARIZE_BASE_URL")
	set(&c.Index.Auto, "CODE_INDEX_AUTO")
	set(&c.SummaryCache, "CODE_INDEX_SUMMARY_CACHE")
	if v := getenv("CODE_INDEX_PEERS"); v != "" {
		c.Paths.Peers = SplitPeers(v)
	}
	switch strings.ToLower(getenv("CODE_INDEX_EMBED")) {
	case "0", "false", "off", "no":
		f := false
		c.Embed.Enabled = &f
	case "1", "true", "on", "yes":
		t := true
		c.Embed.Enabled = &t
	}
	switch strings.ToLower(getenv("CODE_INDEX_AUTO_CREATE")) {
	case "0", "false", "off", "no":
		f := false
		c.Index.AutoCreate = &f
	case "1", "true", "on", "yes":
		t := true
		c.Index.AutoCreate = &t
	}
}

// EmbedEnabled reports whether an embedder is configured and switched on.
func (c Config) EmbedEnabled() bool { return c.Embed.Enabled != nil && *c.Embed.Enabled }

// EmbedImplicit reports whether the embedder is the built-in default (nothing
// in the config or environment chose or switched it): a local Ollama with the
// default model, which callers use only after checking that it is available.
func (c Config) EmbedImplicit() bool { return c.embedImplicit && c.EmbedEnabled() }

// EmbedSummaries reports whether summaries are embedded and searched by vector (embed.summaries, default true).
func (c Config) EmbedSummaries() bool { return c.Embed.Summaries == nil || *c.Embed.Summaries }

// Resolved returns c with every default filled in and the extractors
// normalised (see resolveExtractors): a legacy language becomes an implicit lsp
// extractor, defaults are filled per extractor type, and a new-style language
// gets the legacy fields (Command, Args, ...) of its first lsp extractor so that
// code that still reads them keeps working. Built-in extractors are not copied
// into Extractors; they are found by name. Resolved is idempotent.
func (c Config) Resolved() Config {
	c.Embed.EmbedConfig = c.Embed.EmbedConfig.Resolved()
	if c.Embed.Summaries == nil {
		on := true
		c.Embed.Summaries = &on
	}
	c.Summarize = c.Summarize.Resolved()
	if c.Paths.DB == "" {
		c.Paths.DB = DefaultDB
	}
	c.Search = c.Search.Resolved()
	// automatic runs embed by default only for the built-in local embedder; any
	// chosen embedder keeps auto_embed off until the config says otherwise
	if c.Index.AutoEmbed == nil && c.EmbedImplicit() {
		t := true
		c.Index.AutoEmbed = &t
	}
	c.Index = c.Index.resolved()
	c.Warmup = c.Warmup.resolved()
	langs := make(map[string]Language, len(c.Languages))
	for name, l := range c.Languages {
		if l.LanguageID == "" {
			l.LanguageID = name
		}
		if l.StartupTimeoutS <= 0 {
			l.StartupTimeoutS = 120
		}
		if l.RequestTimeoutS <= 0 {
			l.RequestTimeoutS = 30
		}
		langs[name] = l
	}
	c.Languages = langs
	return c.resolveExtractors()
}

// Validate checks a resolved config.
func (c Config) Validate() error {
	if c.preset.err != nil {
		return c.preset.err
	}
	if !PresetValid(c.Preset) {
		return fmt.Errorf("preset must be one of %s, got %q", strings.Join(PresetNames, ", "), c.Preset)
	}
	if c.EmbedEnabled() {
		if err := c.Embed.EmbedConfig.Validate(); err != nil {
			return err
		}
	}
	if err := c.Summarize.Validate(); err != nil {
		return err
	}
	if err := c.Search.validate(""); err != nil {
		return err
	}
	if err := c.Index.validate(""); err != nil {
		return err
	}
	if err := c.Warmup.validate(""); err != nil {
		return err
	}
	if err := validatePeers("paths.", c.Paths.Peers); err != nil {
		return err
	}
	if err := workspace.ValidateDB(c.Paths.DB); err != nil {
		return err
	}
	if err := c.validateExtractors(); err != nil {
		return err
	}
	if err := c.validateRepos(); err != nil {
		return err
	}
	seen := map[string]string{}
	for _, name := range c.LanguageNames() {
		l := c.Languages[name]
		if len(l.Extensions) == 0 {
			return fmt.Errorf("languages.%s.extensions is required", name)
		}
		if err := c.validateLanguageExtractors(name, l); err != nil {
			return err
		}
		for _, e := range l.Extensions {
			if !strings.HasPrefix(e, ".") {
				return fmt.Errorf("languages.%s.extensions: %q must start with a dot", name, e)
			}
			key := strings.ToLower(e)
			if other, ok := seen[key]; ok {
				return fmt.Errorf("extension %s is claimed by both languages.%s and languages.%s", e, other, name)
			}
			seen[key] = name
		}
	}
	return nil
}

// LanguageNames returns the configured language names, sorted.
func (c Config) LanguageNames() []string {
	names := make([]string, 0, len(c.Languages))
	for n := range c.Languages {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// LanguageFor returns the language whose extensions include ext (with dot,
// case-insensitive).
func (c Config) LanguageFor(ext string) (string, bool) {
	ext = strings.ToLower(ext)
	for _, n := range c.LanguageNames() {
		for _, e := range c.Languages[n].Extensions {
			if strings.ToLower(e) == ext {
				return n, true
			}
		}
	}
	return "", false
}

type embedOut struct {
	// Enabled is left out while the built-in default applies (see Embed).
	Enabled     *bool   `json:"enabled,omitempty"`
	Summaries   bool    `json:"summaries"`
	Provider    string  `json:"provider,omitempty"`
	BaseURL     string  `json:"base_url,omitempty"`
	Model       string  `json:"model,omitempty"`
	Dims        int     `json:"dims,omitempty"`
	DocPrefix   *string `json:"doc_prefix,omitempty"`
	QueryPrefix *string `json:"query_prefix,omitempty"`
	APIKeyEnv   string  `json:"api_key_env"`
	Region      string  `json:"region,omitempty"`
	Profile     string  `json:"profile,omitempty"`
	// MaxItemsPerDay is shown as configured (0 = unset: hosted default or unlimited).
	MaxItemsPerDay int `json:"max_items_per_day,omitempty"`
}

type summarizeOut struct {
	Provider       string  `json:"provider"`
	BaseURL        string  `json:"base_url"`
	Model          string  `json:"model"`
	APIKeyEnv      string  `json:"api_key_env"`
	MaxTokens      int     `json:"max_tokens"`
	Temperature    float64 `json:"temperature"`
	Enabled        *bool   `json:"enabled,omitempty"`
	MaxItemsPerRun int     `json:"max_items_per_run"`
	// BudgetS is the most seconds one manual run takes (0 = no limit).
	BudgetS        *int   `json:"budget_s,omitempty"`
	Region         string `json:"region,omitempty"`
	Profile        string `json:"profile,omitempty"`
	MaxItemsPerDay int    `json:"max_items_per_day,omitempty"`
	MaxInputChars  int    `json:"max_input_chars"`
	// Kinds is what is summarized: function, chunk (both unless set).
	Kinds []string `json:"kinds"`
}

// languageOut is a language as `config` and `config init` print it: the new
// shape, with the extractors named and none of the legacy server fields.
type languageOut struct {
	Extensions []string       `json:"extensions"`
	Extractor  ExtractorNames `json:"extractor"`
}

type out struct {
	Comment    string                 `json:"_comment,omitempty"`
	Paths      Paths                  `json:"paths"`
	Cache      string                 `json:"summary_cache,omitempty"`
	Embed      embedOut               `json:"embed"`
	Summarize  summarizeOut           `json:"summarize"`
	Search     SearchConfig           `json:"search"`
	Languages  map[string]languageOut `json:"languages"`
	Extractors map[string]Extractor   `json:"extractors"`
	Index      Index                  `json:"index"`
	Warmup     Warmup                 `json:"warmup"`
}

func (c Config) out(comment string) out {
	e, s := c.Embed, c.Summarize
	o := out{Comment: comment, Cache: c.SummaryCache, Paths: c.Paths, Search: c.Search, Index: c.Index, Warmup: c.Warmup, Languages: map[string]languageOut{}, Extractors: c.usedExtractors()}
	for n, l := range c.Languages {
		o.Languages[n] = languageOut{Extensions: l.Extensions, Extractor: l.Extractor}
	}
	en := c.EmbedEnabled()
	o.Embed = embedOut{&en, *e.Summaries, e.Provider, e.BaseURL, e.Model, e.Dims, e.DocPrefix, e.QueryPrefix, e.APIKeyEnv, e.Region, e.Profile, e.MaxItemsPerDay}
	kinds := s.Kinds
	if len(kinds) == 0 {
		kinds = append([]string(nil), provider.SummaryKindNames...)
	}
	budget := int(c.SummarizeBudget() / time.Second)
	o.Summarize = summarizeOut{s.Provider, s.BaseURL, s.Model, s.APIKeyEnv, s.MaxTokens, *s.Temperature, s.Enabled, s.MaxItemsPerRun, &budget,
		s.Region, s.Profile, s.MaxItemsPerDay, s.MaxInputChars, kinds}
	return o
}

// Effective renders the resolved config as JSON. API keys are never read:
// only the NAME of the key variable is shown, with whether it is set. src
// says which file each section came from. db is the resolved index database of
// the current repo (shown as "_db"; paths.db shows the setting itself). When the
// loader ran with discovery, "_languages" says which case applies: discovered,
// configured or off (see LoadLayeredDiscover).
func Effective(c Config, src Sources, getenv func(string) string, db string) []byte {
	r := c.Resolved()
	state := func(name string) string {
		switch {
		case name == "":
			return "none"
		case getenv(name) != "":
			return "set"
		}
		return "unset"
	}
	o := r.out("")
	src = effectiveSources(r, src, o.Extractors)
	langs := ""
	if d, ok := src["discovery"]; ok {
		langs = src["discovery_state"] + ": " + d
	}
	delete(src, "discovery")
	delete(src, "discovery_state")
	peers, _ := r.PeerRoots()
	if peers == nil {
		peers = []string{}
	}
	fromPreset := append([]string{}, r.PresetFromKeys()...)
	b, _ := json.MarshalIndent(struct {
		Sources Sources `json:"_sources"`
		out
		EmbedKey     string   `json:"_embed_api_key"`
		SummarizeKey string   `json:"_summarize_api_key"`
		EmbedCap     string   `json:"_embed_daily_cap"`
		SummarizeCap string   `json:"_summarize_daily_cap"`
		RepoConfig   string   `json:"_repo_config"`
		DB           string   `json:"_db"`
		Peers        []string `json:"_peers"`
		Preset       string   `json:"_preset"`
		FromPreset   []string `json:"_from_preset"`
		Languages    string   `json:"_languages,omitempty"`
		EmbedMode    string   `json:"_embed"`
	}{src, o, state(r.Embed.APIKeyEnv), state(r.Summarize.APIKeyEnv), capText(r.Embed.DailyCap), capText(r.Summarize.DailyCap), repoTrust(r, src), db, peers, r.PresetLine(), fromPreset, langs, embedMode(r)}, "", "  ")
	return append(b, '\n')
}

// embedMode says how embeddings are chosen.
func embedMode(c Config) string {
	switch {
	case !c.EmbedEnabled():
		return "off: embed.enabled is false (or CODE_INDEX_EMBED is off); search uses names and full text only"
	case c.EmbedImplicit():
		return "default: " + provider.Ollama + " " + c.Embed.Model + " at " + c.Embed.BaseURL + ", used while the server answers and has the model; automatic runs embed (index.auto_embed)"
	}
	return "configured: " + c.Embed.Provider + " " + c.Embed.Model
}

// repoTrust says how the repo's own .index/config.json is treated.
func repoTrust(c Config, src Sources) string {
	e, ok := src["repos"]
	switch {
	case ok && c.TrustRepoConfig:
		return "trusted by " + e + ": the repo file may define extractors, commands, embed and summarize"
	case ok:
		return "untrusted: " + e + " does not set trust_repo_config; the repo file may only set language extensions, extractor names, index and search"
	}
	return "untrusted: no repos entry for this repo in the central file; the repo file may only set language extensions, extractor names, index and search"
}

func capText(f func() (int, string)) string {
	n, src := f()
	if n == 0 {
		return src
	}
	return fmt.Sprintf("%d (%s)", n, src)
}

// InitComment is the "_comment" of the file written by `config init`.
const InitComment = "code-index configuration. summary_cache: the machine-wide file of summaries every indexed folder shares (default cache.db beside this file; a path, or \"off\"; only the top level of this file and CODE_INDEX_SUMMARY_CACHE can set it; keep it on a local disk). embed: provider \"ollama\", \"openai\" (any OpenAI-compatible server) or \"bedrock\"; with no embed settings a local Ollama with the model embeddinggemma is used for search by meaning while it answers and has the model (`ollama pull embeddinggemma`); set enabled to false, or CODE_INDEX_EMBED=off, to turn embeddings off; without them everything works through full-text search. A file that an older `config init` wrote pins embeddings off (embed.enabled false with provider and model set, index.auto_embed false): `code-index doctor` says so, `code-index config upgrade` shows the fix as a diff and `config upgrade --write` applies it, keeping the old file as a .bak. embed.summaries (default true) also embeds the one-line summaries so searches match what code does; false embeds chunks only. api_key_env is the NAME of an environment variable holding the API key, never the key itself. summarize: the model that writes the one-line summaries of functions and chunks that `code-index summarize` (and `index --summarize`) store; nothing is summarized unless one of them runs. Same provider fields as embed plus enabled, max_tokens, temperature, max_items_per_run (model calls in one run, 0 = no limit), max_items_per_day (UTC day; 0 = 2000 for a hosted provider, unlimited for a local one, negative = unlimited), max_input_chars (default 8000), kinds (function, chunk; default both) and budget_s (seconds one manual `summarize` run may take, 0 = no limit; default from the preset, else 600; `summarize --budget DURATION` overrides it). preset (top level, central file or a repos entry only): \"auto\" (default; measures RAM and CPUs), \"lite\", \"standard\", \"full\" or \"custom\"; it supplies defaults only, for summarize.enabled and index.auto_summarize (lite: false) and summarize.budget_s (standard 600, full 1800), never over a key a file sets; CODE_INDEX_PRESET overrides it; `code-index config` shows which values came from it. Hosted providers (anthropic, bedrock, openai on a public URL) send source code off the machine. languages: one entry per language, with its extensions (they must include the dot) and the extractor(s) that give its symbols and call edges, in run order. extractors: the definitions the languages name; type \"lsp\" is a language server (argv is the command line), type \"exec\" is a subprocess that prints JSON-lines records ({root}, {listFile} and {embedded:NAME} are replaced in argv); powershell-ast is built in. The older shape (a language with command, args, env) is still read. index.ignore: path patterns skipped in addition to .gitignore. A pattern is a gitignore-style glob (no slash: the base name at any depth; with a slash: anchored at the repo root; ** crosses directories; a leading ! re-includes) unless it starts with \"re:\", then the rest is a Go (RE2) regular expression, case-sensitive and tested unanchored against the slash-separated path relative to the repo root (anchor with ^ and $); a regular expression is tested against every file and every directory (no trailing slash), and a match on a directory skips everything below it; \"!re:...\" negates, and later patterns win; a backslash is an escape, never a path separator; an invalid pattern is a load error. index.include (default empty = no restriction): when not empty a file is indexed only if its relative path matches at least one include pattern (same syntax; a glob such as \"src\" or \"src/\" also selects what is inside that directory); it is in addition to everything else, so a file of an unconfigured language, or one that .gitignore, index.ignore or index.secret_ignore excludes is never indexed because it matches an include pattern, and directories are still walked. Example: \"ignore\": [\"re:\\\\.gen\\\\.go$\", \"re:^third_party/\"], \"include\": [\"src/**\", \"re:^cmd/.*\\\\.go$\"]. Changing either list makes the next `index` (also the automatic one) drop the files that no longer match and index the new ones. index.ignore adds up across files: the patterns of the central file come first, then those of its repos entry, then those of the repo's own file, exact duplicates dropped, and later patterns win; a file that leaves index.ignore out leaves the list as it was, and \"ignore\": [] in the central file (or a repos entry) clears the built-in defaults and everything before it. The first trusted list replaces the built-in defaults; a repo's own file that is not trusted adds to them. A repo's own file may set index.include (only when the central file sets none) and add index.ignore patterns, but cannot widen what is indexed: its \"!\" patterns (which re-include) are dropped with a note unless the repo is trusted (trust_repo_config). Every other key of the index and search sections is merged key by key too, so a file that sets one key keeps the rest from the files before it. index.text_fallback (default true) indexes the files of common source-code extensions (.cs, .java, .kt, .rb, .php and so on) that no configured language covers as plain text, so full-text and vector search find them: language \"text\", no symbols and no call edges, same ignore, secret and size rules; false skips them; a repo's own file can only switch it off; when a language is configured for such a file later, the next `index` re-indexes it with that language. index.usages (default true) also stores the references of every symbol that are not calls (reads, writes, type uses), which `usages` lists, and costs one language-server request per symbol; false stops refreshing them and removes nothing; a repo's own file can only switch it off. index.max_file_size in bytes; minified bundles (names ending .min.js, .min.mjs or .min.cjs) are never indexed, whatever index.ignore says; index.body_search (default true) also stores the text of every indexed file in line windows, so search finds comments, string literals, error messages and code inside functions (the body leg; `search --kind text` returns only those hits) and index.body_max_file_size (bytes, default 262144) is the largest file that gets that text (ignored files, secret files and files over index.max_file_size never do); a repo's own file can only switch body_search off and only lower body_max_file_size unless it is trusted; index.secret_ignore (central file only) replaces the built-in list of secret-file patterns (globs only, no \"re:\") that are never indexed (.env, *.pem, *.key, id_rsa*, .aws/, .ssh/ and similar). paths.db: the index database (default {root}/.index/code.db). A bare file name such as \"myindex.sqlite\" (no path separator) is a file inside the repo's .index/ directory; any other value is a path: ~ is the home directory, {root} the repo root, a relative path is relative to the repo root. CODE_INDEX_DB is always read as a path. Changing it moves an existing index of the repo from the default location to the new one. search: default_k (hits when --k is not given), rrf_k (rank-fusion constant), candidate_multiplier and min_candidates (candidates per search leg: the multiplier times k, at least min_candidates), path_filter_multiplier and path_filter_max (candidates widened while --path filters afterwards: the vector legs, and every leg when --path is a glob or \"re:\" regular expression, which is tested in Go after the fetch; plain --path text stays a substring match, text with * ? or [ is a glob matched against the path, a pattern without a slash against the base name at any depth), embed_timeout_ms (how long a query waits for its embedding before falling back to full text, default 3000) and max_terms (query terms used for full-text matching, default 24); 0 means the default. paths.peers: other repo roots (absolute or ~/ paths) that `search --peers` also searches, read-only; include_peers (search section, default false) makes that the default; neither can come from a repo's own file unless it is trusted index.auto keeps the index current without running `index` yourself: \"off\", \"session\" (a run at session start) or \"edit\" (also after file edits; default), started by the Claude Code plugin through `index --hook`; auto_debounce_ms (minimum gap between automatic runs for one repo, default 10000), auto_deadline_s (wall-clock bound of the file re-read of one automatic run, default 120), auto_model_s (time limit of the embed and summarize stages of one automatic run, which start after the re-read; default 600, or the plugin option auto_time_limit_minutes when set; a cut run continues next time), auto_embed (default true while the built-in local embedder is in use, false for an embedder you configure) and auto_summarize (default false): automatic runs also embed / summarize; a repo's own file cannot set them unless trusted and auto_create (default true: an automatic run in a git repo that has no index yet and has files of a configured language builds it; a repo's own file can only set it to false). A manual `index` ignores these keys, except that index.auto_embed false also stops it embedding with the built-in local embedder: a manual `index` (or `sweep`) embeds after indexing by itself only with that embedder, quietly while Ollama answers and has the model, and `--no-embed` skips it for one run; a configured embedder embeds only with `--embed`. warmup: before an automatic run embeds or summarizes it checks that the model is installed and loads a local model that is installed but not loaded; mode is \"auto\" (default: load only a cold model), \"on\" (always ask the driver to load) or \"off\" (only check); timeout_s (default 120, 10 to 900) bounds the load, which is not counted in index.auto_model_s; a model the server does not have, a server that does not answer or a load that does not finish leaves the items pending; the plugin options \"Model warm-up\" and \"Model warm-up time limit\" set them when no file does; a repo's own file cannot set warmup unless trusted. repos: settings for one repo, keyed by its root path, same shape as this file (trust_repo_config true also lets that repo's own .index/config.json define extractors and commands; otherwise it can only set language extensions, extractor names, index and search; its paths.db is ignored unless it is a bare file name). Environment overrides: CODE_INDEX_CONFIG, CODE_INDEX_DB, CODE_INDEX_AUTO, CODE_INDEX_AUTO_CREATE (true or false), CODE_INDEX_EMBED (off or on), CODE_INDEX_PEERS (path-list), CODE_INDEX_SUMMARY_CACHE, CODE_INDEX_{EMBED,SUMMARIZE}_{PROVIDER,MODEL,BASE_URL}."

// KnownServers are the language server commands `config init` looks for on PATH.
var KnownServers = []struct {
	Name string
	Lang Language
}{
	{"bash", Language{Command: "bash-language-server", Args: []string{"start"}, Extensions: []string{".sh", ".bash", ".zsh", ".ksh"}, LanguageID: "shellscript"}},
	{"go", Language{Command: "gopls", Extensions: []string{".go"}, LanguageID: "go"}},
	{"python", Language{Command: "pyright-langserver", Args: []string{"--stdio"}, Extensions: []string{".py"}, LanguageID: "python"}},
	{"typescript", Language{Command: "typescript-language-server", Args: []string{"--stdio"}, Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts"}, LanguageID: "typescript"}},
	{"rust", Language{Command: "rust-analyzer", Extensions: []string{".rs"}, LanguageID: "rust"}},
	{"c", Language{Command: "clangd", Extensions: []string{".c", ".h", ".cc", ".cpp", ".hpp"}, LanguageID: "cpp"}},
	{"swift", Language{Command: "sourcekit-lsp", Extensions: []string{".swift"}, LanguageID: "swift"}},
	{"objective-c", Language{Command: "sourcekit-lsp", Extensions: []string{".m", ".mm"}, LanguageID: "objective-c"}},
}

// WammybashName is the extractor name `config init` defines for bash when the
// own bash extractor is found (bash-lsp, or wammybash, its old name). The name
// stays, so a config that already refers to it keeps working.
const WammybashName = "wammybash"

// wammybashExtensions are the files the own bash extractor handles; it answers
// a .zsh file with an error record, so .zsh (and .ksh) are left out.
var wammybashExtensions = []string{".sh", ".bash"}

// Discover returns the language entries and extractor definitions for the
// tools found on the machine: the known language servers on PATH, PowerShell
// Editor Services when pwsh is on PATH and a start-pses.ps1 script is installed
// by a Claude Code plugin under <home>/.claude/plugins/cache, and the own bash
// extractor.
//
// bash: the own extractor is bash-lsp on PATH, else the newest bash-lsp in the
// plugin cache (<home>/.claude/plugins/cache/*/bash-lsp/<version>/bin), else
// wammybash (its old name) on PATH. The bash language then uses it as an exec
// extractor for .sh and .bash (its func records give the symbols, its call
// records carry the target file, a resolution and a reason, which a language
// server's references cannot); a bash-language-server on PATH keeps .zsh and
// .ksh under a separate "zsh" language. Without the own extractor,
// bash-language-server is the bash entry as before.
func Discover(home string, lookPath func(string) (string, error)) (map[string]Language, map[string]Extractor) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	langs := map[string]Language{}
	exs := map[string]Extractor{}
	for _, k := range KnownServers {
		if _, err := lookPath(k.Lang.Command); err == nil {
			langs[k.Name] = k.Lang
		}
	}
	// TypeScript 7 and later ship their own server: `tsc --lsp --stdio`
	if _, ok := langs["typescript"]; !ok {
		if p, err := lookPath("tsc"); err == nil && TscMajor(p) >= 7 {
			l := KnownServers[3].Lang
			l.Command, l.Args = "tsc", []string{"--lsp", "--stdio"}
			langs["typescript"] = l
		}
	}
	// clangd reads Objective-C too, when there is no sourcekit-lsp
	if _, ok := langs["objective-c"]; !ok {
		if _, err := lookPath("clangd"); err == nil {
			langs["objective-c"] = Language{Command: "clangd", Extensions: []string{".m", ".mm"}, LanguageID: "objective-c"}
		}
	}
	if bin := bashExtractorBin(home, lookPath); bin != "" {
		symbols := true
		exs[WammybashName] = Extractor{
			Type:        ExtractorExec,
			Argv:        []string{bin, "extract", "--root", "{root}", "--list-file", "{listFile}"},
			VersionArgv: []string{bin, "version"},
			Symbols:     &symbols,
		}
		if _, ok := langs["bash"]; ok {
			z := langs["bash"]
			z.Extensions = []string{".zsh", ".ksh"}
			langs["zsh"] = z
		}
		langs["bash"] = Language{Extensions: append([]string(nil), wammybashExtensions...), Extractor: WammybashName}
	}
	if _, err := lookPath("pwsh"); err == nil {
		scripts := pluginCacheFiles(home, filepath.Join("*", "*", "*", "scripts", "start-pses.ps1"))
		if len(scripts) > 0 {
			langs["powershell"] = Language{
				Command:         "pwsh",
				Args:            []string{"-NoLogo", "-NoProfile", "-File", scripts[len(scripts)-1]},
				Extensions:      []string{".ps1", ".psm1", ".psd1"},
				LanguageID:      "powershell",
				StartupTimeoutS: 120,
				Extractor:       "powershell-ast",
			}
		}
	}
	return langs, exs
}

// bashExtractorBin returns the command of the own bash extractor: bash-lsp on
// PATH, else the newest plugin-cache copy, else wammybash on PATH; "" if none.
func bashExtractorBin(home string, lookPath func(string) (string, error)) string {
	if _, err := lookPath("bash-lsp"); err == nil {
		return "bash-lsp"
	}
	if c := pluginCacheFiles(home, filepath.Join("*", "bash-lsp", "*", "bin", "bash-lsp")); len(c) > 0 {
		return c[len(c)-1]
	}
	if _, err := lookPath(WammybashName); err == nil {
		return WammybashName
	}
	return ""
}

// pluginCacheFiles returns the files matching pattern (<marketplace>/<plugin>/
// <version>/...) under <home>/.claude/plugins/cache, oldest version first.
func pluginCacheFiles(home, pattern string) []string {
	root := filepath.Join(home, ".claude", "plugins", "cache")
	files, _ := filepath.Glob(filepath.Join(root, pattern))
	ver := func(p string) string {
		rel, _ := filepath.Rel(root, p)
		if parts := strings.Split(filepath.ToSlash(rel), "/"); len(parts) > 2 {
			return parts[2]
		}
		return ""
	}
	sort.SliceStable(files, func(i, j int) bool {
		if c := compareVersions(ver(files[i]), ver(files[j])); c != 0 {
			return c < 0
		}
		return files[i] < files[j]
	})
	return files
}

// compareVersions compares dotted versions part by part, numerically where
// both parts are numbers (1.10.0 is newer than 1.9.0), as text otherwise.
func compareVersions(a, b string) int {
	pa, pb := strings.FieldsFunc(a, func(r rune) bool { return r == '.' || r == '-' }), strings.FieldsFunc(b, func(r rune) bool { return r == '.' || r == '-' })
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y string
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		nx, ex := strconv.Atoi(x)
		ny, ey := strconv.Atoi(y)
		if ex == nil && ey == nil {
			if nx != ny {
				if nx < ny {
					return -1
				}
				return 1
			}
			continue
		}
		if c := strings.Compare(x, y); c != 0 {
			return c
		}
	}
	return 0
}

// Init renders the default config file with the discovered languages and the
// extractor definitions they name (Discover's two results).
func Init(langs map[string]Language, exs map[string]Extractor) []byte {
	c := Config{
		Languages:  langs,
		Extractors: exs,
	}
	r := c.Resolved()
	o := r.out(InitComment)
	// the file does not pin the built-in embedder: a local Ollama with the default model
	// is used while it answers, and automatic runs embed with it (see Embed)
	o.Embed.Enabled, o.Embed.Provider, o.Embed.BaseURL, o.Embed.Model, o.Embed.Dims = nil, "", "", "", 0
	o.Embed.DocPrefix, o.Embed.QueryPrefix = nil, nil
	o.Index.AutoEmbed = nil
	// nor does it pin the keys a capacity preset supplies defaults for
	o.Summarize.Enabled, o.Summarize.BudgetS, o.Index.AutoSummarize = nil, nil, nil
	b, _ := json.MarshalIndent(o, "", "  ")
	return append(b, '\n')
}

// TscMajor is the major version `tsc --version` prints ("Version 7.1.2"), 0
// when tsc does not answer within a few seconds. A variable so tests replace it.
var TscMajor = func(path string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return 0
	}
	var major int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(out)), "Version %d", &major); err != nil {
		return 0
	}
	return major
}

// TextLang is the lang value of a file indexed as plain text (index.text_fallback).
const TextLang = "text"

// SourceExtensions are the extensions of common programming languages: a file
// with one of them that no configured language covers is reported by `doctor`
// and `status --json --detail`, and indexed as plain text (index.text_fallback).
var SourceExtensions = strings.Fields(`.sh .bash .zsh .ksh .ps1 .psm1
	.c .h .cc .cpp .cxx .hpp .m .mm .swift .go .rs .zig
	.js .jsx .mjs .cjs .ts .tsx .mts .cts .vue .svelte
	.java .kt .kts .scala .groovy .clj .cs .fs .vb
	.py .rb .php .pl .lua .r .jl .dart .ex .exs .erl .hs .ml`)

// IsSourceExtension reports whether ext (with the dot, any case) is in SourceExtensions.
func IsSourceExtension(ext string) bool {
	ext = strings.ToLower(ext)
	for _, e := range SourceExtensions {
		if e == ext {
			return true
		}
	}
	return false
}

// DefaultSummaryCache is the cache file name, in the directory of the central
// config file.
const DefaultSummaryCache = "cache.db"

// SummaryCachePath is the summary cache for the value of summary_cache with the
// central file at central: "" means disabled (the value "off"); an empty value
// is cache.db beside the central file; "~" is home and a relative path is
// relative to the central file's directory.
func SummaryCachePath(central, value, home string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		value = DefaultSummaryCache
	case "off", "false", "no", "0":
		return ""
	}
	if value == "~" || strings.HasPrefix(value, "~/") || strings.HasPrefix(value, `~\`) {
		value = filepath.Join(home, value[1:])
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(filepath.Dir(central), value)
	}
	return value
}
