package store

import (
	"strings"
	"unicode"
)

// BodyWords returns the sub-words of the camelCase and PascalCase identifiers in
// text, lowercase, each once, separated by spaces: "looksBinary" gives "looks
// binary", "HTTPServer" gives "http server". The body text index tokenizes
// words only (unicode61 splits at "_" and punctuation but not inside
// looksBinary), so these sub-words go in a second column of body_fts and a
// query for "binary" finds looksBinary. An identifier without a case change adds nothing.
func BodyWords(text string) string {
	seen := map[string]bool{}
	var out []string
	add := func(word string) {
		if w := strings.ToLower(word); len([]rune(w)) >= 2 && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	for _, run := range strings.FieldsFunc(text, func(r rune) bool { return !(unicode.IsLetter(r) || unicode.IsDigit(r)) }) {
		parts := splitCase(run)
		if len(parts) < 2 {
			continue
		}
		for _, p := range parts {
			add(p)
		}
	}
	return strings.Join(out, " ")
}

// splitCase cuts a letter-and-digit run at a lower-to-upper change ("looksBinary"),
// before the last capital of a capital run that is followed by lowercase
// ("HTTPServer" gives "HTTP", "Server") and around digit runs ("sha256Hex" gives
// "sha", "256", "Hex").
func splitCase(s string) []string {
	r := []rune(s)
	var parts []string
	start := 0
	class := func(c rune) int {
		switch {
		case unicode.IsUpper(c):
			return 1
		case unicode.IsDigit(c):
			return 2
		}
		return 0
	}
	for i := 1; i < len(r); i++ {
		prev, cur := class(r[i-1]), class(r[i])
		cut := false
		switch {
		case prev == 0 && cur == 1: // lowerUpper
			cut = true
		case prev == 1 && cur == 1 && i+1 < len(r) && class(r[i+1]) == 0 && unicode.IsLetter(r[i+1]): // HTTPServer: cut before S
			cut = true
		case (prev == 2) != (cur == 2): // letters <-> digits
			cut = true
		}
		if cut {
			parts = append(parts, string(r[start:i]))
			start = i
		}
	}
	return append(parts, string(r[start:]))
}
