package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/workspace"
)

// RepoPath is the per-repo override file: <root>/.index/config.json.
func RepoPath(root string) string {
	p := filepath.Join(root, ".index", "config.json")
	if _, err := os.Stat(p); err != nil {
		// not migrated yet (workspace.LegacyDirName): read the old file
		if old := filepath.Join(root, ".Wammy", "config.json"); fileExists(old) {
			return old
		}
	}
	return p
}

func fileExists(p string) bool { fi, err := os.Stat(p); return err == nil && fi.Mode().IsRegular() }

// layer is one config source, in merge order. trusted says it may define
// commands and choose provider endpoints.
type layer struct {
	source   string
	cfg      Config
	sections map[string]bool
	trusted  bool
}

// LoadLayered merges, in this order: the built-in defaults, the top level of the
// central file (path central), its repos entry for the repo at root, the repo's
// own <root>/.index/config.json, and the environment. All of them are Config
// files of the same schema; any may be missing. The merge is section by section:
// "languages" per language key, "extractors" per extractor name (an entry
// replaces a built-in or earlier entry of the same name as a whole), "embed",
// and "summarize" replaced as whole sections when the layer has them; "search"
// and "index" and "warmup" key by key (a layer that sets only index.max_file_size keeps the
// other index keys; index.ignore lists are appended, see mergeIgnore); "paths" key by key (a layer that sets only paths.peers keeps the db of
// the layer below, and one that sets only paths.db keeps its peers).
//
// The repo's own file is untrusted unless the matching repos entry has
// trust_repo_config true. An untrusted file keeps languages.<n>.extensions,
// extractor (names) and the other non-command language fields, index and search
// (data only); its paths,
// extractors, language command/args/env, embed and summarize are dropped, each
// with a note. Its paths.db is kept only when it is a bare file name
// (workspace.IsBareName: "myindex.sqlite", no separator, no "~", no "{root}"), which
// can only name a file inside <root>/.index/; any other value is dropped with a note. For a language that exists in an earlier layer its fields overlay
// that entry field by field. repos and trust_repo_config in the repo's file are
// always ignored (with a note). Repos entries match by canonical path.
//
// The notes are for the user (print them to stderr).
func LoadLayered(central, root string, getenv func(string) string) (Config, Sources, []string, error) {
	return LoadLayeredDiscover(central, root, getenv, nil)
}

// Discovery lets LoadLayeredDiscover fall back to the languages and extractors
// Discover finds on this machine. Home is the home directory (the PowerShell
// plugin cache is looked up under it); LookPath nil means exec.LookPath.
type Discovery struct {
	Home     string
	LookPath func(string) (string, error)
}

// DiscoveredSource is the Sources value of every language and extractor that
// came from discovery instead of a file.
const DiscoveredSource = "discovered"

// Values of Sources["discovery_state"], the three cases of the language rule.
const (
	DiscoveryDiscovered = "discovered" // no file defines a language: the discovered ones are used
	DiscoveryConfigured = "configured" // a trusted file defines at least one language: it is the truth
	DiscoveryOff        = "off"        // a trusted file sets "languages": {}: no language at all
)

// LoadLayeredDiscover is LoadLayered with zero configuration. When d is not nil
// the languages are decided by section, not by file:
//
//   - a trusted layer (the central file, its repos entry for this repo, or the
//     repo's own file once trusted) defines at least one language: those are the
//     languages, nothing is discovered (state "configured");
//   - otherwise, a trusted layer that has a "languages" key with no entries
//     (`"languages": {}`) means none: discovery is off (state "off");
//   - otherwise the languages and extractors that Discover finds are the base
//     layer, computed now and not written (state "discovered"); an untrusted repo
//     file's language entries overlay it as they overlay any earlier layer.
//
// A central file that has no "languages" key, or no file at all, therefore
// discovers; a file without languages is not an off switch.
// Sources["discovery"] holds a sentence for the state and Sources["discovery_state"]
// the state (both only when d is not nil).
func LoadLayeredDiscover(central, root string, getenv func(string) string, d *Discovery) (Config, Sources, []string, error) {
	src := Sources{"paths": "default", "embed": "default", "summarize": "default", "search": "default", "index": "default", "warmup": "default"}
	g, gsec, gentries, gfound, err := readFile(central)
	if err != nil {
		return Config{}, nil, nil, err
	}
	merged := Config{Languages: map[string]Language{}, Extractors: map[string]Extractor{}}
	var layers []layer
	var notes []string
	trusted := false
	if gfound {
		if gsec["trust_repo_config"] {
			return Config{}, nil, nil, fmt.Errorf("config %s: trust_repo_config is only allowed inside a repos entry (repos.\"<root>\")", central)
		}
		for _, key := range sortedRepoKeys(g.Repos) {
			if gentries[key]["repos"] {
				return Config{}, nil, nil, fmt.Errorf("config %s: repos.%q.repos is not allowed (a repos entry cannot hold repos)", central, key)
			}
		}
		canon, err := canonKeys(g.Repos)
		if err != nil {
			return Config{}, nil, nil, fmt.Errorf("config %s: %w", central, err)
		}
		merged.Repos = g.Repos
		layers = append(layers, layer{central, g, gsec, true})
		if key, ok := canon[canonPath(root)]; ok {
			e := g.Repos[key]
			esrc := central + "#repos." + key
			src["repos"] = esrc
			trusted = e.TrustRepoConfig
			layers = append(layers, layer{esrc, e, gentries[key], true})
		}
	}
	rp := RepoPath(root)
	includeFix := fmt.Sprintf("set it in %s under repos.\"%s\" instead, or set trust_repo_config to true there", central, root)
	r, rsec, _, rfound, err := readFile(rp)
	if err != nil {
		return Config{}, nil, nil, err
	}
	if rfound {
		fix := fmt.Sprintf("repos.\"%s\"", root)
		if rsec["repos"] {
			notes = append(notes, fmt.Sprintf("%s: ignored repos (a repo file cannot configure repos); set it in %s under %s", rp, central, fix))
		}
		if rsec["trust_repo_config"] {
			notes = append(notes, fmt.Sprintf("%s: ignored trust_repo_config (a repo cannot trust itself); set %s.trust_repo_config to true in %s", rp, fix, central))
		}
		l := layer{rp, r, rsec, trusted}
		if !trusted {
			var gn []string
			l, gn, merged.gate = gateLayer(l, fmt.Sprintf("define it in %s under %s, or set %s.trust_repo_config to true", central, fix, fix))
			notes = append(notes, gn...)
		}
		layers = append(layers, l)
	}
	// An untrusted repo file may turn automatic runs down (edit -> session -> off), never up:
	// with auto_create a raised index.auto would let a repo start the first index (and its
	// language servers) that the central file switched off.
	cur := DefaultAuto
	for i, l := range layers {
		if l.sections["index"] && l.cfg.Index.Auto != "" {
			if !l.trusted && autoRank(l.cfg.Index.Auto) > autoRank(cur) {
				notes = append(notes, fmt.Sprintf("%s: ignored index.auto %q (a repo file can only lower index.auto, it is %q)", l.source, l.cfg.Index.Auto, cur))
				l.cfg.Index.Auto = ""
				layers[i] = l
			} else {
				cur = l.cfg.Index.Auto
			}
		}
	}
	// index.include only narrows. An untrusted repo file may set it when no earlier
	// layer did; it may not replace or clear a list an earlier layer set, which
	// would let it index more than that list allows.
	var incl []string
	for i, l := range layers {
		if !l.sections["index"] || l.cfg.Index.Include == nil {
			continue
		}
		if l.trusted {
			incl = l.cfg.Index.Include
			continue
		}
		switch {
		case len(l.cfg.Index.Include) == 0:
			l.cfg.Index.Include = nil
			layers[i] = l
		case len(incl) > 0:
			notes = append(notes, fmt.Sprintf("%s: ignored index.include (a repo file cannot replace the include list set by a trusted file, which would widen what is indexed); %s", l.source, includeFix))
			l.cfg.Index.Include = nil
			layers[i] = l
		default:
			incl = l.cfg.Index.Include
		}
	}
	// index.ignore only adds. An untrusted repo file's list is appended to the earlier
	// ones; a leading "!" would re-include what an earlier pattern skips, so such
	// patterns are dropped. A trusted layer keeps them (later patterns win).
	for i, l := range layers {
		if l.trusted || !l.sections["index"] || len(l.cfg.Index.Ignore) == 0 {
			continue
		}
		kept := make([]string, 0, len(l.cfg.Index.Ignore))
		var dropped []string
		for _, p := range l.cfg.Index.Ignore {
			if strings.HasPrefix(p, "!") {
				dropped = append(dropped, strconv.Quote(p))
			} else {
				kept = append(kept, p)
			}
		}
		if len(dropped) > 0 {
			notes = append(notes, fmt.Sprintf("%s: ignored index.ignore negation(s) %s (a repo file cannot re-include what a trusted file or the defaults skip); %s", l.source, strings.Join(dropped, ", "), includeFix))
			l.cfg.Index.Ignore = kept
			layers[i] = l
		}
	}
	if d != nil {
		layers = append(discoveryBase(d, layers, central, gfound, src), layers...)
	}
	for _, l := range layers {
		l.mergeInto(&merged, src)
	}
	// the cache is shared by every repo: only the top level of the central file
	// (and the environment, applied by finish) says where it is
	merged.SummaryCache = g.SummaryCache
	for _, l := range layers {
		if l.source != central && l.source != DiscoveredSource && l.sections["summary_cache"] {
			notes = append(notes, fmt.Sprintf("%s: ignored summary_cache (only the top level of %s can set it)", l.source, central))
		}
	}
	merged.TrustRepoConfig = trusted
	finish(&merged, getenv)
	return merged, src, notes, nil
}

// discoveryBase decides the language rule (see LoadLayeredDiscover) over the
// layers that exist, records the state and its sentence in src, and returns the
// discovered layer to put under them (nil unless the state is "discovered").
func discoveryBase(d *Discovery, layers []layer, central string, gfound bool, src Sources) []layer {
	var definer, none string
	n := 0
	for _, l := range layers {
		if !l.trusted || !l.sections["languages"] {
			continue
		}
		if len(l.cfg.Languages) > 0 {
			n += len(l.cfg.Languages)
			if definer == "" {
				definer = l.source
			}
		} else if none == "" {
			none = l.source
		}
	}
	switch {
	case definer != "":
		src["discovery_state"] = DiscoveryConfigured
		src["discovery"] = fmt.Sprintf("%s defines languages: they are used and nothing is discovered (to use the discovered ones, remove the \"languages\" key)", definer)
		return nil
	case none != "":
		src["discovery_state"] = DiscoveryOff
		src["discovery"] = fmt.Sprintf("%s sets \"languages\": {}: discovery is off and no language is indexed (remove the key to discover, or add languages)", none)
		return nil
	}
	why := fmt.Sprintf("%s has no \"languages\" key", central)
	if !gfound {
		why = fmt.Sprintf("there is no config file at %s", central)
	}
	langs, exs := Discover(d.Home, d.LookPath)
	src["discovery_state"] = DiscoveryDiscovered
	src["discovery"] = fmt.Sprintf("%s: the languages and extractors below were discovered on this machine just now and nothing was written; `code-index config init` writes them to that file for editing", why)
	return []layer{{DiscoveredSource, Config{Languages: langs, Extractors: exs}, map[string]bool{}, true}}
}

// autoRank orders the values of index.auto: off < session < edit (an unknown value ranks as edit).
func autoRank(a string) int {
	switch a {
	case AutoOff:
		return 0
	case AutoSession:
		return 1
	}
	return 2
}

// mergeInto applies l over c, recording sources.
func (l layer) mergeInto(c *Config, src Sources) {
	if l.sections["preset"] && l.cfg.Preset != "" {
		c.Preset, src["preset"] = l.cfg.Preset, l.source
	}
	if l.sections["paths"] {
		// key by key: a layer that leaves db or peers out keeps the earlier
		// value (a repos entry that only sets peers keeps the central db, and one
		// that only sets db keeps the central peers); "peers": [] clears the list
		prev := c.Paths
		c.Paths, src["paths"] = l.cfg.Paths, l.source
		if c.Paths.DB == "" {
			c.Paths.DB = prev.DB
		}
		if c.Paths.Peers == nil {
			c.Paths.Peers = prev.Peers
		}
	}
	if l.sections["search"] {
		// key by key: a layer that sets only default_k keeps the other knobs of
		// the layers below. An untrusted file cannot change include_peers.
		c.Search, src["search"] = mergeSearch(c.Search, l.cfg.Search, l.trusted), l.source
	}
	if l.sections["embed"] {
		c.Embed, src["embed"] = l.cfg.Embed, l.source
	}
	if l.sections["summarize"] {
		c.Summarize, src["summarize"] = l.cfg.Summarize, l.source
	}
	if l.sections["index"] {
		c.Index, src["index"] = mergeIndex(c.Index, l.cfg.Index, l.trusted), l.source
	}
	if l.sections["warmup"] {
		c.Warmup, src["warmup"] = c.Warmup.merge(l.cfg.Warmup), l.source
	}
	for n, lang := range l.cfg.Languages {
		if !l.trusted {
			lang = overlayLanguage(c.Languages[n], lang)
		}
		c.Languages[n] = lang
		src["languages."+n] = l.source
	}
	for n, e := range l.cfg.Extractors {
		c.Extractors[n] = e
		src["extractors."+n] = l.source
	}
}

// mergeSearch applies the keys layer sets over base. Zero means "not set" for
// every knob. include_peers is taken only from a trusted layer.
func mergeSearch(base, layer SearchConfig, trusted bool) SearchConfig {
	set := func(dst *int, v int) {
		if v != 0 {
			*dst = v
		}
	}
	set(&base.DefaultK, layer.DefaultK)
	set(&base.RRFK, layer.RRFK)
	set(&base.CandidateMultiplier, layer.CandidateMultiplier)
	set(&base.MinCandidates, layer.MinCandidates)
	set(&base.PathFilterMultiplier, layer.PathFilterMultiplier)
	set(&base.PathFilterMax, layer.PathFilterMax)
	set(&base.EmbedTimeoutMS, layer.EmbedTimeoutMS)
	set(&base.MaxTerms, layer.MaxTerms)
	if trusted && layer.IncludePeers != nil {
		base.IncludePeers = layer.IncludePeers
	}
	if layer.RankCentrality != nil {
		base.RankCentrality = layer.RankCentrality
	}
	return base
}

// mergeIndex applies the keys layer sets over base, key by key. The trust gates
// (gateLayer and the passes in LoadLayeredDiscover) already cleared what an
// untrusted layer may not set; the one gate left here is body_max_file_size,
// which an untrusted layer can only lower.
func mergeIndex(base, layer Index, trusted bool) Index {
	base.Ignore = mergeIgnore(base.Ignore, layer.Ignore, trusted)
	if layer.Include != nil {
		base.Include = layer.Include // a layer that leaves include out keeps the earlier list; "include": [] in a trusted file clears it
	}
	if layer.MaxFileSize != 0 {
		base.MaxFileSize = layer.MaxFileSize
	}
	if layer.SecretIgnore != nil {
		base.SecretIgnore = layer.SecretIgnore // an untrusted file cannot switch the secret ignores off (gateLayer)
	}
	if layer.Auto != "" {
		base.Auto = layer.Auto
	}
	if layer.AutoDebounceMS != 0 {
		base.AutoDebounceMS = layer.AutoDebounceMS
	}
	if layer.AutoDeadlineS != 0 {
		base.AutoDeadlineS = layer.AutoDeadlineS
	}
	if layer.AutoModelS != 0 {
		base.AutoModelS = layer.AutoModelS
	}
	if layer.AutoEmbed != nil {
		base.AutoEmbed = layer.AutoEmbed
	}
	if layer.AutoSummarize != nil {
		base.AutoSummarize = layer.AutoSummarize
	}
	if layer.AutoCreate != nil {
		base.AutoCreate = layer.AutoCreate
	}
	if layer.BodySearch != nil {
		base.BodySearch = layer.BodySearch
	}
	if layer.TextFallback != nil {
		base.TextFallback = layer.TextFallback
	}
	if layer.Usages != nil {
		base.Usages = layer.Usages
	}
	if layer.Imports != nil {
		base.Imports = layer.Imports
	}
	if layer.BodyMaxFileSize > 0 {
		if trusted {
			base.BodyMaxFileSize = layer.BodyMaxFileSize
		} else {
			// an untrusted file can only lower the limit
			limit := base.BodyMaxFileSize
			if limit <= 0 {
				limit = DefaultBodyMaxFileSize
			}
			base.BodyMaxFileSize = min(layer.BodyMaxFileSize, limit)
		}
	}
	return base
}

// mergeIgnore layers index.ignore. A layer that leaves the key out (nil) changes
// nothing. An explicit empty list clears the list when the layer is trusted and
// is a no-op otherwise. A non-empty list is appended to the earlier one with
// exact duplicates dropped, order kept (later patterns win). Before any layer set
// the key, a trusted list replaces the built-in defaults, while an untrusted
// list is appended to them, so a repo file can only add to what is skipped.
func mergeIgnore(prev, with []string, trusted bool) []string {
	if with == nil {
		return prev
	}
	if len(with) == 0 {
		if trusted {
			return []string{}
		}
		return prev
	}
	if prev == nil {
		if trusted {
			return dedupe(with)
		}
		prev = DefaultIgnore
	}
	return dedupe(append(append([]string(nil), prev...), with...))
}

// dedupe drops exact duplicates, keeping the first occurrence.
func dedupe(l []string) []string {
	seen := make(map[string]bool, len(l))
	out := make([]string, 0, len(l))
	for _, p := range l {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// RepoIgnore returns the index.ignore list of the repo's own file at root and
// whether that file sets one. It reads the file only (no layering).
func RepoIgnore(root string) ([]string, bool) {
	r, sec, _, found, err := readFile(RepoPath(root))
	if err != nil || !found || !sec["index"] || r.Index.Ignore == nil {
		return nil, false
	}
	return r.Index.Ignore, true
}

// overlayLanguage sets the fields of with that over has, leaving the others
// (the command, args and env of an earlier layer) as they were.
func overlayLanguage(base, with Language) Language {
	if with.Extensions != nil {
		base.Extensions = with.Extensions
	}
	if with.Extractor != "" {
		base.Extractor = with.Extractor
	}
	if with.LanguageID != "" {
		base.LanguageID = with.LanguageID
	}
	if with.StartupTimeoutS != 0 {
		base.StartupTimeoutS = with.StartupTimeoutS
	}
	if with.RequestTimeoutS != 0 {
		base.RequestTimeoutS = with.RequestTimeoutS
	}
	return base
}

// gateLayer is the allowlist applied to an untrusted repo file: it keeps index, search
// and, per language, extensions, extractor, language_id and the timeouts. It
// returns the filtered layer, one note per dropped key, and the hints Validate
// appends when a kept name points at something that was dropped.
func gateLayer(l layer, fix string) (layer, []string, map[string]string) {
	var notes []string
	gate := map[string]string{}
	drop := func(key, why string) string {
		n := fmt.Sprintf("%s: ignored %s (%s); %s", l.source, key, why, fix)
		notes = append(notes, n)
		return n
	}
	const cmds = "a repo file cannot define commands unless trusted"
	const dest = "a repo file cannot choose where source is sent unless trusted"
	const where = `a repo file may only name the database with a bare file name such as "myindex.sqlite", which is kept in .index/; a path needs trust`
	out := l
	out.sections = map[string]bool{}
	for k, v := range l.sections {
		out.sections[k] = v
	}
	if l.sections["paths"] && l.cfg.Paths.Peers != nil {
		if len(l.cfg.Paths.Peers) > 0 {
			drop("paths.peers", "a repo file cannot make the tool read other directories unless trusted")
		}
		out.cfg.Paths.Peers = nil
	}
	if l.sections["search"] && l.cfg.Search.IncludePeers != nil {
		if *l.cfg.Search.IncludePeers {
			drop("search.include_peers", "a repo file cannot make searches read other repos unless trusted")
		}
		out.cfg.Search.IncludePeers = nil
	}
	if l.sections["paths"] {
		// a bare file name can only land inside <root>/.index/; it is kept unless
		// .index itself is a symlink (then it could land anywhere)
		switch name := l.cfg.Paths.DB; {
		case name == "" && l.cfg.Paths.Peers != nil:
			// a paths section that only holds peers (dropped above): no db to drop
		case !workspace.IsBareName(name) || workspace.CheckDBName(name) != nil:
			drop("paths.db "+strconv.Quote(name), where)
			out.sections["paths"], out.cfg.Paths = false, Paths{}
		case isSymlink(filepath.Dir(l.source)):
			drop("paths.db "+strconv.Quote(name), "the .index directory of this repo is a symbolic link, so the name could place the database anywhere")
			out.sections["paths"], out.cfg.Paths = false, Paths{}
		}
	}
	if l.sections["preset"] {
		if l.cfg.Preset != "" {
			drop("preset", "a repo file cannot choose the capacity preset, which sets how much work automatic and manual runs may do, unless trusted")
		}
		out.sections["preset"], out.cfg.Preset = false, ""
	}
	if l.sections["warmup"] {
		drop("warmup", "a repo file cannot make automatic runs load models unless trusted")
		out.sections["warmup"], out.cfg.Warmup = false, Warmup{}
	}
	if l.sections["embed"] {
		drop("embed", dest)
		out.sections["embed"], out.cfg.Embed = false, Embed{}
	}
	if l.sections["summarize"] {
		drop("summarize", dest)
		out.sections["summarize"], out.cfg.Summarize = false, provider.SummarizeConfig{}
	}
	if l.sections["index"] {
		if l.cfg.Index.SecretIgnore != nil {
			drop("index.secret_ignore", "a repo file cannot change the secret-file ignores unless trusted")
			out.cfg.Index.SecretIgnore = nil
		}
		const spend = "a repo file cannot make automatic runs spend money or compute unless trusted"
		if l.cfg.Index.AutoEmbed != nil {
			drop("index.auto_embed", spend)
			out.cfg.Index.AutoEmbed = nil
		}
		if l.cfg.Index.AutoSummarize != nil {
			drop("index.auto_summarize", spend)
			out.cfg.Index.AutoSummarize = nil
		}
		// An untrusted file may turn the first automatic index off, never on:
		// "true" cannot override a central "false".
		if l.cfg.Index.AutoCreate != nil && *l.cfg.Index.AutoCreate {
			drop("index.auto_create true", "a repo file can only switch automatic index creation off")
			out.cfg.Index.AutoCreate = nil
		}
		if l.cfg.Index.TextFallback != nil && *l.cfg.Index.TextFallback {
			drop("index.text_fallback true", "a repo file can only switch the plain-text fallback off")
			out.cfg.Index.TextFallback = nil
		}
		if l.cfg.Index.Usages != nil && *l.cfg.Index.Usages {
			drop("index.usages true", "a repo file can only switch usages off")
			out.cfg.Index.Usages = nil
		}
		if l.cfg.Index.Imports != nil && *l.cfg.Index.Imports {
			drop("index.imports true", "a repo file can only switch the import providers off")
			out.cfg.Index.Imports = nil
		}
		// Likewise body search: a repo file may switch it off, never on over a central false.
		if l.cfg.Index.BodySearch != nil && *l.cfg.Index.BodySearch {
			drop("index.body_search true", "a repo file can only switch body search off")
			out.cfg.Index.BodySearch = nil
		}
	}
	out.cfg.Extractors = nil
	for _, n := range sortedKeys(l.cfg.Extractors) {
		gate["extractors."+n] = drop("extractors."+n, cmds)
	}
	out.cfg.Languages = map[string]Language{}
	for _, n := range sortedKeys(l.cfg.Languages) {
		lang := l.cfg.Languages[n]
		if lang.Command != "" {
			gate["languages."+n+".command"] = drop("languages."+n+".command", cmds)
		}
		if len(lang.Args) > 0 {
			drop("languages."+n+".args", cmds)
		}
		if len(lang.Env) > 0 {
			drop("languages."+n+".env", cmds)
		}
		lang.Command, lang.Args, lang.Env = "", nil, nil
		out.cfg.Languages[n] = lang
	}
	return out, notes, gate
}

// isSymlink reports whether path is a symbolic link.
func isSymlink(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func sortedRepoKeys(m map[string]Config) []string { return sortedKeys(m) }

// canonPath is p made comparable: ~/ expanded, absolute, symlinks resolved and
// cleaned. When the path does not exist (EvalSymlinks fails) it is only made
// absolute and cleaned.
func canonPath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(h, p[1:])
		}
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

// canonKeys maps the canonical path of each repos key to the key. A key that is
// neither absolute nor under ~/ is an error, and so are two keys with the same
// canonical path.
func canonKeys(repos map[string]Config) (map[string]string, error) {
	out := map[string]string{}
	for _, key := range sortedRepoKeys(repos) {
		if !strings.HasPrefix(key, "~/") && !filepath.IsAbs(key) {
			return nil, fmt.Errorf("repos.%q: the key must be an absolute path or start with ~/", key)
		}
		c := canonPath(key)
		if other, dup := out[c]; dup {
			return nil, fmt.Errorf("repos.%q and repos.%q are the same directory (%s)", other, key, c)
		}
		out[c] = key
	}
	return out, nil
}

// validateRepos checks the shape of every repos entry, whether or not it
// matches the current repo: no nested repos, well-formed extractors, no two
// keys for one directory.
func (c Config) validateRepos() error {
	for _, key := range sortedRepoKeys(c.Repos) {
		e := c.Repos[key]
		if len(e.Repos) > 0 {
			return fmt.Errorf("repos.%q.repos is not allowed (a repos entry cannot hold repos)", key)
		}
		if err := workspace.ValidateDB(e.Paths.DB); err != nil {
			return fmt.Errorf("repos.%q.%w", key, err)
		}
		if err := validatePeers(fmt.Sprintf("repos.%q.paths.", key), e.Paths.Peers); err != nil {
			return err
		}
		if !PresetValid(e.Preset) {
			return fmt.Errorf("repos.%q.preset must be one of %s, got %q", key, strings.Join(PresetNames, ", "), e.Preset)
		}
		if err := e.Search.validate(fmt.Sprintf("repos.%q.", key)); err != nil {
			return err
		}
		if err := e.Warmup.validate(fmt.Sprintf("repos.%q.", key)); err != nil {
			return err
		}
		if err := e.Index.validate(fmt.Sprintf("repos.%q.", key)); err != nil {
			return err
		}
		for _, n := range sortedKeys(e.Extractors) {
			if err := validateExtractor(n, e.Extractors[n]); err != nil {
				return fmt.Errorf("repos.%q.%w", key, err)
			}
		}
	}
	_, err := canonKeys(c.Repos)
	return err
}
