package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// withPreset makes the automatic choice apply (DefaultPreset auto) on the machine m
// for the duration of the test.
func withPreset(t *testing.T, m Machine) {
	t.Helper()
	oldDef, oldProbe := DefaultPreset, ProbeMachine
	DefaultPreset, ProbeMachine = PresetAuto, func() Machine { return m }
	t.Cleanup(func() { DefaultPreset, ProbeMachine = oldDef, oldProbe })
}

const gb = uint64(1) << 30

func TestChoosePresetThresholds(t *testing.T) {
	for name, tc := range map[string]struct {
		m    Machine
		want string
	}{
		"small RAM":          {Machine{8 * gb, 12}, PresetLite},
		"just under 16":      {Machine{16*gb - 1, 12}, PresetLite},
		"few CPUs":           {Machine{64 * gb, 4}, PresetLite},
		"7 CPUs":             {Machine{64 * gb, 7}, PresetLite},
		"16 GiB, 8 CPUs":     {Machine{16 * gb, 8}, PresetStandard},
		"32 GiB, 9 CPUs":     {Machine{32 * gb, 9}, PresetStandard},
		"31 GiB, 10 CPUs":    {Machine{31 * gb, 10}, PresetStandard},
		"32 GiB, 10 CPUs":    {Machine{32 * gb, 10}, PresetFull},
		"128 GiB, 20 CPUs":   {Machine{128 * gb, 20}, PresetFull},
		"RAM unreadable":     {Machine{0, 16}, PresetStandard},
		"RAM unreadable few": {Machine{0, 2}, PresetStandard},
	} {
		if got := ChoosePreset(tc.m); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

func TestParseMemTotal(t *testing.T) {
	if got := parseMemTotal([]byte("MemFree: 1 kB\nMemTotal:       16384000 kB\nMemAvailable: 2 kB\n")); got != 16384000<<10 {
		t.Errorf("got %d", got)
	}
	for _, bad := range []string{"", "MemTotal:\n", "MemTotal: x kB\n", "Other: 5 kB\n"} {
		if parseMemTotal([]byte(bad)) != 0 {
			t.Errorf("%q should be unreadable", bad)
		}
	}
}

func TestRealProbeReturnsSomething(t *testing.T) {
	m := ProbeMachine()
	if m.CPUs < 1 {
		t.Errorf("CPUs = %d", m.CPUs)
	}
	if m.RAMBytes != 0 && m.RAMBytes < 128<<20 {
		t.Errorf("RAM = %d bytes looks wrong", m.RAMBytes)
	}
}

func loadPreset(t *testing.T, central, repo string, e map[string]string) (Config, Sources, []string) {
	t.Helper()
	cp, root := layeredSetup(t, central, repo)
	c, src, notes, err := LoadLayered(cp, root, env(e))
	if err != nil {
		t.Fatal(err)
	}
	return c.Resolved(), src, notes
}

func TestAutoPresetLiteSwitchesSummariesOffByDefault(t *testing.T) {
	withPreset(t, Machine{8 * gb, 8})
	c, _, _ := loadPreset(t, `{}`, "", nil)
	if *c.Summarize.Enabled || *c.Index.AutoSummarize {
		t.Errorf("lite: summarize.enabled %v auto_summarize %v", *c.Summarize.Enabled, *c.Index.AutoSummarize)
	}
	if got := c.PresetLine(); got != "auto -> lite (8 GiB RAM, 8 CPUs)" {
		t.Errorf("line = %q", got)
	}
	if strings.Join(c.PresetFromKeys(), ",") != "summarize.enabled,index.auto_summarize" {
		t.Errorf("from preset = %v", c.PresetFromKeys())
	}
	if c.SummarizeBudget() != DefaultSummarizeBudget {
		t.Errorf("lite budget = %v", c.SummarizeBudget())
	}
}

func TestPresetBudgets(t *testing.T) {
	for preset, want := range map[string]time.Duration{PresetStandard: 10 * time.Minute, PresetFull: 30 * time.Minute, PresetCustom: 10 * time.Minute} {
		c, _, _ := loadPreset(t, `{"preset":"`+preset+`"}`, "", nil)
		if c.SummarizeBudget() != want || !*c.Summarize.Enabled || *c.Index.AutoSummarize {
			t.Errorf("%s: budget %v enabled %v auto %v", preset, c.SummarizeBudget(), *c.Summarize.Enabled, *c.Index.AutoSummarize)
		}
	}
	// no preset changes the automatic-run settings
	c, _, _ := loadPreset(t, `{"preset":"full"}`, "", nil)
	if c.Index.AutoDeadlineS != DefaultAutoDeadlineS || c.Index.AutoDebounceMS != DefaultAutoDebounceMS {
		t.Errorf("full changed the automatic run defaults: %+v", c.Index)
	}
}

func TestPresetPrecedence(t *testing.T) {
	withPreset(t, Machine{8 * gb, 8}) // auto -> lite
	// an explicit key in a layer beats the preset's default, for every key it supplies
	c, _, _ := loadPreset(t, `{"summarize":{"enabled":true,"budget_s":7},"index":{"auto_summarize":true}}`, "", nil)
	if !*c.Summarize.Enabled || !*c.Index.AutoSummarize || c.SummarizeBudget() != 7*time.Second || len(c.PresetFromKeys()) != 0 {
		t.Errorf("explicit keys lost: %v %v %v from %v", *c.Summarize.Enabled, *c.Index.AutoSummarize, c.SummarizeBudget(), c.PresetFromKeys())
	}
	// a repos entry beats nothing in the central file
	c, _, _ = loadPreset(t, `{"repos":{"@ROOT@":{"index":{"auto_summarize":true}}}}`, "", nil)
	if !*c.Index.AutoSummarize || *c.Summarize.Enabled {
		t.Errorf("repos entry: auto %v enabled %v", *c.Index.AutoSummarize, *c.Summarize.Enabled)
	}
	// an explicit budget of 0 means no limit and is not replaced by a preset
	c, _, _ = loadPreset(t, `{"preset":"full","summarize":{"budget_s":0}}`, "", nil)
	if c.SummarizeBudget() != 0 {
		t.Errorf("budget_s 0 = %v", c.SummarizeBudget())
	}
	// the environment beats the key, the key beats the plugin option, which beats auto
	c, _, _ = loadPreset(t, `{"preset":"full"}`, "", map[string]string{"CODE_INDEX_PRESET": "custom", PluginPresetEnv: "lite"})
	if c.PresetName() != PresetCustom || !strings.Contains(c.PresetLine(), "[env CODE_INDEX_PRESET]") {
		t.Errorf("env: %s", c.PresetLine())
	}
	c, _, _ = loadPreset(t, `{"preset":"full"}`, "", map[string]string{PluginPresetEnv: "lite"})
	if c.PresetName() != PresetFull || !strings.Contains(c.PresetLine(), "[config]") {
		t.Errorf("key over plugin option: %s", c.PresetLine())
	}
	c, _, _ = loadPreset(t, `{}`, "", map[string]string{PluginPresetEnv: "full"})
	if c.PresetName() != PresetFull || !strings.Contains(c.PresetLine(), "[plugin option]") {
		t.Errorf("plugin option over auto: %s", c.PresetLine())
	}
	// a plugin option of auto, or one that is not a preset, leaves the automatic choice
	for _, v := range []string{"auto", "bogus"} {
		c, _, _ = loadPreset(t, `{}`, "", map[string]string{PluginPresetEnv: v})
		if c.PresetName() != PresetLite {
			t.Errorf("plugin option %q: %s", v, c.PresetLine())
		}
	}
	// the repos entry sets the preset of one repo over the central one
	c, _, _ = loadPreset(t, `{"preset":"lite","repos":{"@ROOT@":{"preset":"full"}}}`, "", nil)
	if c.PresetName() != PresetFull {
		t.Errorf("repos entry preset: %s", c.PresetLine())
	}
}

func TestPresetCustomIsTodaysBehaviour(t *testing.T) {
	withPreset(t, Machine{2 * gb, 2})
	c, _, _ := loadPreset(t, `{"preset":"custom"}`, "", nil)
	if !*c.Summarize.Enabled || *c.Index.AutoSummarize || c.SummarizeBudget() != DefaultSummarizeBudget || len(c.PresetFromKeys()) != 0 {
		t.Errorf("custom: %+v", c.PresetFromKeys())
	}
}

func TestRepoFileCannotSetThePreset(t *testing.T) {
	withPreset(t, Machine{8 * gb, 8})
	c, _, notes := loadPreset(t, `{}`, `{"preset":"full"}`, nil)
	if c.PresetName() != PresetLite || !strings.Contains(joined(notes), "ignored preset") {
		t.Errorf("untrusted repo file set the preset: %s; notes %v", c.PresetLine(), notes)
	}
	// trusted by the central file, it can
	c, _, notes = loadPreset(t, `{"repos":{"@ROOT@":{"trust_repo_config":true}}}`, `{"preset":"full"}`, nil)
	if c.PresetName() != PresetFull || strings.Contains(joined(notes), "preset") {
		t.Errorf("trusted repo file: %s; notes %v", c.PresetLine(), notes)
	}
}

func TestInvalidPresetIsAnError(t *testing.T) {
	c, _, _ := loadPreset(t, `{"preset":"huge"}`, "", nil)
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "preset must be one of") {
		t.Errorf("file: %v", err)
	}
	c, _, _ = loadPreset(t, `{}`, "", map[string]string{"CODE_INDEX_PRESET": "huge"})
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "CODE_INDEX_PRESET") {
		t.Errorf("env: %v", err)
	}
	c, _, _ = loadPreset(t, `{"repos":{"@ROOT@":{"preset":"huge"}}}`, "", nil)
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "preset must be one of") {
		t.Errorf("repos entry: %v", err)
	}
}

func TestEffectiveShowsThePreset(t *testing.T) {
	withPreset(t, Machine{8 * gb, 8})
	c, src, _ := loadPreset(t, `{"summarize":{"model":"m"}}`, "", nil)
	var got struct {
		Preset     string   `json:"_preset"`
		FromPreset []string `json:"_from_preset"`
		Summarize  struct {
			Enabled bool `json:"enabled"`
			BudgetS int  `json:"budget_s"`
		} `json:"summarize"`
	}
	if err := json.Unmarshal(Effective(c, src, env(nil), ""), &got); err != nil {
		t.Fatal(err)
	}
	if got.Preset != "auto -> lite (8 GiB RAM, 8 CPUs)" || got.Summarize.Enabled || got.Summarize.BudgetS != 600 ||
		strings.Join(got.FromPreset, ",") != "summarize.enabled,index.auto_summarize" {
		t.Errorf("effective: %+v", got)
	}
}

func TestStarterConfigLeavesPresetKeysUnset(t *testing.T) {
	out := string(Init(nil, nil))
	for _, k := range []string{`"enabled": true`, `"budget_s"`, `"auto_summarize"`} {
		if strings.Contains(out, k) {
			t.Errorf("config init pins %s, which would defeat a preset:\n%s", k, out)
		}
	}
}

func TestPresetLineFormatsRAMWithOneDecimal(t *testing.T) {
	withPreset(t, Machine{gb * 117 / 10, 8})
	c, _, _ := loadPreset(t, `{}`, "", nil)
	if got := c.PresetLine(); got != "auto -> lite (11.7 GiB RAM, 8 CPUs)" {
		t.Errorf("line = %q", got)
	}
	c, _, _ = loadPreset(t, `{"preset":"full"}`, "", map[string]string{"CODE_INDEX_PRESET": "lite"})
	if got := c.PresetLine(); got != "lite [env CODE_INDEX_PRESET]" {
		t.Errorf("line = %q", got)
	}
}

func TestSummariesState(t *testing.T) {
	withPreset(t, Machine{8 * gb, 8})
	if c, _, _ := loadPreset(t, `{}`, "", nil); c.SummariesState() != "off (preset lite)" {
		t.Errorf("lite: %s", c.SummariesState())
	}
	if c, _, _ := loadPreset(t, `{"summarize":{"enabled":false}}`, "", nil); c.SummariesState() != "off (config)" {
		t.Errorf("config off: %s", c.SummariesState())
	}
	if c, _, _ := loadPreset(t, `{"summarize":{"enabled":true}}`, "", nil); c.SummariesState() != "on" {
		t.Errorf("on: %s", c.SummariesState())
	}
}
