package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/wamra/code-index/internal/provider"
)

// The keys `config set` may change. Only settings that are safe to flip from a
// dashboard are listed: models, on/off switches, the automatic-run knobs,
// search tuning, path patterns and the peer list. Database paths, base URLs,
// API key variable names, providers, regions, profiles, trust and the secret-file
// ignores are not settable: they decide where data or secrets go.

// Setting types.
const (
	TypeString = "string"
	TypeBool   = "bool"
	TypeInt    = "int"
	TypeEnum   = "enum"
	TypeList   = "list"
)

// Setting is one settable key.
type Setting struct {
	Key  string
	Type string
	Enum []string
	Help string
	get  func(Config) any
}

// Settable is the whitelist, in display order.
var Settable = []Setting{
	{Key: "embed.enabled", Type: TypeBool, Help: "turn embeddings (search by meaning) on or off", get: func(c Config) any { return c.EmbedEnabled() }},
	{Key: "embed.summaries", Type: TypeBool, Help: "also embed the one-line summaries so searches match what code does", get: func(c Config) any { return c.EmbedSummaries() }},
	{Key: "embed.model", Type: TypeString, Help: "embedding model name (the provider and server stay as configured)", get: func(c Config) any { return c.Embed.Model }},
	{Key: "summarize.enabled", Type: TypeBool, Help: "allow summarize runs to call the summary model", get: func(c Config) any { return c.Summarize.Enabled != nil && *c.Summarize.Enabled }},
	{Key: "summarize.model", Type: TypeString, Help: "summary model name (the provider and server stay as configured)", get: func(c Config) any { return c.Summarize.Model }},
	{Key: "search.default_k", Type: TypeInt, Help: "hits a search returns when --k is not given", get: func(c Config) any { return c.Search.DefaultK }},
	{Key: "search.rrf_k", Type: TypeInt, Help: "reciprocal-rank-fusion constant", get: func(c Config) any { return c.Search.RRFK }},
	{Key: "search.include_peers", Type: TypeBool, Help: "also search paths.peers without --peers", get: func(c Config) any { return c.Search.IncludePeersOn() }},
	{Key: "search.rank_centrality", Type: TypeBool, Help: "add a call-graph fan-in leg to the search ranking", get: func(c Config) any { return c.Search.RankCentralityOn() }},
	{Key: "index.auto", Type: TypeEnum, Enum: []string{AutoOff, AutoSession, AutoEdit}, Help: "automatic index runs: off, at session start, or also after edits", get: func(c Config) any { return c.Index.Auto }},
	{Key: "index.auto_debounce_ms", Type: TypeInt, Help: "minimum gap between automatic runs of one repo (ms)", get: func(c Config) any { return c.Index.AutoDebounceMS }},
	{Key: "index.auto_embed", Type: TypeBool, Help: "automatic runs also embed", get: func(c Config) any { return c.Index.AutoEmbed != nil && *c.Index.AutoEmbed }},
	{Key: "index.auto_summarize", Type: TypeBool, Help: "automatic runs also summarize", get: func(c Config) any { return c.Index.AutoSummarize != nil && *c.Index.AutoSummarize }},
	{Key: "index.auto_deadline_s", Type: TypeInt, Help: "wall-clock bound of one automatic run (s)", get: func(c Config) any { return c.Index.AutoDeadlineS }},
	{Key: "index.auto_model_s", Type: TypeInt, Help: "time limit of the embed and summarize stages of one automatic run (s)", get: func(c Config) any { return c.Index.AutoModelS }},
	{Key: "warmup.mode", Type: TypeEnum, Enum: []string{provider.WarmupAuto, provider.WarmupOn, provider.WarmupOff}, Help: "load a local model before an automatic run uses it: auto (only when installed but not loaded), on (always), off (never)", get: func(c Config) any { return c.Warmup.Mode }},
	{Key: "warmup.timeout_s", Type: TypeInt, Help: "how long loading the model may take before the run leaves its items pending (s, 10 to 900)", get: func(c Config) any { return c.Warmup.TimeoutS }},
	{Key: "index.text_fallback", Type: TypeBool, Help: "index source files no language covers as plain text (full-text and vector search, no symbols)", get: func(c Config) any { return c.Index.TextFallbackOn() }},
	{Key: "index.usages", Type: TypeBool, Help: "also store the non-call references of every symbol (reads, writes, type uses) for the usages command", get: func(c Config) any { return c.Index.UsagesOn() }},
	{Key: "index.imports", Type: TypeBool, Help: "store the imports of each file (go list and gopls, tsc, pyright, clangd, swiftc) so deps can follow them", get: func(c Config) any { return c.Index.ImportsOn() }},
	{Key: "index.ignore", Type: TypeList, Help: "path patterns skipped in addition to .gitignore (globs or re:REGEX)", get: func(c Config) any { return nonNil(c.Index.Ignore) }},
	{Key: "index.include", Type: TypeList, Help: "when not empty, only files matching a pattern are indexed (globs or re:REGEX)", get: func(c Config) any { return nonNil(c.Index.Include) }},
	{Key: "paths.peers", Type: TypeList, Help: "other repo roots that search --peers also searches", get: func(c Config) any { return nonNil(c.Paths.Peers) }},
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// ErrUnknownKey is wrapped by the errors for a key that is not settable.
var ErrUnknownKey = errors.New("not a settable key")

// ErrBadValue is wrapped by the errors for a value of the wrong shape.
var ErrBadValue = errors.New("bad value")

// FindSetting returns the settable key named key.
func FindSetting(key string) (Setting, bool) {
	for _, s := range Settable {
		if s.Key == key {
			return s, true
		}
	}
	return Setting{}, false
}

// SettableKeys are the names of the settable keys.
func SettableKeys() []string {
	out := make([]string, len(Settable))
	for i, s := range Settable {
		out[i] = s.Key
	}
	return out
}

// Current is the value of the key in the (resolved) configuration c.
func (s Setting) Current(c Config) any { return s.get(c) }

// Default is the value of the key when nothing sets it.
func (s Setting) Default() any {
	var c Config
	finish(&c, func(string) string { return "" })
	return s.get(c.Resolved())
}

// Parse turns the text of a value into the JSON value stored in the file.
func (s Setting) Parse(v string) (any, error) {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%s: %w: %s", s.Key, ErrBadValue, fmt.Sprintf(format, a...))
	}
	switch s.Type {
	case TypeBool:
		switch strings.ToLower(v) {
		case "true", "on", "yes", "1":
			return true, nil
		case "false", "off", "no", "0":
			return false, nil
		}
		return nil, bad("want true or false, got %q", v)
	case TypeInt:
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, bad("want a whole number of 1 or more, got %q", v)
		}
		return n, nil
	case TypeEnum:
		for _, e := range s.Enum {
			if v == e {
				return v, nil
			}
		}
		return nil, bad("want one of %s, got %q", strings.Join(s.Enum, ", "), v)
	case TypeString:
		if strings.ContainsAny(v, "\r\n\x00") || strings.TrimSpace(v) != v {
			return nil, bad("no line breaks or surrounding spaces")
		}
		return v, nil
	case TypeList:
		var items []string
		if strings.HasPrefix(strings.TrimSpace(v), "[") {
			if err := json.Unmarshal([]byte(v), &items); err != nil {
				return nil, bad("a JSON array of strings, or items separated by commas: %v", err)
			}
		} else {
			for _, it := range strings.Split(v, ",") {
				if it = strings.TrimSpace(it); it != "" {
					items = append(items, it)
				}
			}
		}
		if items == nil {
			items = []string{}
		}
		return items, nil
	}
	return nil, bad("unsupported type %s", s.Type)
}

// Pair is one KEY=VALUE of `config set`; an empty value removes the key.
type Pair struct{ Key, Value string }

// ParsePairs splits KEY=VALUE arguments and checks every key and value
// against the whitelist.
func ParsePairs(args []string) ([]Pair, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("no KEY=VALUE given")
	}
	var out []Pair
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("%q is not KEY=VALUE", a)
		}
		s, found := FindSetting(k)
		if !found {
			return nil, fmt.Errorf("%q: %w (settable: %s)", k, ErrUnknownKey, strings.Join(SettableKeys(), ", "))
		}
		if v != "" {
			if _, err := s.Parse(v); err != nil {
				return nil, err
			}
		}
		out = append(out, Pair{k, v})
	}
	return out, nil
}

// SetResult says what ApplyPairs did.
type SetResult struct {
	File    string
	Scope   string // "global" or "repo"
	Entry   string // the repos key for scope "repo"
	Changed []Pair
	Backup  string // the .bak written ("" when the file did not exist)
}

// ApplyPairs sets the pairs in the central config file at path: in its repos
// entry for the repo at root (created when missing), or at the top level when
// global. A pair with an empty value removes the key. The new file must load and
// validate before it replaces the old one, which is kept as path+".bak". The
// file is rewritten with its keys sorted. Nothing is written when anything fails.
func ApplyPairs(path, root string, global bool, pairs []Pair) (SetResult, error) {
	res := SetResult{File: path, Scope: "repo"}
	if global {
		res.Scope = "global"
	}
	old, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	doc := map[string]any{}
	if exists {
		if _, _, _, _, err := readFile(path); err != nil {
			return res, fmt.Errorf("%w; fix the file before changing it with config set", err)
		}
		dec := json.NewDecoder(bytes.NewReader(old))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return res, fmt.Errorf("config %s: %w", path, err)
		}
	}
	target := doc
	var top map[string]any
	if !global {
		top = doc
		repos, _ := doc["repos"].(map[string]any)
		if repos == nil {
			repos = map[string]any{}
		}
		key := root
		if exists {
			c, _, _, _, _ := readFile(path)
			if canon, err := canonKeys(c.Repos); err == nil {
				if k, ok := canon[canonPath(root)]; ok {
					key = k
				}
			}
		}
		res.Entry = key
		entry, _ := repos[key].(map[string]any)
		if entry == nil {
			entry = map[string]any{}
		}
		repos[key] = entry
		doc["repos"] = repos
		target = entry
	}
	for _, p := range pairs {
		s, _ := FindSetting(p.Key)
		section, name, _ := strings.Cut(p.Key, ".")
		if p.Value == "" {
			if sec, ok := target[section].(map[string]any); ok {
				delete(sec, name)
				if len(sec) == 0 {
					delete(target, section)
				}
			}
			res.Changed = append(res.Changed, p)
			continue
		}
		val, _ := s.Parse(p.Value)
		sec, _ := target[section].(map[string]any)
		if sec == nil {
			sec = map[string]any{}
			// embed and summarize replace the section below as a whole: a repos entry
			// that starts one keeps what the top level had in it
			if top != nil && (section == "embed" || section == "summarize") {
				if base, ok := top[section].(map[string]any); ok {
					sec = cloneMap(base)
				}
			}
		}
		sec[name] = val
		target[section] = sec
		res.Changed = append(res.Changed, p)
	}
	if top != nil {
		if repos, _ := top["repos"].(map[string]any); repos != nil {
			if e, _ := repos[res.Entry].(map[string]any); len(e) == 0 {
				delete(repos, res.Entry)
			}
			if len(repos) == 0 {
				delete(top, "repos")
			}
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return res, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return res, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-set-*.json")
	if err != nil {
		return res, err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(buf.Bytes())
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return res, werr
	}
	// the result must load and validate as the central file for this repo
	merged, _, _, err := LoadLayered(tmp.Name(), root, func(string) string { return "" })
	if err == nil {
		err = merged.Resolved().Validate()
	}
	if err != nil {
		return res, fmt.Errorf("the change would make the configuration invalid, nothing was written: %w", err)
	}
	if exists {
		res.Backup = path + ".bak"
		if err := os.WriteFile(res.Backup, old, 0o644); err != nil {
			return res, err
		}
		if fi, err := os.Stat(path); err == nil {
			_ = os.Chmod(tmp.Name(), fi.Mode().Perm())
		}
	} else {
		_ = os.Chmod(tmp.Name(), 0o644)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return res, err
	}
	return res, nil
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			v = cloneMap(sub)
		}
		out[k] = v
	}
	return out
}

// envOf names the environment variable that overrides a settable key.
var envOf = map[string]string{
	"embed.enabled": "CODE_INDEX_EMBED", "embed.model": "CODE_INDEX_EMBED_MODEL", "summarize.model": "CODE_INDEX_SUMMARIZE_MODEL",
	"index.auto": "CODE_INDEX_AUTO", "paths.peers": "CODE_INDEX_PEERS",
}

// KeySources says where the value of each settable key comes from, for config
// --json: "env:NAME", "repo file", "central file (repos entry)", "central file",
// "preset" (the capacity preset's default, c is the effective config) or
// "default". It only reads files. A value that comes from "preset" or "default"
// is never written by config set unless asked for explicitly.
func KeySources(central, root string, c Config, getenv func(string) string) map[string]string {
	has := func(raw map[string]any, key string) bool {
		section, name, _ := strings.Cut(key, ".")
		sec, _ := raw[section].(map[string]any)
		_, ok := sec[name]
		return ok
	}
	load := func(p string) map[string]any {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return m
	}
	top := load(central)
	var entry map[string]any
	if repos, ok := top["repos"].(map[string]any); ok {
		if g, _, _, _, err := readFile(central); err == nil {
			if canon, err := canonKeys(g.Repos); err == nil {
				if k, ok := canon[canonPath(root)]; ok {
					entry, _ = repos[k].(map[string]any)
				}
			}
		}
	}
	repo := load(RepoPath(root))
	fromPreset := map[string]bool{}
	for _, k := range c.PresetFromKeys() {
		fromPreset[k] = true
	}
	out := map[string]string{}
	for _, s := range Settable {
		switch {
		case envOf[s.Key] != "" && getenv(envOf[s.Key]) != "":
			out[s.Key] = "env:" + envOf[s.Key]
		case has(repo, s.Key) && (strings.HasPrefix(s.Key, "index.") || strings.HasPrefix(s.Key, "search.")):
			out[s.Key] = "repo file"
		case has(entry, s.Key):
			out[s.Key] = "central file (repos entry)"
		case has(top, s.Key):
			out[s.Key] = "central file"
		case s.Key == "index.auto_model_s" && c.autoModelFromOption:
			out[s.Key] = "plugin option"
		case s.Key == "warmup.mode" && c.warmupModeFromOption, s.Key == "warmup.timeout_s" && c.warmupTimeoutFromOption:
			out[s.Key] = "plugin option"
		case fromPreset[s.Key]:
			out[s.Key] = "preset"
		default:
			out[s.Key] = "default"
		}
	}
	return out
}
