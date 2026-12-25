package extract

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
	"unicode/utf16"

	"github.com/wamra/code-index/internal/lsp"
)

// Usage kinds of a "use" record.
const (
	UsageRead  = "read"
	UsageWrite = "write"
	UsageType  = "type"
	UsageOther = "other"
)

// Outcomes of the usage stage (UsageInfo.State).
const (
	UsageDone = "done" // every symbol was asked
	UsageCut  = "cut"  // the time limit ended the stage; the symbols not reached have no usages
	UsageNone = "none" // the server does not advertise referencesProvider: the stage did not run
)

// UsageInfo is what the usage stage of the last Edges call did.
type UsageInfo struct {
	State         string // "" when the stage was not asked for
	Targets       int    // symbols asked for their references
	Reached       int    // symbols whose answer was read before the stage ended
	Sites         int    // use records written
	Failed        int    // failed requests, counted and skipped
	HighlightReqs int    // documentHighlight requests
}

// UsageReporter is implemented by sessions that run the usage stage; the
// indexer reads the outcome after Edges.
type UsageReporter interface{ UsageResult() UsageInfo }

// UsageResult implements UsageReporter.
func (s *lspSession) UsageResult() UsageInfo { return s.usage }

// usageSkipKinds are symbols nobody refers to by name (documentSymbol of some
// servers lists literals and files).
var usageSkipKinds = map[string]bool{"file": true, "string": true, "number": true, "boolean": true, "array": true, "object": true, "key": true, "null": true}

// usageTypeKinds are the targets whose usages are all "type": no highlight is asked.
var usageTypeKinds = map[string]bool{"class": true, "struct": true, "interface": true, "enum": true, "typeparameter": true}

// usageTarget is a symbol asked for its references, and what came back.
type usageTarget struct {
	target
	kind     string
	typeLike bool
	sites    []lsp.Position // zero-based, in siteFile order
	siteFile []string
}

// declared is an indexed symbol whose name sits at a position.
type declared struct{ name, kind string }

type siteKey struct {
	file      string
	line, col int
}

// usageWindow is the time the usage stage may use: start..stop. A zero stop is no limit.
func usageWindow(ctx context.Context, budget time.Duration) (start, stop time.Time) {
	start = time.Now()
	if d, ok := ctx.Deadline(); ok {
		stop = start.Add(d.Sub(start) / 2)
	}
	if budget > 0 && (stop.IsZero() || start.Add(budget).Before(stop)) {
		stop = start.Add(budget)
	}
	return start, stop
}

// usages is the third part of phase 2. For every indexed symbol it asks the
// server for the references (declaration excluded) and writes each one that is
// not a call site of the same symbol as a "use" record. The kind of a use is
// type for a type-like symbol; for the others documentHighlight is asked once
// per symbol and file and the answer is matched by position (read, write); a
// server without documentHighlight, or no match, gives other. A reference on
// the name of an indexed symbol is a declaration and is dropped. Sites in files
// that were not requested are dropped. A failing request is counted and skipped;
// a dead server or a cancelled context ends the stage (the context's own error
// is returned, the stage's time limit is not an error: the stage reports cut).
func (e *edgeRun) usages(ctx context.Context, known []Record) error {
	s := e.s
	s.usage = UsageInfo{}
	if !s.env.Usages {
		return nil
	}
	if !s.caps.References {
		s.usage.State = UsageNone
		return nil
	}
	order, byFile, decl := usageTargets(known)
	start, stop := usageWindow(ctx, s.env.UsageBudget)
	uctx, cancel := ctx, context.CancelFunc(func() {})
	refsCtx := ctx
	if !stop.IsZero() {
		uctx, cancel = context.WithDeadline(ctx, stop)
		var cancel2 context.CancelFunc
		refsCtx, cancel2 = context.WithDeadline(ctx, start.Add(stop.Sub(start)*8/10))
		defer cancel2()
	}
	defer cancel()
	ur := &usageRun{e: e, decl: decl, order: order, byFile: byFile}
	cut, err := ur.references(ctx, refsCtx)
	if err != nil {
		return err
	}
	if s.caps.Highlight {
		hcut, err := ur.highlights(ctx, uctx)
		if err != nil {
			return err
		}
		cut = cut || hcut
	}
	ur.emit()
	s.usage.State = UsageDone
	if cut {
		s.usage.State = UsageCut
	}
	s.usage.Targets, s.usage.Reached, s.usage.Sites, s.usage.Failed, s.usage.HighlightReqs = ur.targets, ur.reached, ur.sites, ur.failed, ur.hreqs
	s.logf("  %s: usages %s: %d of %d symbol(s) asked, %d site(s), %d highlight request(s)", s.ex.lang, s.usage.State, ur.reached, ur.targets, ur.sites, ur.hreqs)
	if ur.failed > 0 {
		s.logf("  %s: %d usage request(s) failed (first: %v)", s.ex.lang, ur.failed, ur.first)
		if f, ok := e.requested(ur.firstFile); ok {
			e.records[f] = append(e.records[f], Record{
				T: TypeError, File: f,
				Message: fmt.Sprintf("%d usage request(s) failed (first: %v)", ur.failed, ur.first),
			})
		}
	}
	return nil
}

// usageTargets groups the symbols of known that can be referenced by file, in
// known's order, and collects the position of every symbol's name per file.
func usageTargets(known []Record) (order []string, byFile map[string][]*usageTarget, decl map[siteKey][]declared) {
	byFile = map[string][]*usageTarget{}
	decl = map[siteKey][]declared{}
	for _, r := range known {
		if !r.IsSymbol() || r.Name == "" || r.File == "" {
			continue
		}
		kind := r.Kind
		if r.T == TypeFunc && kind == "" {
			kind = "function"
		}
		line, col := r.SelLine, r.SelCol
		if line == 0 {
			line, col = r.Line, r.Col
		}
		k := siteKey{r.File, line - 1, max(col-1, 0)}
		decl[k] = append(decl[k], declared{r.Name, kind})
		if usageSkipKinds[kind] {
			continue
		}
		if _, ok := byFile[r.File]; !ok {
			order = append(order, r.File)
		}
		byFile[r.File] = append(byFile[r.File], &usageTarget{
			target:   target{name: r.Name, file: r.File, line: line - 1, col: max(col-1, 0)},
			kind:     kind,
			typeLike: usageTypeKinds[kind],
		})
	}
	return order, byFile, decl
}

// usageRun is the state of the usage stage.
type usageRun struct {
	e         *edgeRun
	decl      map[siteKey][]declared
	order     []string
	byFile    map[string][]*usageTarget
	kinds     map[*usageTarget][]string // per site, parallel to usageTarget.sites
	targets   int
	reached   int
	sites     int
	failed    int
	hreqs     int
	first     error
	firstFile string
}

// stageEnd tells a request error that ends the stage from one that only fails
// the request: it returns (cut, fatal).
func (ur *usageRun) stageEnd(parent, stage context.Context, err error) (cut bool, fatal error) {
	switch {
	case parent.Err() != nil:
		return false, parent.Err()
	case errors.Is(err, lsp.ErrClosed):
		return false, err
	case stage.Err() != nil:
		return true, nil
	}
	return false, nil
}

func (ur *usageRun) fail(file string, err error) {
	ur.failed++
	if ur.first == nil {
		ur.first, ur.firstFile = err, file
	}
}

// references asks for the references of every target. parent is the run's
// context, stage the usage stage's own (limited) one.
func (ur *usageRun) references(parent, stage context.Context) (cut bool, err error) {
	s := ur.e.s
	for _, file := range ur.order {
		ur.targets += len(ur.byFile[file])
	}
	for _, file := range ur.order {
		if stage.Err() != nil {
			return true, parent.Err()
		}
		data, rerr := os.ReadFile(file)
		if rerr != nil {
			continue
		}
		uri := lsp.PathToURI(file)
		if derr := s.cl.DidOpen(uri, s.ex.languageID(file), 1, normalizeText(data)); derr != nil {
			return false, fmt.Errorf("didOpen %s: %w", file, derr)
		}
		for _, t := range ur.byFile[file] {
			if stage.Err() != nil {
				s.cl.DidClose(uri)
				return true, parent.Err()
			}
			locs, rerr := s.cl.References(stage, uri, lsp.Position{Line: t.line, Character: t.col})
			if rerr != nil {
				c, fatal := ur.stageEnd(parent, stage, rerr)
				if fatal != nil || c {
					s.cl.DidClose(uri)
					return c, fatal
				}
				ur.fail(file, rerr)
				continue
			}
			ur.reached++
			selEnd := t.col + len(utf16.Encode([]rune(t.name)))
			seen := map[siteKey]bool{}
			for _, l := range locs {
				p := l.Range.Start
				f, ok := ur.e.requestedURI(l.URI)
				if !ok {
					continue
				}
				if f == file && p.Line == t.line && p.Character >= t.col && p.Character < selEnd {
					continue // the declaration itself
				}
				k := siteKey{f, p.Line, p.Character}
				if ur.isDeclarationOf(k, t) || seen[k] {
					continue // the name of an indexed symbol of the same name and kind: a declaration, not a use
				}
				seen[k] = true
				t.sites = append(t.sites, p)
				t.siteFile = append(t.siteFile, f)
			}
		}
		s.cl.DidClose(uri)
	}
	return false, nil
}

// highlights fills the kind of every site of the non-type targets: per target
// and file one documentHighlight request at the first site of the file, the
// answer matched to the sites by position.
func (ur *usageRun) highlights(parent, stage context.Context) (cut bool, err error) {
	s := ur.e.s
	ur.kinds = map[*usageTarget][]string{}
	type ask struct {
		t   *usageTarget
		idx []int // site indexes in the file
	}
	byFile := map[string][]ask{}
	var order []string
	for _, file := range ur.order {
		for _, t := range ur.byFile[file] {
			if t.typeLike || len(t.sites) == 0 {
				continue
			}
			ur.kinds[t] = make([]string, len(t.sites))
			perFile := map[string][]int{}
			var files []string
			for i, f := range t.siteFile {
				if _, ok := perFile[f]; !ok {
					files = append(files, f)
				}
				perFile[f] = append(perFile[f], i)
			}
			for _, f := range files {
				if _, ok := byFile[f]; !ok {
					order = append(order, f)
				}
				byFile[f] = append(byFile[f], ask{t, perFile[f]})
			}
		}
	}
	for _, file := range order {
		if stage.Err() != nil {
			return true, parent.Err()
		}
		data, rerr := os.ReadFile(file)
		if rerr != nil {
			continue
		}
		uri := lsp.PathToURI(file)
		if derr := s.cl.DidOpen(uri, s.ex.languageID(file), 1, normalizeText(data)); derr != nil {
			return false, fmt.Errorf("didOpen %s: %w", file, derr)
		}
		for _, a := range byFile[file] {
			if stage.Err() != nil {
				s.cl.DidClose(uri)
				return true, parent.Err()
			}
			ur.hreqs++
			hs, herr := s.cl.DocumentHighlight(stage, uri, a.t.sites[a.idx[0]])
			if herr != nil {
				c, fatal := ur.stageEnd(parent, stage, herr)
				if fatal != nil || c {
					s.cl.DidClose(uri)
					return c, fatal
				}
				ur.fail(file, herr)
				continue
			}
			byPos := map[lsp.Position]int{}
			for _, h := range hs {
				byPos[h.Range.Start] = h.Kind
			}
			for _, i := range a.idx {
				switch byPos[a.t.sites[i]] {
				case lsp.HighlightRead:
					ur.kinds[a.t][i] = UsageRead
				case lsp.HighlightWrite:
					ur.kinds[a.t][i] = UsageWrite
				}
			}
		}
		s.cl.DidClose(uri)
	}
	return false, nil
}

// emit writes the use records, leaving out a site that already is a call
// record of the same symbol.
func (ur *usageRun) emit() {
	e := ur.e
	type callAt struct {
		file      string
		line, col int
		to        string
		toLine    int
		toCol     int
	}
	calls := map[callAt]bool{}
	for f, recs := range e.records {
		for _, r := range recs {
			if r.T == TypeCall {
				calls[callAt{f, r.Line, r.Col, r.To, r.ToLine, r.ToCol}] = true
			}
		}
	}
	for _, file := range ur.order {
		for _, t := range ur.byFile[file] {
			for i, p := range t.sites {
				f := t.siteFile[i]
				if calls[callAt{f, p.Line + 1, p.Character + 1, t.file, t.line + 1, t.col + 1}] {
					continue
				}
				kind := UsageOther
				switch {
				case t.typeLike:
					kind = UsageType
				case ur.kinds[t] != nil && ur.kinds[t][i] != "":
					kind = ur.kinds[t][i]
				}
				ur.sites++
				e.records[f] = append(e.records[f], Record{
					T: TypeUse, File: f, Line: p.Line + 1, Col: p.Character + 1,
					Name: t.name, To: t.file, ToLine: t.line + 1, ToCol: t.col + 1,
					Resolution: ResExact, Reason: reasonReferences, Usage: kind,
				})
			}
		}
	}
}

// isDeclarationOf reports whether the reference at k sits on the name of an indexed
// symbol that has the target's name and kind: an implementation or an override that
// a server lists among the references of an interface method, not a use. A symbol of
// another kind there is a use (an embedded field Base refers to the type Base).
func (ur *usageRun) isDeclarationOf(k siteKey, t *usageTarget) bool {
	for _, d := range ur.decl[k] {
		if d.name == t.name && d.kind == t.kind {
			return true
		}
	}
	return false
}
