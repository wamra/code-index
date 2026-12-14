package store

import (
	"context"
	"os"
	"testing"

	"github.com/wamra/code-index/internal/matrixtest"
)

// openOutcome is what an open of an index file in some state must do.
type openOutcome struct {
	opens  bool   // the open succeeds
	marker string // meta[markerKey] the opened store reads
	// untouched: the directory holds the same entries with the same bytes
	// afterwards (a missing directory is still missing).
	untouched bool
}

// expectedOpen is the oracle of the open-mode matrix, from the doc comments of
// Open and OpenReadOnly: a read-only open never creates the file or its
// directory, never applies the schema or a migration, and refuses a missing
// file, a file that is not an index and a schema that lacks something search
// reads; a read-write open creates what is missing and migrates an old index,
// keeping its rows.
func expectedOpen(mode, state string) openOutcome {
	if mode == "read-only" {
		return openOutcome{opens: state == statePopulated, marker: markerValue, untouched: true}
	}
	switch state {
	case stateForeign:
		return openOutcome{opens: false, untouched: true}
	case statePopulated, stateOld:
		return openOutcome{opens: true, marker: markerValue}
	}
	return openOutcome{opens: true}
}

func TestOpenModeMatrix(t *testing.T) {
	// Full: 12 combinations, and the mode and the state interact (the same state
	// is repaired by one mode and refused by the other).
	m := matrixtest.Matrix{
		Name: "open mode by index state",
		Dims: []matrixtest.Dim{
			{Name: "mode", Levels: []string{"read-write", "read-only"}},
			{Name: "index", Levels: []string{stateAbsent, stateEmpty, statePopulated, statePartial, stateOld, stateForeign}},
		},
		Strategy: matrixtest.Full,
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		mode, state := c.Get("mode"), c.Get("index")
		want := expectedOpen(mode, state)
		dir, path := givenIndexFile(t, state)
		givenShortReadOnlyRetry(t)
		var before map[string][]byte
		if state != stateAbsent {
			before = dirSnapshot(t, dir)
		}

		var st *Store
		var err error
		if mode == "read-only" {
			st, err = OpenReadOnly(path)
		} else {
			st, err = Open(path)
		}
		if (err == nil) != want.opens {
			if st != nil {
				st.Close()
			}
			t.Fatalf("open: err = %v, want success = %v", err, want.opens)
		}
		if st != nil {
			if v, merr := st.Meta(context.Background(), markerKey); merr != nil || v != want.marker {
				t.Errorf("meta %s = %q, %v; want %q", markerKey, v, merr, want.marker)
			}
			werr := st.SetMeta(context.Background(), "written", "yes")
			if mode == "read-only" && werr == nil {
				t.Error("a write through a read-only store succeeded")
			}
			if mode == "read-write" && werr != nil {
				t.Errorf("a write through a read-write store failed: %v", werr)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
		}

		if want.untouched {
			if state == stateAbsent {
				if _, err := os.Stat(dir); err == nil {
					t.Error("the directory of a missing index was created")
				}
				return
			}
			sameSnapshot(t, before, dirSnapshot(t, dir))
			return
		}
		// a read-write open leaves a complete, current index behind
		thenIsCurrentIndex(t, path, markerKey, want.marker)
	})
}
