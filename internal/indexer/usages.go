package indexer

import (
	"fmt"
	"strings"

	"github.com/wamra/code-index/internal/extract"
)

// EdgeUses is the kind of an edge for a reference to a symbol that is not a call
// (a read, a write, a use as a type). src is the symbol that encloses the site
// (NULL at the top level of the file), dst the referenced symbol; file, line and
// col are the site; edges.usage says how: read, write, type or other. The kind
// is new on purpose: databases of the first release can hold rows of kind
// "references", whose meaning was a call candidate, and the 'calls' rows with
// reason "references" are call candidates of a server without call hierarchy.
const EdgeUses = "uses"

// Values of edges.usage.
var usageKinds = map[string]bool{extract.UsageRead: true, extract.UsageWrite: true, extract.UsageType: true, extract.UsageOther: true}

// usagesVersion is the version of the usage extraction. A language whose
// meta["usages_lang:<lang>"] is neither the version nor the version with ":none"
// (its server cannot list references) has its edges computed once more while
// index.usages is on, files not indexed again. Raise it when the extraction changes.
const usagesVersion = "1"

func usagesMetaKey(lang string) string { return "usages_lang:" + lang }

// usagesCurrent reports whether a stored meta value needs no refill.
func usagesCurrent(stored string) bool {
	return stored == usagesVersion || stored == usagesVersion+":none"
}

// usageSummary adds up the outcome of the usage stage of one language's sessions.
type usageSummary struct {
	done, cut, none  bool
	targets, reached int
}

func (u *usageSummary) add(i extract.UsageInfo) {
	switch i.State {
	case extract.UsageDone:
		u.done = true
	case extract.UsageCut:
		u.cut = true
	case extract.UsageNone:
		u.none = true
	}
	u.targets += i.Targets
	u.reached += i.Reached
}

// metaValue is what usages_lang:<lang> holds after the edges were computed:
// "1" every symbol was asked, "1:cut R/T" the stage ended after R of T symbols,
// "1:off" index.usages was off (nothing was refreshed), "1:none" no session of
// the language lists references.
func (u usageSummary) metaValue(enabled bool) string {
	switch {
	case !enabled:
		return usagesVersion + ":off"
	case u.cut:
		return fmt.Sprintf("%s:cut %d/%d", usagesVersion, u.reached, u.targets)
	case u.done:
		return usagesVersion
	}
	return usagesVersion + ":none"
}

// siteDst identifies the destination of a use at a site.
type siteDst struct {
	file      int64
	line, col int
	dst       int64
}

// dropUsesAtCalls removes a uses row at a site that is also a calls row to the
// same symbol: the usages query adds the call edges itself.
func dropUsesAtCalls(rows []*edgeRow) []*edgeRow {
	calls := map[siteDst]bool{}
	for _, e := range rows {
		if e.kind == EdgeCalls && e.dst != 0 {
			calls[siteDst{e.file, e.line, e.col, e.dst}] = true
		}
	}
	out := rows[:0:0]
	for _, e := range rows {
		if e.kind == EdgeUses && calls[siteDst{e.file, e.line, e.col, e.dst}] {
			continue
		}
		out = append(out, e)
	}
	return out
}

// usageOf is the stored usage of a use record: one of usageKinds, else other.
func usageOf(r extract.Record) string {
	if u := strings.ToLower(r.Usage); usageKinds[u] {
		return u
	}
	return extract.UsageOther
}

// UsageState is what the last edge computation of a language did about usages.
type UsageState struct {
	// Kind is "complete" (every symbol was asked), "cut" (the stage ended early:
	// Reached of Targets symbols), "off" (index.usages was off at the last
	// computation: nothing was refreshed), "none" (no server of the language lists
	// references) or "missing" (never computed: an index made before usages, until
	// its next ordinary run).
	Kind             string
	Reached, Targets int
}

// ParseUsageState reads meta["usages_lang:<lang>"] (UsagesMetaKey).
func ParseUsageState(v string) UsageState {
	switch {
	case v == "":
		return UsageState{Kind: "missing"}
	case v == usagesVersion:
		return UsageState{Kind: "complete"}
	case v == usagesVersion+":none":
		return UsageState{Kind: "none"}
	case v == usagesVersion+":off":
		return UsageState{Kind: "off"}
	}
	s := UsageState{Kind: "missing"}
	if rest, ok := strings.CutPrefix(v, usagesVersion+":cut "); ok {
		s.Kind = "cut"
		fmt.Sscanf(rest, "%d/%d", &s.Reached, &s.Targets)
	}
	return s
}

// UsagesMetaKey is the meta key that holds the usage state of a language.
func UsagesMetaKey(lang string) string { return usagesMetaKey(lang) }
