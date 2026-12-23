// Package summarycache_test runs testdata/features against a real code-index
// binary (built with the bddhooks tag), real processes and a stub summarizer.
// Every scenario has its own home, config, cache and folders; nothing of the
// user's is read or written and no model is called.
//
// CODE_INDEX_BDD_SLOW=1 also runs the @slow scenarios, CODE_INDEX_BDD_TAGS
// narrows the run (godog tag expression).
package summarycache_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

var killedAt = regexp.MustCompile(`is killed at "([\w-]+)"`)

var (
	binary string

	skipMu sync.Mutex
	skips  = map[string][]string{} // reason -> scenarios
)

func TestFeatures(t *testing.T) {
	if testing.Short() {
		t.Skip("-short")
	}
	dir := t.TempDir()
	binary = filepath.Join(dir, "code-index-bdd")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if out, err := exec.Command("go", "build", "-tags", "bddhooks", "-o", binary, "../../cmd/code-index").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	total := 0
	suite := godog.TestSuite{
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			w := &world{}
			sc.Before(func(ctx context.Context, s *godog.Scenario) (context.Context, error) {
				skipMu.Lock()
				total++
				skipMu.Unlock()
				w.name = s.Name
				for _, st := range s.Steps {
					if m := killedAt.FindStringSubmatch(st.Text); m != nil {
						w.death = m[1]
					}
				}
				for _, tag := range s.Tags {
					switch tag.Name {
					case "@manual":
						w.skip = "@manual: cannot be automated here"
					case "@slow":
						if os.Getenv("CODE_INDEX_BDD_SLOW") == "" {
							w.skip = "@slow: set CODE_INDEX_BDD_SLOW=1"
						}
					}
				}
				return ctx, nil
			})
			sc.After(func(ctx context.Context, s *godog.Scenario, err error) (context.Context, error) {
				w.cleanup()
				if w.skip != "" {
					skipMu.Lock()
					skips[w.skip] = append(skips[w.skip], s.Name)
					skipMu.Unlock()
				}
				return ctx, nil
			})
			w.register(sc)
		},
		Options: &godog.Options{
			Format:      "progress",
			Paths:       []string{"testdata/features"},
			Tags:        os.Getenv("CODE_INDEX_BDD_TAGS"),
			TestingT:    t,
			Strict:      true,
			Concurrency: min(8, runtime.NumCPU()),
		},
	}
	if code := suite.Run(); code != 0 {
		t.Errorf("godog exit %d", code)
	}
	var reasons []string
	skipped := 0
	for r, l := range skips {
		reasons = append(reasons, fmt.Sprintf("  %3d  %s", len(l), r))
		skipped += len(l)
	}
	sort.Strings(reasons)
	t.Logf("scenarios: %d, skipped: %d\n%s", total, skipped, strings.Join(reasons, "\n"))
}
