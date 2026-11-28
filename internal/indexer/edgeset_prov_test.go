package indexer

import (
	"testing"

	"github.com/wamra/code-index/internal/store"
)

// Provenance merges like the other fields: exact wins over inferred, in every add order.
func TestEdgeSetMergesProvenance(t *testing.T) {
	site := func(dst int64, prov string, lsp, hasTo bool) edgeRow {
		return edgeRow{src: 1, dst: dst, kind: EdgeCalls, file: 1, line: 5, col: 2, lsp: lsp, ast: !lsp, hasTo: hasTo, conf: ConfExact, prov: prov}
	}
	for _, c := range []struct {
		name string
		in   []edgeRow
		want []string // provenance of the rows left, sorted by key
	}{
		{"lsp exact + name-only inferred", []edgeRow{site(10, store.ProvExact, true, false), site(10, store.ProvInferred, false, false)}, []string{"exact"}},
		{"two inferred", []edgeRow{site(10, store.ProvInferred, true, false), site(10, store.ProvInferred, false, false)}, []string{"inferred"}},
		{"to-record inferred (candidate) + lsp exact keeps the evidence", []edgeRow{site(10, store.ProvExact, true, false), site(10, store.ProvInferred, false, true)}, []string{"exact"}},
		{"to-record exact + lsp inferred", []edgeRow{site(10, store.ProvInferred, true, false), site(10, store.ProvExact, false, true)}, []string{"exact"}},
		{"different destinations stay apart", []edgeRow{site(10, store.ProvExact, true, false), site(11, store.ProvInferred, false, false)}, []string{"exact", "inferred"}},
		{"unset counts as inferred", []edgeRow{site(10, "", false, false), site(10, "", true, false)}, []string{"inferred"}},
	} {
		for _, p := range permutations(len(c.in)) {
			var s edgeSet
			for _, i := range p {
				s.add(c.in[i])
			}
			var got []string
			for _, e := range s.sorted() {
				got = append(got, e.provenance())
			}
			if len(got) != len(c.want) {
				t.Errorf("%s %v: rows %q, want %q", c.name, p, got, c.want)
				continue
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Errorf("%s %v: rows %q, want %q", c.name, p, got, c.want)
					break
				}
			}
		}
	}
}
