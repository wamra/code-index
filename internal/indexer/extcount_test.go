package indexer

import (
	"reflect"
	"testing"
)

func TestExtensionCountsFollowsIndexRules(t *testing.T) {
	root := tree(t, map[string]string{
		"a.swift": "x", "b/c.SWIFT": "x", "d.go": "x", "README": "x",
		".gitignore": "ignored/\n", "ignored/e.swift": "x", "vendor/f.swift": "x",
		".git/g.swift": "x", ".aws/h.swift": "x",
	})
	got, partial, err := ExtensionCounts(root, cfgFor([]string{"vendor/"}, 1<<20), 0)
	if err != nil || partial {
		t.Fatal(err, partial)
	}
	delete(got, ".gitignore")
	if want := map[string]int{".swift": 2, ".go": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("counts = %v, want %v", got, want)
	}
	if _, partial, _ := ExtensionCounts(root, cfgFor(nil, 1<<20), 1); !partial {
		t.Error("a budget of 1 must report a partial scan")
	}
}
