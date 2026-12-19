package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/summarizetest"
)

// onMachine makes the automatic preset see a machine with the given RAM (GiB) and CPUs.
func onMachine(t *testing.T, gib uint64, cpus int) {
	t.Helper()
	old := config.ProbeMachine
	config.ProbeMachine = func() config.Machine { return config.Machine{RAMBytes: gib << 30, CPUs: cpus} }
	t.Cleanup(func() { config.ProbeMachine = old })
}

func TestConfigShowsThePresetAndWhatItSupplied(t *testing.T) {
	setup(t, "")
	t.Setenv("CODE_INDEX_PRESET", "auto")
	onMachine(t, 8, 8)
	var got struct {
		Preset     string   `json:"_preset"`
		FromPreset []string `json:"_from_preset"`
		Summarize  struct {
			Enabled bool `json:"enabled"`
			BudgetS int  `json:"budget_s"`
		} `json:"summarize"`
	}
	if err := json.Unmarshal([]byte(mustOK(t, "config")), &got); err != nil {
		t.Fatal(err)
	}
	if got.Preset != "auto -> lite (8 GiB RAM, 8 CPUs) [env CODE_INDEX_PRESET]" || got.Summarize.Enabled || got.Summarize.BudgetS != 600 ||
		!strings.Contains(strings.Join(got.FromPreset, ","), "summarize.enabled") {
		t.Fatalf("config: %+v", got)
	}
	t.Setenv("CODE_INDEX_PRESET", "custom")
	got.FromPreset = nil
	if err := json.Unmarshal([]byte(mustOK(t, "config")), &got); err != nil || !got.Summarize.Enabled || len(got.FromPreset) != 0 {
		t.Fatalf("custom: %+v %v", got, err)
	}
}

func TestLitePresetDisablesSummarizeUntilTheConfigSaysOtherwise(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil) // no "enabled" key
	mustOK(t, "index", e.root, "--quiet")
	t.Setenv("CODE_INDEX_PRESET", "lite")
	code, _, errw := cli(t, "summarize")
	if code != 1 || !strings.Contains(errw, "disabled by the lite preset") || srv.Calls.Load() != 0 {
		t.Fatalf("lite: %d %q calls %d", code, errw, srv.Calls.Load())
	}
	// an explicit key wins over the preset
	writeSummarize(t, e, srv.URL, map[string]any{"enabled": true})
	mustOK(t, "summarize", "--limit", "1", "--quiet")
	if srv.Calls.Load() != 1 {
		t.Fatalf("calls = %d", srv.Calls.Load())
	}
}

func TestSummarizeBudgetDefaultComesFromTheConfigAndFlagWins(t *testing.T) {
	srv := summarizetest.New("sum-model")
	defer srv.Close()
	e := setupSummarize(t, srv.URL, nil)
	mustOK(t, "index", e.root, "--quiet")
	budget := regexp.MustCompile(`(?m)^budget:\s+(.*)$`)
	line := func(args ...string) string {
		m := budget.FindStringSubmatch(mustOK(t, append([]string{"summarize", "--dry-run"}, args...)...))
		if m == nil {
			t.Fatal("no budget line")
		}
		return m[1]
	}
	if got := line(); got != "10m0s per run" { // custom: the built-in default
		t.Errorf("custom = %q", got)
	}
	t.Setenv("CODE_INDEX_PRESET", "full")
	if got := line(); got != "30m0s per run" {
		t.Errorf("full = %q", got)
	}
	if got := line("--budget", "45s"); got != "45s per run" {
		t.Errorf("flag = %q", got)
	}
	if got := line("--budget", "0"); got != "none" {
		t.Errorf("--budget 0 = %q", got)
	}
	writeSummarize(t, e, srv.URL, map[string]any{"budget_s": 90})
	if got := line(); got != "1m30s per run" {
		t.Errorf("key over preset = %q", got)
	}
}

func TestDoctorAndStatusReportThePreset(t *testing.T) {
	e := setupOpts(t, "", "")
	mustOK(t, "index", e.root, "--quiet")
	t.Setenv("CODE_INDEX_PRESET", "auto")
	onMachine(t, 64, 12)
	if out := mustOK(t, "doctor", "--no-index"); !strings.Contains(out, "preset") || !strings.Contains(out, "auto -> full (64 GiB RAM, 12 CPUs)") {
		t.Errorf("doctor:\n%s", out)
	}
	var doc statusDoc
	if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range doc.Indexes[0].Checks {
		if c.Name == "preset" {
			found = true
			if c.Status != "info" || !strings.Contains(c.Detail, "auto -> full (64 GiB RAM, 12 CPUs)") {
				t.Errorf("preset check = %+v", c)
			}
		}
	}
	if !found {
		t.Errorf("no preset check: %+v", doc.Indexes[0].Checks)
	}
}

func TestRepoFilePresetIsDroppedWithANote(t *testing.T) {
	e := setup(t, "")
	t.Setenv("CODE_INDEX_PRESET", "")
	writeRepoFile(t, e.root, map[string]any{"preset": "full"})
	_, _, errw := cli(t, "config")
	if !strings.Contains(errw, "ignored preset") {
		t.Fatalf("no note:\n%s", errw)
	}
}

func TestStatusAndDoctorNameThePresetThatTurnedSummariesOff(t *testing.T) {
	e := setupOpts(t, "", "")
	mustOK(t, "index", e.root, "--quiet")
	check := func() string {
		var doc statusDoc
		if err := json.Unmarshal([]byte(mustOK(t, "status", "--json")), &doc); err != nil {
			t.Fatal(err)
		}
		for _, c := range doc.Indexes[0].Checks {
			if c.Name == "summaries" {
				return c.Status + ":" + c.Detail
			}
		}
		return "missing"
	}
	t.Setenv("CODE_INDEX_PRESET", "lite")
	if got := check(); got != "info:off (preset lite)" {
		t.Errorf("lite: %s", got)
	}
	if out := mustOK(t, "doctor", "--no-index"); !strings.Contains(out, "disabled by the lite preset") {
		t.Errorf("doctor:\n%s", out)
	}
	patchConfig(t, e, map[string]any{"summarize": map[string]any{"enabled": false}})
	if got := check(); got != "info:off (config)" {
		t.Errorf("config: %s", got)
	}
	if out := mustOK(t, "doctor", "--no-index"); !strings.Contains(out, "disabled (summarize.enabled is false)") {
		t.Errorf("doctor:\n%s", out)
	}
	patchConfig(t, e, map[string]any{"summarize": map[string]any{"enabled": true}})
	if got := check(); got != "info:on" {
		t.Errorf("on: %s", got)
	}
}
