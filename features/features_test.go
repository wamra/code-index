// Package features_test checks that the behaviour scenarios under features/
// and the Go tests that execute them stay in step: every scenario has one id,
// every id has a Go subtest or a TypeScript test, and no Go test names an id that no scenario has.
package features_test

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

type scenario struct {
	id    string
	title string
	file  string
	line  int
	gap   bool
}

var idRe = regexp.MustCompile(`S-[a-z]+-[0-9]{2}`)

// parse reads one feature file: a tags line belongs to the Scenario or
// Scenario Outline that follows it.
func parse(t *testing.T, path string) (out []scenario, untagged []string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var tags []string
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "@"):
			tags = append(tags, strings.Fields(line)...)
		case strings.HasPrefix(line, "Scenario Outline:"), strings.HasPrefix(line, "Scenario:"):
			title := strings.TrimSpace(line[strings.Index(line, ":")+1:])
			s := scenario{title: title, file: filepath.Base(path), line: n}
			for _, tag := range tags {
				switch {
				case tag == "@gap":
					s.gap = true
				case strings.HasPrefix(tag, "@S-") && idRe.MatchString(tag):
					s.id = tag[1:]
				}
			}
			if s.id == "" {
				untagged = append(untagged, s.file+":"+title)
			} else {
				out = append(out, s)
			}
			tags = nil
		case line == "" || strings.HasPrefix(line, "#"):
		default:
			tags = nil
		}
	}
	return out, untagged
}

// testIDs returns every scenario id named in a *_test.go or *.test.ts file of the
// repository (this file excluded), with the files that name it.
func testIDs(t *testing.T, root string) map[string][]string {
	t.Helper()
	ids := map[string][]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "testdata" || d.Name() == "features" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !(strings.HasSuffix(p, "_test.go") || strings.HasSuffix(p, ".test.ts")) {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		seen := map[string]bool{}
		for _, id := range idRe.FindAllString(string(b), -1) {
			if !seen[id] {
				seen[id] = true
				ids[id] = append(ids[id], rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestScenariosAreBoundToTests(t *testing.T) {
	files, err := filepath.Glob("*.feature")
	if err != nil || len(files) == 0 {
		t.Fatalf("no feature files: %v", err)
	}
	sort.Strings(files)
	byID := map[string]scenario{}
	var all, gaps []scenario
	for _, f := range files {
		scs, untagged := parse(t, f)
		for _, u := range untagged {
			t.Errorf("a scenario has no @S-<area>-<nn> tag: %s", u)
		}
		for _, s := range scs {
			if prev, dup := byID[s.id]; dup {
				t.Errorf("%s is used twice: %s:%d and %s:%d", s.id, prev.file, prev.line, s.file, s.line)
			}
			byID[s.id] = s
			all = append(all, s)
			if s.gap {
				gaps = append(gaps, s)
			}
		}
	}
	bound := testIDs(t, "..")
	for _, s := range all {
		if len(bound[s.id]) == 0 {
			t.Errorf("%s (%s:%d) has no test: no *_test.go or *.test.ts file names it", s.id, s.file, s.line)
		}
	}
	var stray []string
	for id := range bound {
		if _, ok := byID[id]; !ok {
			stray = append(stray, id+" in "+strings.Join(bound[id], ", "))
		}
	}
	sort.Strings(stray)
	for _, s := range stray {
		t.Errorf("a test names %s, which no feature file has", s)
	}
	t.Logf("%d scenarios in %d feature files, %d marked @gap (behaviour not built yet):", len(all), len(files), len(gaps))
	for _, s := range gaps {
		t.Logf("  @gap %s  %s", s.id, s.title)
	}
}
