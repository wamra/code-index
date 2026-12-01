// Package ignore implements .gitignore-style pattern matching, used for
// .gitignore files and the index.ignore config globs.
package ignore

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// RegexPrefix starts a pattern that is a Go (RE2) regular expression instead
// of a gitignore-style glob. Regular expressions are read only in the config
// pattern lists (ParseList, CompilePath); .gitignore files stay pure globs.
const RegexPrefix = "re:"

type rule struct {
	re      *regexp.Regexp
	negate  bool
	dirOnly bool
	regex   bool // a "re:" pattern: tested unanchored against the whole path
}

// Matcher holds the rules of one ignore file whose directory is Base
// (slash-separated, relative to the workspace root; "" for the root).
type Matcher struct {
	Base  string
	rules []rule
}

// Parse compiles the lines of an ignore file located in directory base.
func Parse(base string, data []byte) *Matcher {
	m := &Matcher{Base: strings.Trim(base, "/")}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if r, ok := parseLine(line); ok {
			m.rules = append(m.rules, r)
		}
	}
	return m
}

func parseLine(line string) (rule, bool) {
	r, ok, _ := parseLineErr(line, false)
	return r, ok
}

// parseLineErr reads one pattern. With regexes on, "re:..." and "!re:..." are
// regular expressions (read before any trailing-space or slash handling, which
// would change them). An uncompilable pattern is an error, and .gitignore
// parsing (parseLine) drops it as it always did.
func parseLineErr(line string, regexes bool) (rule, bool, error) {
	if regexes {
		neg := strings.HasPrefix(line, "!")
		if body := strings.TrimPrefix(line, "!"); strings.HasPrefix(body, RegexPrefix) {
			src := body[len(RegexPrefix):]
			if src == "" {
				return rule{}, false, errors.New("empty regular expression")
			}
			re, err := regexp.Compile(src)
			if err != nil {
				return rule{}, false, err
			}
			return rule{re: re, negate: neg, regex: true}, true, nil
		}
	}
	// Trailing spaces are ignored unless escaped with a backslash.
	for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, `\ `) {
		line = line[:len(line)-1]
	}
	if line == "" || strings.HasPrefix(line, "#") {
		return rule{}, false, nil
	}
	var r rule
	if strings.HasPrefix(line, "!") {
		r.negate = true
		line = line[1:]
	} else if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
		line = line[1:]
	}
	if strings.HasSuffix(line, "/") {
		r.dirOnly = true
		line = strings.TrimRight(line, "/")
	}
	if line == "" {
		return rule{}, false, nil
	}
	re, err := compileGlob(line)
	if err != nil {
		return rule{}, false, err
	}
	r.re = re
	return r, true, nil
}

// compileGlob compiles a gitignore-style glob (no "!", "#" or trailing-slash
// handling): without a slash it matches the base name at any depth, with one
// it is anchored at the root, "**" crosses directories.
func compileGlob(g string) (*regexp.Regexp, error) {
	anchored := strings.Contains(g, "/")
	g = strings.TrimPrefix(g, "/")
	expr := "^"
	if !anchored {
		expr += "(?:.*/)?"
	}
	expr += globToRegexp(g) + "$"
	return regexp.Compile(expr)
}

// ParseList compiles a config pattern list (index.ignore, index.include): each
// entry is a glob, or a regular expression when it starts with "re:"; a leading
// "!" negates either. Patterns are matched against slash-separated paths, and a
// backslash is an escape, never a separator. An invalid pattern is an error.
func ParseList(patterns []string) (*Matcher, error) {
	m := &Matcher{}
	for _, p := range patterns {
		for _, line := range strings.Split(p, "\n") {
			line = strings.TrimRight(line, "\r")
			r, ok, err := parseLineErr(line, true)
			if err != nil {
				return nil, fmt.Errorf("invalid pattern %q: %w", p, err)
			}
			if ok {
				m.rules = append(m.rules, r)
			}
		}
	}
	return m, nil
}

// HasMeta reports whether s holds a glob metacharacter (* ? [).
func HasMeta(s string) bool { return strings.ContainsAny(s, "*?[") }

// CompilePath compiles a search path filter. It is only for text that is a glob
// (HasMeta) or starts with "re:"; the result tests a slash-separated path: a
// regular expression unanchored, a glob like an anchored or any-depth ignore
// pattern (no "!", "#" or trailing-slash meaning).
func CompilePath(p string) (func(string) bool, error) {
	var re *regexp.Regexp
	var err error
	if strings.HasPrefix(p, RegexPrefix) {
		if p == RegexPrefix {
			return nil, errors.New("empty regular expression")
		}
		re, err = regexp.Compile(p[len(RegexPrefix):])
	} else {
		re, err = compileGlob(p)
	}
	if err != nil {
		return nil, fmt.Errorf("invalid pattern %q: %w", p, err)
	}
	return re.MatchString, nil
}

// IsRegex reports whether a config pattern (a leading "!" allowed) is a regular expression.
func IsRegex(p string) bool { return strings.HasPrefix(strings.TrimPrefix(p, "!"), RegexPrefix) }

func globToRegexp(g string) string {
	var b strings.Builder
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch c {
		case '*':
			if i+1 < len(g) && g[i+1] == '*' {
				// "**/" matches zero or more directories, a trailing "/**"
				// matches everything inside.
				switch {
				case strings.HasPrefix(g[i:], "**/"):
					b.WriteString("(?:.*/)?")
					i += 2
				case i+2 == len(g):
					b.WriteString(".*")
					i++
				default:
					b.WriteString("[^/]*")
					i++
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			j := strings.IndexByte(g[i+1:], ']')
			if j < 0 {
				b.WriteString(`\[`)
				continue
			}
			class := g[i+1 : i+1+j]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += j + 1
		case '\\':
			if i+1 < len(g) {
				i++
				b.WriteString(regexp.QuoteMeta(string(g[i])))
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}

// Result of matching one path against a Matcher.
type Result int

const (
	None Result = iota
	Ignored
	Included // a negation rule matched
)

// Match evaluates rel (slash-separated, relative to the workspace root) and
// returns the verdict of the last rule that matches, or None.
func (m *Matcher) Match(rel string, isDir bool) Result {
	if m.Base != "" {
		if !strings.HasPrefix(rel, m.Base+"/") {
			return None
		}
		rel = rel[len(m.Base)+1:]
	}
	res := None
	for _, r := range m.rules {
		if r.dirOnly && !isDir {
			continue
		}
		if r.re.MatchString(rel) {
			if r.negate {
				res = Included
			} else {
				res = Ignored
			}
		}
	}
	return res
}

// MatchPath reads the rules as an include list: it reports whether the file
// rel (slash-separated, relative to the root) is selected, the last matching
// rule deciding ("!" takes it back out). A glob rule selects a file when it
// matches the path or one of its directories ("src", "src/" and "src/**" all
// select src/a.go); a regular expression is tested against the file path only.
func (m *Matcher) MatchPath(rel string) bool {
	var dirs []string
	for i := 0; i < len(rel); i++ {
		if rel[i] == '/' {
			dirs = append(dirs, rel[:i])
		}
	}
	sel := false
	for _, r := range m.rules {
		hit := !r.dirOnly && r.re.MatchString(rel)
		if !hit && !r.regex {
			for _, d := range dirs {
				if r.re.MatchString(d) {
					hit = true
					break
				}
			}
		}
		if hit {
			sel = !r.negate
		}
	}
	return sel
}

// Len is the number of compiled rules.
func (m *Matcher) Len() int { return len(m.rules) }

// Set is an ordered list of matchers: outer directories first. Later (deeper)
// matchers override earlier ones, as git does.
type Set struct{ ms []*Matcher }

// Add appends m (call with shallower directories first).
func (s *Set) Add(m *Matcher) { s.ms = append(s.ms, m) }

// Clone returns a copy that can be extended independently.
func (s *Set) Clone() *Set { return &Set{ms: append([]*Matcher(nil), s.ms...)} }

// Ignored reports whether rel is ignored by the set.
func (s *Set) Ignored(rel string, isDir bool) bool {
	ign := false
	for _, m := range s.ms {
		switch m.Match(rel, isDir) {
		case Ignored:
			ign = true
		case Included:
			ign = false
		}
	}
	return ign
}
