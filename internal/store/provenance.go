package store

// Edge provenance (edges.provenance): how the destination of an edge was found.
const (
	// ProvExact: a language server's call hierarchy or references lookup, or an
	// extractor that named the callee's definition (file and position) or the
	// target file, resolved it.
	ProvExact = "exact"
	// ProvInferred: matched by name, alias, a module-name or relative-path rule, or
	// any other heuristic; also an edge whose destination is not known at all
	// (dynamic calls, unresolved alias targets).
	ProvInferred = "inferred"
	// ProvUnknown: an exec extractor's edge written before provenance existed (a language
	// server's is marked exact when the column is added). It is rewritten
	// with a real value when its language's edges are computed again.
	ProvUnknown = "unknown"
)

// ProvenanceRank orders provenance values by how much the edge can be trusted:
// exact (3) > inferred (2) > unknown (1). Unknown ranks lowest: nothing is
// known about how such an edge was found, while an inferred edge is known to
// rest on a heuristic. Any other value ranks 0.
func ProvenanceRank(p string) int {
	switch p {
	case ProvExact:
		return 3
	case ProvInferred:
		return 2
	case ProvUnknown:
		return 1
	}
	return 0
}
