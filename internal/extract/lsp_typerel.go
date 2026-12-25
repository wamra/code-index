package extract

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/wamra/code-index/internal/lsp"
)

// Reasons of the type-relation records an lsp session writes.
const (
	reasonImplementation = "implementation"
	reasonTypeHierarchy  = "type-hierarchy"
)

// typeKinds can have supertypes; interface kinds are asked for their
// implementations.
var typeKinds = map[string]bool{"class": true, "struct": true, "interface": true}

// memberKinds are the members of an interface that implementations override.
var memberKinds = map[string]bool{"method": true, "function": true}

// typeTarget is a type of a file, from the known records, with the position of
// its name; members are its method children (interfaces only).
type typeTarget struct {
	target
	kind    string
	members []target
}

// typeTargets groups the types of known by file, in known's order. A record's
// Parent is the ordinal among the records of its own file.
func typeTargets(known []Record) (order []string, byFile map[string][]typeTarget) {
	byFile = map[string][]typeTarget{}
	var fileRecs []Record
	flush := func() {
		if len(fileRecs) == 0 {
			return
		}
		file := fileRecs[0].File
		idx := map[int]int{} // ordinal of an interface -> index in byFile[file]
		for i, r := range fileRecs {
			if !r.IsSymbol() || r.Name == "" {
				continue
			}
			line, col := r.SelLine, r.SelCol
			if line == 0 {
				line, col = r.Line, r.Col
			}
			t := target{name: r.Name, file: file, line: line - 1, col: max(col-1, 0)}
			switch {
			case typeKinds[r.Kind]:
				if _, ok := byFile[file]; !ok {
					order = append(order, file)
				}
				byFile[file] = append(byFile[file], typeTarget{target: t, kind: r.Kind})
				idx[i] = len(byFile[file]) - 1
			case memberKinds[r.Kind] && r.Parent != nil:
				if j, ok := idx[*r.Parent]; ok && byFile[file][j].kind == "interface" {
					byFile[file][j].members = append(byFile[file][j].members, t)
				}
			}
		}
		fileRecs = fileRecs[:0]
	}
	for _, r := range known {
		if len(fileRecs) > 0 && fileRecs[0].File != r.File {
			flush()
		}
		fileRecs = append(fileRecs, r)
	}
	flush()
	return order, byFile
}

// relKey identifies a type-relation record by its two ends.
type relKey struct {
	file          string
	line, col     int
	to            string
	toLine, toCol int
}

// relRun is the state of the type-relation phase of one Edges call.
type relRun struct {
	e         *edgeRun
	seen      map[string]map[relKey]bool // record type -> pairs written
	reqs      int
	failed    int
	first     error
	firstFile string
	records   int
	order     []string
	byFile    map[string][]typeTarget
}

// typeRelations is the second part of phase 2. Where the server advertises
// implementationProvider it asks for the implementations of every interface and
// of each interface method (an implements record: the implementing type or
// method is the source); where it advertises typeHierarchyProvider it asks for
// the supertypes of every class, struct and interface (an extends record). A
// server with implementation but no type hierarchy is asked for the
// implementations of its classes too, which are their subclasses (extends,
// reason implementation). A pair already written as implements is not written
// again as extends. Locations in files that were not requested are dropped.
// Requests the server did not advertise are never sent.
func (e *edgeRun) typeRelations(ctx context.Context, known []Record) error {
	s := e.s
	impl, hier := s.caps.Implementation, s.caps.TypeHierarchy
	if !impl && !hier {
		return nil
	}
	rr := &relRun{e: e, seen: map[string]map[relKey]bool{TypeImplements: {}, TypeExtends: {}}}
	rr.order, rr.byFile = typeTargets(known)
	// Implements records first, so a pair found both ways stays an implements record.
	if impl {
		err := rr.eachFile(ctx, func(uri string, t typeTarget) error {
			if t.kind != "interface" {
				return nil
			}
			if err := rr.implementations(ctx, uri, t.target, TypeImplements); err != nil {
				return err
			}
			for _, m := range t.members {
				if err := rr.implementations(ctx, uri, m, TypeImplements); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if hier || impl {
		err := rr.eachFile(ctx, func(uri string, t typeTarget) error {
			switch {
			case hier:
				return rr.supertypes(ctx, uri, t)
			case t.kind == "class":
				return rr.implementations(ctx, uri, t.target, TypeExtends)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	s.logf("  %s: %d type-relation request(s), %d record(s)", s.ex.lang, rr.reqs, rr.records)
	if rr.failed > 0 {
		s.logf("  %s: %d of %d type-relation request(s) failed (first: %v)", s.ex.lang, rr.failed, rr.reqs, rr.first)
		if f, ok := e.requested(rr.firstFile); ok {
			e.records[f] = append(e.records[f], Record{
				T: TypeError, File: f,
				Message: fmt.Sprintf("%d of %d type-relation request(s) failed (first: %v)", rr.failed, rr.reqs, rr.first),
			})
		}
	}
	return nil
}

// eachFile opens every file that has types and calls fn for each type. A
// failing request is counted and skipped; a dead server or a cancelled context
// ends the walk.
func (rr *relRun) eachFile(ctx context.Context, fn func(uri string, t typeTarget) error) error {
	s := rr.e.s
	for _, file := range rr.order {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		uri := lsp.PathToURI(file)
		if err := s.cl.DidOpen(uri, s.ex.languageID(file), 1, normalizeText(data)); err != nil {
			return fmt.Errorf("didOpen %s: %w", file, err)
		}
		for _, t := range rr.byFile[file] {
			if err := ctx.Err(); err != nil {
				s.cl.DidClose(uri)
				return err
			}
			if err := fn(uri, t); err != nil {
				if errors.Is(err, lsp.ErrClosed) || ctx.Err() != nil {
					s.cl.DidClose(uri)
					if ctx.Err() != nil {
						return ctx.Err()
					}
					return err
				}
				rr.failed++
				if rr.first == nil {
					rr.first, rr.firstFile = err, file
				}
			}
		}
		s.cl.DidClose(uri)
	}
	return nil
}

// implementations asks for the implementations of t: each location is the name
// of a type or method that implements it, the source of a record of type typ.
func (rr *relRun) implementations(ctx context.Context, uri string, t target, typ string) error {
	rr.reqs++
	locs, err := rr.e.s.cl.Implementation(ctx, uri, lsp.Position{Line: t.line, Character: t.col})
	if err != nil {
		return err
	}
	for _, l := range locs {
		if file, ok := rr.e.requestedURI(l.URI); ok {
			rr.add(typ, file, l.Range.Start, t, reasonImplementation)
		}
	}
	return nil
}

// supertypes asks for the supertypes of t: each one is the destination of an
// extends record whose source is t.
func (rr *relRun) supertypes(ctx context.Context, uri string, t typeTarget) error {
	rr.reqs++
	items, err := rr.e.s.cl.PrepareTypeHierarchy(ctx, uri, lsp.Position{Line: t.line, Character: t.col})
	if err != nil {
		return err
	}
	for _, it := range items {
		sups, err := rr.e.s.cl.Supertypes(ctx, it)
		if err != nil {
			return err
		}
		for _, sp := range sups {
			if f, ok := rr.e.requestedURI(sp.URI); ok {
				dst := target{name: sp.Name, file: f, line: sp.SelectionRange.Start.Line, col: sp.SelectionRange.Start.Character}
				rr.add(TypeExtends, t.file, lsp.Position{Line: t.line, Character: t.col}, dst, reasonTypeHierarchy)
			}
		}
	}
	return nil
}

// add writes one record: the thing named at (file, p) relates to dst. An
// extends record is not written for a pair that is an implements record.
func (rr *relRun) add(typ, file string, p lsp.Position, dst target, reason string) {
	k := relKey{file: file, line: p.Line, col: p.Character, to: dst.file, toLine: dst.line, toCol: dst.col}
	if file == dst.file && p.Line == dst.line && p.Character == dst.col {
		return // a server answers an interface method with itself
	}
	if rr.seen[typ][k] || (typ == TypeExtends && rr.seen[TypeImplements][k]) {
		return
	}
	rr.seen[typ][k] = true
	rr.records++
	rr.e.records[file] = append(rr.e.records[file], Record{
		T: typ, File: file, Line: p.Line + 1, Col: p.Character + 1, Target: dst.name,
		To: dst.file, ToLine: dst.line + 1, ToCol: dst.col + 1,
		Resolution: ResExact, Reason: reason,
	})
}
