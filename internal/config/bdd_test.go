package config

import (
	"strings"
	"testing"
)

// Scenarios of features/time_limit.feature and features/model_readiness.feature
// that are about how the settings are read.

// ---- steps ----

// whenTheSettingsAreRead loads the layered config the way a run does, with the
// plugin options given as the variables the plugin sets.
func whenTheSettingsAreRead(t *testing.T, central string, options map[string]string) (Config, []string) {
	t.Helper()
	c, _, notes := loadPreset(t, central, "", options)
	return c, notes
}

func thenModelLimitIs(t *testing.T, c Config, modelS, deadlineS int) {
	t.Helper()
	if c.Index.AutoModelS != modelS || c.Index.AutoDeadlineS != deadlineS {
		t.Errorf("index.auto_model_s is %d and index.auto_deadline_s is %d, want %d and %d", c.Index.AutoModelS, c.Index.AutoDeadlineS, modelS, deadlineS)
	}
}

// ---- scenarios ----

func TestBDDSettings(t *testing.T) {
	t.Run("S-limit-07 The model-stage limit comes from the config key, then the plugin option, then the default", func(t *testing.T) {
		for _, tc := range []struct {
			file, minutes     string
			modelS, deadlineS int
		}{
			{`{}`, "", 600, 120},
			{`{}`, "3", 180, 120},
			{`{}`, "2.5", 150, 120},
			{`{"index":{"auto_model_s":45}}`, "", 45, 120},
			{`{"index":{"auto_model_s":45}}`, "3", 45, 120},
			{`{"index":{"auto_deadline_s":30}}`, "3", 180, 30},
		} {
			t.Run(tc.file+" option "+tc.minutes, func(t *testing.T) {
				c, _ := whenTheSettingsAreRead(t, tc.file, map[string]string{PluginTimeLimitEnv: tc.minutes})
				thenModelLimitIs(t, c, tc.modelS, tc.deadlineS)
			})
		}
	})

	t.Run("S-limit-08 A plugin option that makes no sense is ignored", func(t *testing.T) {
		for _, minutes := range []string{"abc", "0", "0.5", "-5", "241", "NaN", "10m"} {
			t.Run(minutes, func(t *testing.T) {
				c, _ := whenTheSettingsAreRead(t, `{}`, map[string]string{PluginTimeLimitEnv: minutes})
				thenModelLimitIs(t, c, 600, 120)
			})
		}
	})

	t.Run("S-ready-21 A repo's own file cannot choose the warm-up and the note says so", func(t *testing.T) {
		c, _, notes := loadPreset(t, `{}`, `{"warmup":{"mode":"off","timeout_s":900}}`, nil)
		if c.Warmup.Mode != "auto" || c.Warmup.TimeoutS != 120 {
			t.Errorf("the repo file's warmup section was used: %+v", c.Warmup)
		}
		all := strings.Join(notes, "\n")
		if !strings.Contains(all, "ignored warmup") || !strings.Contains(all, "a repo file cannot make automatic runs load models unless trusted") {
			t.Errorf("no note says the section was dropped:\n%s", all)
		}
	})

	t.Run("S-ready-22 The warm-up setting comes from the config key, then the plugin option, then the default", func(t *testing.T) {
		for _, tc := range []struct {
			file, mode, limit, wantMode string
			wantLimit                   int
		}{
			{`{}`, "", "", "auto", 120},
			{`{}`, "on", "30", "on", 30},
			{`{"warmup":{"mode":"off","timeout_s":45}}`, "on", "30", "off", 45},
			{`{"warmup":{"mode":"off"}}`, "on", "30", "off", 30},
			{`{}`, "maybe", "5", "auto", 120},
		} {
			t.Run(tc.file+" "+tc.mode+" "+tc.limit, func(t *testing.T) {
				c, _ := whenTheSettingsAreRead(t, tc.file, map[string]string{PluginWarmupEnv: tc.mode, PluginWarmupTimeoutEnv: tc.limit})
				if c.Warmup.Mode != tc.wantMode || c.Warmup.TimeoutS != tc.wantLimit {
					t.Errorf("warmup.mode %q and warmup.timeout_s %d, want %q and %d", c.Warmup.Mode, c.Warmup.TimeoutS, tc.wantMode, tc.wantLimit)
				}
			})
		}
	})
}
