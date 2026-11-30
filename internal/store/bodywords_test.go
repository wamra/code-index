package store

import "testing"

func TestBodyWords(t *testing.T) {
	for in, want := range map[string]string{
		"looksBinary":                    "looks binary",
		"HTTPServer and parseURL":        "http server parse url",
		"sha256Hex":                      "sha 256 hex",
		"snake_case plain words only":    "",
		"MaxItemsPerDay, maxItemsPerDay": "max items per day",
		"x := TooLarge // see TooLarge":  "too large",
		"ErrDailyCap":                    "err daily cap",
		"":                               "",
		"a1B2":                           "",
	} {
		if got := BodyWords(in); got != want {
			t.Errorf("BodyWords(%q) = %q, want %q", in, got, want)
		}
	}
}
