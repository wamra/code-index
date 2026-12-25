package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// optionalValue is a flag that works bare (--diff) and with a value (--diff=REF).
type optionalValue struct {
	set bool
	val string
}

func (o *optionalValue) String() string { return o.val }
func (o *optionalValue) Set(s string) error {
	o.set = true
	if s != "true" {
		o.val = s
	}
	return nil
}
func (o *optionalValue) IsBoolFlag() bool { return true }

// symSpan is an indexed symbol with 1-based inclusive lines.
type symSpan struct {
	ID         int64
	Qualified  string
	Kind       string
	Start, End int
	Parent     int64
}

type interval [2]int

// subtractRange removes [lo, hi] from every interval.
func subtractRange(ivs []interval, lo, hi int) []interval {
	var out []interval
	for _, iv := range ivs {
		if hi < iv[0] || lo > iv[1] {
			out = append(out, iv)
			continue
		}
		if iv[0] < lo {
			out = append(out, interval{iv[0], lo - 1})
		}
		if iv[1] > hi {
			out = append(out, interval{hi + 1, iv[1]})
		}
	}
	return out
}

func intersect(ivs []interval, lo, hi int) []interval {
	var out []interval
	for _, iv := range ivs {
		if a, b := max(iv[0], lo), min(iv[1], hi); a <= b {
			out = append(out, interval{a, b})
		}
	}
	return out
}

// changedSymbols returns the symbols that own a changed line: a line is owned by
// the innermost symbol that contains it, so an edit inside a method names the
// method and not its class. A range of length 0 is a gap between lines Start and
// Start+1 (a deletion, or an insertion in the other side's numbering); it is
// owned by the innermost symbol that contains both lines. topLevel reports a
// change that no symbol contains. The result is in the order of syms.
func changedSymbols(syms []symSpan, ranges []lineRange) (owners []symSpan, topLevel bool) {
	var ivs []interval
	var gaps []int
	for _, r := range ranges {
		if r.Len > 0 {
			ivs = append(ivs, interval{r.Start, r.Start + r.Len - 1})
		} else {
			gaps = append(gaps, r.Start)
		}
	}
	children := map[int64][]symSpan{}
	for _, s := range syms {
		if s.Parent != 0 {
			children[s.Parent] = append(children[s.Parent], s)
		}
	}
	gapOwned := make([]bool, len(gaps))
	rest := ivs
	for _, s := range syms {
		own := intersect(ivs, s.Start, s.End)
		for _, c := range children[s.ID] {
			own = subtractRange(own, c.Start, c.End)
		}
		changed := len(own) > 0
		for gi, g := range gaps {
			if s.Start > g || s.End < g+1 {
				continue
			}
			inChild := false
			for _, c := range children[s.ID] {
				if c.Start <= g && c.End >= g+1 {
					inChild = true
					break
				}
			}
			if !inChild {
				changed = true
				gapOwned[gi] = true
			}
		}
		if changed {
			owners = append(owners, s)
		}
		rest = subtractRange(rest, s.Start, s.End)
	}
	for gi, g := range gaps {
		if !gapOwned[gi] {
			covered := false
			for _, s := range syms {
				if s.Start <= g && s.End >= g+1 {
					covered = true
					break
				}
			}
			if !covered {
				topLevel = true
			}
		}
	}
	return owners, topLevel || len(rest) > 0
}

type diffSymbol struct {
	Symbol    symRef    `json:"symbol"`
	EndLine   int       `json:"end_line"`
	Change    string    `json:"change"`              // modified, or removed (its file was deleted)
	CallSites int       `json:"call_sites"`          // edges found, before --limit
	Truncated int       `json:"truncated,omitempty"` // edges not listed because of --limit
	Edges     []edgeOut `json:"edges"`
}

type diffFile struct {
	Path            string       `json:"path"`
	OldPath         string       `json:"old_path,omitempty"`
	Status          string       `json:"status"`
	Indexed         bool         `json:"indexed"`
	Stale           bool         `json:"stale,omitempty"` // the file changed after it was indexed
	TopLevelChanges bool         `json:"top_level_changes,omitempty"`
	Note            string       `json:"note,omitempty"`
	Symbols         []diffSymbol `json:"symbols"`
}

type affectedFile struct {
	Path      string `json:"path"`
	CallSites int    `json:"call_sites"`
	Changed   bool   `json:"changed"` // the file is itself part of the diff
}

type diffReport struct {
	Base      string         `json:"base"`
	Depth     int            `json:"depth"`
	Kinds     []string       `json:"kinds,omitempty"`
	ExactOnly bool           `json:"exact_only,omitempty"`
	Files     []diffFile     `json:"files"`
	Affected  []affectedFile `json:"affected_files"`
}

// indexedFile is a row of files plus its symbols.
type indexedFile struct {
	id    int64
	mtime int64
	size  int64
	ok    bool
	syms  []symSpan
}

func loadIndexedFile(ctx context.Context, db *sql.DB, path string) (indexedFile, bool, error) {
	var f indexedFile
	var status string
	err := db.QueryRowContext(ctx, `SELECT id, COALESCE(mtime,0), COALESCE(size,0), status FROM files WHERE path = ?`, path).Scan(&f.id, &f.mtime, &f.size, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return f, false, nil
	}
	if err != nil {
		return f, false, err
	}
	f.ok = status == "ok"
	rows, err := db.QueryContext(ctx, `SELECT id, qualified_name, kind, start_line+1, end_line+1, COALESCE(parent_id,0)
		FROM symbols WHERE file_id = ? AND kind <> 'alias' ORDER BY start_line, end_line DESC, id`, f.id)
	if err != nil {
		return f, true, err
	}
	defer rows.Close()
	for rows.Next() {
		var s symSpan
		if err := rows.Scan(&s.ID, &s.Qualified, &s.Kind, &s.Start, &s.End, &s.Parent); err != nil {
			return f, true, err
		}
		f.syms = append(f.syms, s)
	}
	return f, true, rows.Err()
}

func cmdImpactDiff(diff optionalValue, pos []string, depth, limit int, kinds []string, exact, asJSON bool, out, errw io.Writer) int {
	ref := diff.val
	switch {
	case len(pos) > 1, ref != "" && len(pos) > 0:
		fmt.Fprintln(errw, "impact: --diff takes an optional REF and no SYMBOL")
		fmt.Fprintln(errw, impactUsage)
		return 2
	case len(pos) == 1:
		ref = pos[0]
	}
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "impact: %v", err)
	}
	defer st.Close()
	rec, out := newCallRec("impact", out)
	rec.open(st, root, errw)
	defer rec.flush()
	changes, base, err := gitChanges(root, ref)
	if err != nil {
		return fail(errw, "impact: --diff: %v", err)
	}
	ctx := context.Background()
	db := st.DB()
	rep := diffReport{Base: base, Depth: depth, Kinds: jsonKinds(kinds), ExactOnly: exact, Files: []diffFile{}, Affected: []affectedFile{}}
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	changedPaths := map[string]bool{}
	for _, c := range changes {
		changedPaths[c.Path] = true
	}
	totals := map[string]int{}
	for _, c := range changes {
		df := diffFile{Path: c.Path, Status: c.Status, Symbols: []diffSymbol{}}
		if c.OldPath != "" && c.OldPath != c.Path {
			df.OldPath = c.OldPath
		}
		// A deleted or renamed file is still indexed under its old path until the next sweep.
		indexPath := c.Path
		f, found, err := loadIndexedFile(ctx, db, indexPath)
		if err == nil && !found && df.OldPath != "" {
			indexPath = df.OldPath
			f, found, err = loadIndexedFile(ctx, db, indexPath)
		}
		if err != nil {
			return fail(errw, "impact: %v", err)
		}
		df.Indexed = found
		var owners []symSpan
		change := "modified"
		switch {
		case !found:
			df.Note = "not in the index (a language without an extractor, an ignored file, or added after the last index run)"
		case !f.ok:
			df.Note = "the index holds no symbols for it (its last index run failed)"
		case c.Status == "deleted":
			owners, change = f.syms, "removed"
		default:
			if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(c.Path))); err == nil &&
				(info.ModTime().UnixNano() != f.mtime || info.Size() != f.size) {
				df.Stale = true
				df.Note = "changed after it was indexed: symbol line numbers come from the older version, so the old and the new line ranges are both matched (run `code-index sweep` for exact results)"
			}
			var top bool
			owners, top = changedSymbols(f.syms, c.New)
			if df.Stale {
				oldOwners, oldTop := changedSymbols(f.syms, c.Old)
				seen := map[int64]bool{}
				for _, o := range owners {
					seen[o.ID] = true
				}
				for _, o := range oldOwners {
					if !seen[o.ID] {
						owners = append(owners, o)
					}
				}
				sort.SliceStable(owners, func(i, j int) bool { return owners[i].Start < owners[j].Start })
				top = top || oldTop
			}
			df.TopLevelChanges = top
		}
		for _, o := range owners {
			edges, err := impactEdgesKinds(ctx, db, o.ID, indexPath, depth, exact, kinds)
			if err != nil {
				return fail(errw, "impact: %v", err)
			}
			ds := diffSymbol{Symbol: symRef{o.Qualified, o.Kind, indexPath, o.Start}, EndLine: o.End, Change: change, CallSites: len(edges)}
			for _, e := range edges {
				totals[e.Path]++
			}
			if limit > 0 && len(edges) > limit {
				ds.Truncated = len(edges) - limit
				edges = edges[:limit]
			}
			if edges == nil {
				edges = []edgeOut{}
			}
			ds.Edges = edges
			df.Symbols = append(df.Symbols, ds)
		}
		rep.Files = append(rep.Files, df)
	}
	for p, n := range totals {
		rep.Affected = append(rep.Affected, affectedFile{Path: p, CallSites: n, Changed: changedPaths[p]})
	}
	sort.Slice(rep.Affected, func(i, j int) bool { return rep.Affected[i].Path < rep.Affected[j].Path })

	nsyms, sites, deepest := 0, 0, 1
	var answered []string // the changed files, then the files the callers are in
	for _, f := range rep.Files {
		nsyms += len(f.Symbols)
		answered = append(answered, f.Path)
		for _, sy := range f.Symbols {
			sites += sy.CallSites
			for _, e := range sy.Edges {
				deepest = max(deepest, e.Depth)
			}
		}
	}
	for _, a := range rep.Affected {
		answered = append(answered, a.Path)
	}
	rec.answer(sites, deepest, answered)
	if asJSON {
		printJSON(out, rep)
	} else {
		printDiffReport(out, rep, nsyms)
	}
	switch {
	case len(changes) == 0:
		fmt.Fprintf(errw, "impact: no changes against %s\n", base)
	case nsyms == 0:
		fmt.Fprintf(errw, "impact: %d changed file(s) against %s, none with a changed indexed symbol\n", len(changes), base)
	}
	return 0
}

func printDiffReport(out io.Writer, rep diffReport, nsyms int) {
	fmt.Fprintf(out, "impact --diff %s: %d changed file(s), %d changed symbol(s), depth %d\n", rep.Base, len(rep.Files), nsyms, rep.Depth)
	if rep.ExactOnly {
		fmt.Fprintln(out, "(--exact: only edges with provenance exact are followed)")
	}
	for _, f := range rep.Files {
		head := f.Path + "  (" + f.Status
		if f.OldPath != "" {
			head += " from " + f.OldPath
		}
		fmt.Fprintf(out, "\n%s)\n", head)
		if f.Note != "" {
			fmt.Fprintf(out, "  note: %s\n", f.Note)
		}
		if f.TopLevelChanges {
			fmt.Fprintln(out, "  note: some changed lines are outside any indexed symbol (top-level code)")
		}
		for _, s := range f.Symbols {
			verb := ""
			if s.Change == "removed" {
				verb = "  [removed]"
			}
			fmt.Fprintf(out, "  %s %s  %s:%d-%d%s  (%d call site(s))\n", s.Symbol.Kind, s.Symbol.Qualified, s.Symbol.Path, s.Symbol.Line, s.EndLine, verb, s.CallSites)
			for _, e := range s.Edges {
				fmt.Fprintf(out, "    d%d  %s:%d  %s -> %s  %s%s\n", e.Depth, e.Path, e.Line, e.name(true), e.To, e.tag(), e.riskTag())
			}
			if s.Truncated > 0 {
				fmt.Fprintf(out, "    ... %d more (--limit)\n", s.Truncated)
			}
		}
	}
	if len(rep.Affected) == 0 {
		return
	}
	var b strings.Builder
	for _, a := range rep.Affected {
		mark := ""
		if a.Changed {
			mark = ", changed"
		}
		fmt.Fprintf(&b, "  %s  (%d call site(s)%s)\n", a.Path, a.CallSites, mark)
	}
	fmt.Fprintf(out, "\naffected files (%d):\n%s", len(rep.Affected), b.String())
}
