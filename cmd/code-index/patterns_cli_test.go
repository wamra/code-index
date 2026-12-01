package main

import (
	"strings"
	"testing"
)

func setIndex(t *testing.T, e env, index map[string]any) {
	t.Helper()
	index["auto_debounce_ms"] = 1
	patchConfig(t, e, map[string]any{"index": index})
}

// The automatic run (index --hook, what the plugin starts) honors index.include
// and index.ignore, regular expressions included: it drops the files that no
// longer match and indexes the ones that newly do.
func TestHookRespectsIncludeAndRegexIgnoreAndPrunes(t *testing.T) {
	e := hookEnv(t, nil)
	for _, n := range []string{"Get-Widget", "Invoke-Helper", "Broken-Thing"} {
		if !isIndexed(t, n) {
			t.Fatalf("%s missing from the first index", n)
		}
	}
	hook := func() string {
		t.Helper()
		code, out, errw, _ := reexec(t, "", "index", "--hook", "--status")
		if code != 0 {
			t.Fatalf("hook: %d %q %q", code, out, errw)
		}
		return out
	}

	// a glob include: only Widgets/ stays
	setIndex(t, e, map[string]any{"include": []string{"Widgets/**"}})
	if out := hook(); !strings.Contains(out, "3 deleted") {
		t.Errorf("include glob: %q", out)
	}
	if !isIndexed(t, "Get-Widget") || isIndexed(t, "Invoke-Helper") || isIndexed(t, "Broken-Thing") {
		t.Error("after include Widgets/**: wrong set of symbols")
	}
	// a regex include
	setIndex(t, e, map[string]any{"include": []string{`re:^(lib|main)\.ps1$`}})
	if out := hook(); !strings.Contains(out, "2 deleted") {
		t.Errorf("include regex: %q", out)
	}
	if isIndexed(t, "Get-Widget") || !isIndexed(t, "Invoke-Helper") {
		t.Error("after include re:^(lib|main)...: wrong set of symbols")
	}
	// no include again, a regex ignore of a directory and of a file
	setIndex(t, e, map[string]any{"ignore": []string{`re:^Widgets$`, `re:^bad\.`}})
	hook()
	if isIndexed(t, "Get-Widget") || isIndexed(t, "Broken-Thing") || !isIndexed(t, "Invoke-Helper") {
		t.Error("after the regex ignores: wrong set of symbols")
	}
	// back to the defaults: everything is indexed again
	setIndex(t, e, map[string]any{})
	hook()
	if !isIndexed(t, "Get-Widget") || !isIndexed(t, "Broken-Thing") {
		t.Error("after clearing the patterns the files were not indexed again")
	}
	// a manual run prunes the same way
	setIndex(t, e, map[string]any{"include": []string{"lib.ps1"}})
	if out := mustOK(t, "index", e.root, "--quiet"); !strings.Contains(out, "deleted 4") {
		t.Errorf("manual index: %s", out)
	}
}

func TestInvalidPatternIsAConfigErrorEverywhere(t *testing.T) {
	e := hookEnv(t, nil)
	setIndex(t, e, map[string]any{"include": []string{"lib.ps1", "re:("}})
	want := `index.include: invalid pattern "re:("`
	if code, _, errw := cli(t, "index", e.root); code == 0 || !strings.Contains(errw, want) {
		t.Errorf("index: %d %q", code, errw)
	}
	if code, _, errw, _ := reexec(t, "", "index", "--hook"); code == 0 || !strings.Contains(errw, want) {
		t.Errorf("index --hook: %d %q", code, errw)
	}
	if code, out, _ := cli(t, "doctor", "--no-index"); code == 0 || !strings.Contains(out, want) {
		t.Errorf("doctor: %d %q", code, out)
	}
	setIndex(t, e, map[string]any{"ignore": []string{"!re:[a-"}})
	if code, _, errw := cli(t, "search", "x"); code == 0 || !strings.Contains(errw, `index.ignore: invalid pattern "!re:[a-"`) {
		t.Errorf("search: %d %q", code, errw)
	}
}

func TestStatusAndDoctorReportPatternCounts(t *testing.T) {
	e := hookEnv(t, nil)
	if out := mustOK(t, "stats", "--brief"); !strings.Contains(out, "patterns:   index.include: none (every file of a configured language); index.ignore: 8 pattern(s), 0 regex") {
		t.Errorf("status:\n%s", out)
	}
	setIndex(t, e, map[string]any{"include": []string{"Widgets/**", `re:\.ps1$`}, "ignore": []string{`re:^bad\.`, "node_modules", "!keep"}})
	if out := mustOK(t, "stats", "--brief"); !strings.Contains(out, "index.include: 2 pattern(s), 1 regex; index.ignore: 3 pattern(s), 1 regex") {
		t.Errorf("status:\n%s", out)
	}
	for _, args := range [][]string{{"doctor", "--no-index"}, {"doctor"}} {
		_, out, _ := cli(t, args...)
		if !strings.Contains(out, "patterns") || !strings.Contains(out, "index.include: 2 pattern(s), 1 regex; index.ignore: 3 pattern(s), 1 regex") {
			t.Errorf("%v:\n%s", args, out)
		}
	}
}

func TestSearchPathGlobAndRegexFromTheCLI(t *testing.T) {
	hookEnv(t, nil)
	for _, c := range []struct {
		path        string
		want, avoid string
	}{
		{"Widgets/", "Get-Widget", "Invoke-Helper"},
		{"*.psm1", "Get-Widget", "Invoke-Helper"},
		{"Widgets/*.psm1", "Get-Widget", "Invoke-Helper"},
		{"lib.*", "Invoke-Helper", "Get-Widget"},
		{`re:^Widgets/.*\.psm1$`, "Get-Widget", "Invoke-Helper"},
		{`re:lib\.ps1$`, "Invoke-Helper", "Get-Widget"},
	} {
		out := mustOK(t, "search", "--mode", "fts", "--kind", "function", "--k", "20", "--path", c.path, "function")
		if !strings.Contains(out, c.want) || strings.Contains(out, c.avoid) {
			t.Errorf("--path %q:\n%s", c.path, out)
		}
	}
	if code, _, errw := cli(t, "search", "--path", "re:(", "x"); code == 0 || !strings.Contains(errw, "--path") {
		t.Errorf("invalid --path: %d %q", code, errw)
	}
}

func TestFullStatsReportsPatternCounts(t *testing.T) {
	hookEnv(t, nil)
	if out := mustOK(t, "stats"); !strings.Contains(out, "patterns:    index.include: none (every file of a configured language); index.ignore: 8 pattern(s), 0 regex") {
		t.Errorf("stats:\n%s", out)
	}
}
