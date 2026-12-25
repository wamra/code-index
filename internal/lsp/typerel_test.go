package lsp

import (
	"encoding/json"
	"testing"
)

func TestParseLocationsAcceptsEveryShape(t *testing.T) {
	loc := `{"uri":"file:///a.go","range":{"start":{"line":1,"character":2},"end":{"line":1,"character":5}}}`
	link := `{"targetUri":"file:///b.go","targetRange":{"start":{"line":0,"character":0},"end":{"line":9,"character":0}},"targetSelectionRange":{"start":{"line":3,"character":4},"end":{"line":3,"character":8}}}`
	for name, tc := range map[string]struct {
		raw  string
		want []Location
	}{
		"null":         {`null`, nil},
		"empty":        {``, nil},
		"one location": {loc, []Location{{URI: "file:///a.go", Range: Range{Position{1, 2}, Position{1, 5}}}}},
		"locations":    {`[` + loc + `,` + loc + `]`, []Location{{URI: "file:///a.go", Range: Range{Position{1, 2}, Position{1, 5}}}, {URI: "file:///a.go", Range: Range{Position{1, 2}, Position{1, 5}}}}},
		"link":         {`[` + link + `]`, []Location{{URI: "file:///b.go", Range: Range{Position{3, 4}, Position{3, 8}}}}},
		"empty list":   {`[]`, []Location{}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseLocations(json.RawMessage(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("item %d: got %+v want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}
