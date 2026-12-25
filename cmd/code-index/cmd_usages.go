package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/ignore"
	"github.com/wamra/code-index/internal/indexer"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

const (
	usagesSchema = "code-usages/1"
	usagesUsage  = "usages: usage: usages SYMBOL [--kind call,read,write,type,other] [--path TEXT|GLOB|re:REGEX] [--cap N] [--budget CHARS] [--via-implementations] [--json]   (N >= 1; CHARS >= 200)"
)

// usageKindOrder is the order of the usage kinds in every answer. call comes from
// the call edges, the others from the uses edges.
var usageKindOrder = []string{"call", "read", "write", "type", "other"}

// useEdgeKinds selects the uses edges in the counts of stats and status.
const useEdgeKinds = `kind = 'uses'`

type useSite struct {
	Kind       string `json:"kind"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Col        int    `json:"col"`
	In         string `json:"in"`                   // the enclosing symbol; the file path for top-level code
	InKind     string `json:"in_kind"`              // its kind, or "file"
	Confidence string `json:"confidence,omitempty"` // call sites only: exact, candidate, ...
	Via        string `json:"via,omitempty"`        // with --via-implementations: the implementation the site reaches
}

type usagesCompleteness struct {
	Complete    bool     `json:"complete"`
	Reasons     []string `json:"reasons"`
	UsageStage  string   `json:"usage_stage"` // complete, cut, off, none, missing (the language of the symbol)
	ChangedFile int      `json:"changed_files"`
	FailedFiles int      `json:"failed_files"`
	TextOnly    int      `json:"text_only_files"`
	Dynamic     int      `json:"dynamic_calls"`
	Candidate   int      `json:"candidate_calls"`
}

type usagesJSON struct {
	Schema             string         `json:"schema"`
	Symbol             symRef         `json:"symbol"`
	Kinds              []string       `json:"kinds"`
	Path               string         `json:"path,omitempty"`
	Counts             map[string]int `json:"counts"`
	Total              int            `json:"total"`
	Sites              []useSite      `json:"sites"`
	ViaImplementations struct {
		Asked           bool `json:"asked"`
		Implementations int  `json:"implementations"`
		Sites           int  `json:"sites"` // the sites the implementations add, listed only when asked
	} `json:"via_implementations"`
	Completeness usagesCompleteness `json:"completeness"`
	Notes        []string           `json:"notes"`
}

// usagePathFilter reads a --path value like search does: plain text is a
// substring of the path, text with * ? [ a glob, "re:" a regular expression.
func usagePathFilter(p string) (func(string) bool, error) {
	if p == "" {
		return func(string) bool { return true }, nil
	}
	if strings.HasPrefix(p, ignore.RegexPrefix) || ignore.HasMeta(p) {
		m, err := ignore.CompilePath(p)
		if err != nil {
			return nil, fmt.Errorf("--path: %w", err)
		}
		return m, nil
	}
	return func(s string) bool { return strings.Contains(s, p) }, nil
}

func parseUsageKinds(s string) ([]string, bool) {
	if strings.TrimSpace(s) == "" {
		return append([]string(nil), usageKindOrder...), true
	}
	seen := map[string]bool{}
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		ok := false
		for _, k := range usageKindOrder {
			ok = ok || k == p
		}
		if !ok || seen[p] {
			return nil, false
		}
		seen[p] = true
	}
	var out []string
	for _, k := range usageKindOrder {
		if seen[k] {
			out = append(out, k)
		}
	}
	return out, true
}

func inPlaceholder(name, kind, p string) (string, string) {
	if name == "" {
		return p, "file"
	}
	return name, kind
}

// loadUseSites reads the sites that reach the symbols ids: the call edges as kind
// call and the uses edges with their usage. via maps a destination id to the name
// of the implementation it stands for ("" for the target itself).
func loadUseSites(ctx context.Context, db *sql.DB, ids []int64, via map[int64]string) ([]useSite, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	list := make([]string, len(ids))
	for i, id := range ids {
		list[i] = strconv.FormatInt(id, 10)
	}
	rows, err := db.QueryContext(ctx, `SELECT e.kind, COALESCE(e.usage,''), f.path, e.line+1, e.col+1, COALESCE(ss.qualified_name,''), COALESCE(ss.kind,''), e.confidence, e.dst_symbol_id
		FROM edges e JOIN files f ON f.id = e.file_id LEFT JOIN symbols ss ON ss.id = e.src_symbol_id
		WHERE e.kind IN ('calls','uses') AND e.dst_symbol_id IN (`+strings.Join(list, ",")+`)
		ORDER BY f.path, e.line, e.col, e.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []useSite
	for rows.Next() {
		var kind, usage, p, in, inKind, conf string
		var line, col int
		var dst int64
		if err := rows.Scan(&kind, &usage, &p, &line, &col, &in, &inKind, &conf, &dst); err != nil {
			return nil, err
		}
		s := useSite{Kind: "call", Path: p, Line: line, Col: col, Via: via[dst]}
		if kind == "uses" {
			s.Kind = usage
			if s.Kind == "" {
				s.Kind = "other"
			}
		} else {
			s.Confidence = conf
		}
		s.In, s.InKind = inPlaceholder(in, inKind, p)
		out = append(out, s)
	}
	return out, rows.Err()
}

// implementations are the symbols that implement the target (implements edges whose
// dst is the target), with their qualified names.
func implementations(ctx context.Context, db *sql.DB, id int64) (map[int64]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT s.id, s.qualified_name FROM edges e JOIN symbols s ON s.id = e.src_symbol_id
		WHERE e.kind='implements' AND e.dst_symbol_id=? ORDER BY s.qualified_name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var sid int64
		var name string
		if err := rows.Scan(&sid, &name); err != nil {
			return nil, err
		}
		out[sid] = name
	}
	return out, rows.Err()
}

func cmdUsages(args []string, out, errw io.Writer) int {
	fs := newFlags("usages", errw)
	kindFlag := fs.String("kind", "", "usage kinds to list, comma list of call, read, write, type, other (default all)")
	pathFlag := fs.String("path", "", "only sites in files whose path matches: text (substring), a glob, or re:REGEX")
	capN := fs.Int("cap", 50, "most sites listed per usage kind in the text answer")
	budget := fs.Int("budget", 10000, "most characters of the site listing; the sites left out are counted per kind")
	via := fs.Bool("via-implementations", false, "also list the sites that use the implementations of an interface or interface method")
	asJSON := fs.Bool("json", false, "print JSON (schema code-usages/1; --cap and --budget do not apply: every site is printed)")
	pos, err := parseInterspersed(fs, args)
	kinds, kindsOK := parseUsageKinds(*kindFlag)
	if err != nil || len(pos) != 1 || !kindsOK || *capN < 1 || *budget < 200 {
		fmt.Fprintln(errw, usagesUsage)
		return 2
	}
	keep, perr := usagePathFilter(*pathFlag)
	if perr != nil {
		fmt.Fprintf(errw, "usages: %v\n", perr)
		return 2
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "usages: %v", err)
	}
	defer st.Close()
	rec, out := newCallRec("usages", out)
	rec.open(st, root, errw)
	defer rec.flush()
	ctx := context.Background()
	sym, ok := graphSymbol(ctx, st, root, "usages", pos[0], errw)
	if !ok {
		return 1
	}
	db := st.DB()
	sites, err := loadUseSites(ctx, db, []int64{sym.ID}, nil)
	if err != nil {
		return fail(errw, "usages: %v", err)
	}
	impls, err := implementations(ctx, db, sym.ID)
	if err != nil {
		return fail(errw, "usages: %v", err)
	}
	var viaSites []useSite
	if len(impls) > 0 {
		ids := make([]int64, 0, len(impls))
		for id := range impls {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		if viaSites, err = loadUseSites(ctx, db, ids, impls); err != nil {
			return fail(errw, "usages: %v", err)
		}
	}
	filter := func(in []useSite) []useSite {
		var o []useSite
		for _, s := range in {
			if keep(s.Path) && slicesHas(kinds, s.Kind) {
				o = append(o, s)
			}
		}
		return o
	}
	// the sites the implementations add are counted whatever --kind and --path say; a site
	// the symbol has itself is not added again (a call through the interface is also a call
	// of the implementation the server picked)
	direct := map[string]bool{}
	for _, s := range sites {
		direct[fmt.Sprintf("%s:%d:%d", s.Path, s.Line, s.Col)] = true
	}
	var extra []useSite
	for _, s := range filter(viaSites) {
		if !direct[fmt.Sprintf("%s:%d:%d", s.Path, s.Line, s.Col)] {
			extra = append(extra, s)
		}
	}
	nVia := len(extra)
	sites = filter(sites)
	if *via {
		sites = append(sites, extra...)
		sortSites(sites)
	}
	comp := usagesCompletenessOf(ctx, st, root, sym)
	counts := map[string]int{}
	for _, s := range sites {
		counts[s.Kind]++
	}
	var notes []string
	if len(impls) > 0 && !*via {
		notes = append(notes, fmt.Sprintf("%d more site(s) use its %d implementation(s); add --via-implementations to list them", nVia, len(impls)))
	}
	if len(impls) > 0 && *via {
		notes = append(notes, fmt.Sprintf("%d site(s) come from its %d implementation(s) (each line says which)", nVia, len(impls)))
	}
	paths := make([]string, 0, len(sites))
	for _, s := range sites {
		paths = append(paths, s.Path)
	}
	rec.answer(len(sites), 1, paths)
	if *asJSON {
		j := usagesJSON{Schema: usagesSchema, Symbol: ref(sym), Kinds: kinds, Path: *pathFlag, Counts: map[string]int{}, Total: len(sites), Sites: sites, Completeness: comp, Notes: notes}
		for _, k := range usageKindOrder {
			j.Counts[k] = counts[k]
		}
		if j.Sites == nil {
			j.Sites = []useSite{}
		}
		if j.Notes == nil {
			j.Notes = []string{}
		}
		j.ViaImplementations.Asked, j.ViaImplementations.Implementations, j.ViaImplementations.Sites = *via, len(impls), nVia
		printJSON(out, j)
		return 0
	}
	fmt.Fprint(out, usagesText(sym, sites, counts, kinds, comp, notes, *capN, *budget, *pathFlag))
	return 0
}

func slicesHas(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func sortSites(s []useSite) {
	sort.SliceStable(s, func(i, j int) bool {
		a, b := s[i], s[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Col < b.Col
	})
}

// usagesText renders the header, the completeness line, the notes and then the
// sites grouped by usage kind and file. The listing is kept within the budget by
// taking sites round-robin from the kinds; what is left out is counted per kind.
func usagesText(sym symRow, sites []useSite, counts map[string]int, kinds []string, comp usagesCompleteness, notes []string, capN, budget int, pathFilter string) string {
	byKind := map[string][]useSite{}
	for _, s := range sites {
		byKind[s.Kind] = append(byKind[s.Kind], s)
	}
	var parts []string
	for _, k := range usageKindOrder {
		if slicesHas(kinds, k) {
			parts = append(parts, fmt.Sprintf("%s %d", k, counts[k]))
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "usages %s (%s %s:%d) | %d sites: %s", sym.Qualified, sym.Kind, sym.Path, sym.StartLine, len(sites), strings.Join(parts, ", "))
	if len(kinds) != len(usageKindOrder) {
		b.WriteString(" | kinds=" + strings.Join(kinds, ","))
	}
	if pathFilter != "" {
		b.WriteString(" | path=" + pathFilter)
	}
	fmt.Fprintf(&b, " | changed since index: %d files\n", comp.ChangedFile)
	b.WriteString(completenessLine(comp) + "\n")
	for _, n := range notes {
		b.WriteString("note: " + n + "\n")
	}
	take := map[string]int{}
	for _, k := range kinds {
		take[k] = 0
	}
	limit := func(k string) int { return min(len(byKind[k]), capN) }
	render := func() string { return usageGroups(byKind, kinds, take) }
	left := budget - b.Len()
	closed := map[string]bool{}
	for active := true; active; {
		active = false
		for _, k := range kinds {
			if closed[k] || take[k] >= limit(k) {
				continue
			}
			take[k]++
			if len(render()) > left {
				take[k]--
				closed[k] = true
				continue
			}
			active = true
		}
	}
	b.WriteString(render())
	return b.String()
}

// usageGroups prints the first take[k] sites of each kind, grouped by file, and the
// number left out.
func usageGroups(byKind map[string][]useSite, kinds []string, take map[string]int) string {
	var b strings.Builder
	for _, k := range kinds {
		all := byKind[k]
		if len(all) == 0 {
			continue
		}
		n := take[k]
		fmt.Fprintf(&b, "%s (%d)\n", k, len(all))
		shown := all[:n]
		for i := 0; i < len(shown); {
			j := i
			for j < len(shown) && shown[j].Path == shown[i].Path {
				j++
			}
			fmt.Fprintf(&b, "  %s (%d)\n", shown[i].Path, countPath(all, shown[i].Path))
			for _, s := range shown[i:j] {
				fmt.Fprintf(&b, "    %s:%d  in %s%s\n", s.Path, s.Line, s.In, siteTag(s))
			}
			i = j
		}
		if more := len(all) - n; more > 0 {
			fmt.Fprintf(&b, "  +%d more %s site(s)\n", more, k)
		}
	}
	return b.String()
}

func countPath(all []useSite, p string) int {
	n := 0
	for _, s := range all {
		if s.Path == p {
			n++
		}
	}
	return n
}

func siteTag(s useSite) string {
	t := ""
	if s.Confidence != "" && s.Confidence != "exact" {
		t += " [" + s.Confidence + "]"
	}
	if s.Via != "" {
		t += " via " + s.Via
	}
	return t
}

func completenessLine(c usagesCompleteness) string {
	if c.Complete {
		return "complete: yes (the language server answered references for every indexed symbol; nothing changed since indexing; no file failed or is text only; no dynamic call mentions the name)"
	}
	return "complete: NO - " + strings.Join(c.Reasons, "; ")
}

// usagesCompletenessOf states whether the answer covers the whole workspace, or why
// not: files changed since indexing, files that failed, files without a server,
// the usage stage of the symbol's language, dynamic and candidate call edges.
func usagesCompletenessOf(ctx context.Context, st *store.Store, root string, sym symRow) usagesCompleteness {
	db := st.DB()
	c := usagesCompleteness{Reasons: []string{}}
	state := indexer.ParseUsageState(metaOf(ctx, st, indexer.UsagesMetaKey(sym.Lang)))
	c.UsageStage = state.Kind
	enabled := true
	if cfg, _, _, err := loadConfig(root); err == nil {
		enabled = cfg.Index.UsagesOn()
	}
	add := func(s string) { c.Reasons = append(c.Reasons, s) }
	switch {
	case !enabled:
		c.UsageStage = "off"
		add("index.usages is false: reads, writes and type uses are not refreshed (only call sites are current)")
	case state.Kind == "off":
		add("index.usages was false at the last index run: reads, writes and type uses are not refreshed")
	case state.Kind == "cut":
		add(fmt.Sprintf("the usage stage was cut by its time limit after %d of %d symbols (the next index run continues)", state.Reached, state.Targets))
	case state.Kind == "none":
		add(fmt.Sprintf("the %s language server does not list references: only call sites are known", sym.Lang))
	case state.Kind == "missing":
		add("usages were never computed for this index: run `code-index index` (only call sites are known until then)")
	}
	rows, err := db.QueryContext(ctx, `SELECT path, COALESCE(mtime,0), COALESCE(size,0), sha256, status, lang FROM files`)
	if err == nil {
		for rows.Next() {
			var p, sha, status, lang string
			var mtime, size int64
			if rows.Scan(&p, &mtime, &size, &sha, &status, &lang) != nil {
				continue
			}
			if status == "failed" {
				c.FailedFiles++
			}
			if lang == config.TextLang {
				c.TextOnly++
			}
			if search.Staleness(root, p, mtime, size, sha) != "" {
				c.ChangedFile++
			}
		}
		rows.Close()
	}
	if c.ChangedFile > 0 {
		add(fmt.Sprintf("%d file(s) changed since indexing (run `code-index index`)", c.ChangedFile))
	}
	if c.FailedFiles > 0 {
		add(fmt.Sprintf("%d file(s) failed to index", c.FailedFiles))
	}
	if c.TextOnly > 0 {
		add(fmt.Sprintf("%d file(s) are indexed as plain text only (no language server): their references are not known", c.TextOnly))
	}
	name := strings.ToLower(sym.Name)
	if name != "" {
		c.Dynamic = count(ctx, db, `SELECT count(*) FROM edges WHERE kind='calls' AND confidence='dynamic' AND instr(lower(COALESCE(dst_name,'')), ?1) > 0`, name)
	}
	if c.Dynamic > 0 {
		add(fmt.Sprintf("%d dynamic call(s) mention the name and cannot be resolved", c.Dynamic))
	}
	c.Candidate = count(ctx, db, `SELECT count(*) FROM edges WHERE kind='calls' AND confidence='candidate' AND dst_symbol_id=?`, sym.ID)
	if c.Candidate > 0 {
		add(fmt.Sprintf("%d call site(s) are candidates (the server answers references, not call hierarchy)", c.Candidate))
	}
	c.Complete = len(c.Reasons) == 0
	return c
}

func metaOf(ctx context.Context, st *store.Store, key string) string {
	v, _ := st.Meta(ctx, key)
	return v
}

// useCountsText is the line of stats and status that counts the uses edges apart
// from the call graph; "" when the index has none.
func useCountsText(ctx context.Context, db *sql.DB) string {
	n := count(ctx, db, `SELECT count(*) FROM edges WHERE `+useEdgeKinds+` AND dst_symbol_id IS NOT NULL`)
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d (%s)", n, breakdown(ctx, db, `SELECT COALESCE(usage,'other'), count(*) FROM edges WHERE `+useEdgeKinds+` AND dst_symbol_id IS NOT NULL GROUP BY usage ORDER BY count(*) DESC, usage`))
}
