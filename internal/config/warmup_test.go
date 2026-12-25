package config

import (
	"strings"
	"testing"
)

func TestWarmupDefaults(t *testing.T) {
	c, _, _ := loadPreset(t, `{}`, "", nil)
	if c.Warmup.Mode != "auto" || c.Warmup.TimeoutS != 120 {
		t.Errorf("defaults: %+v", c.Warmup)
	}
	for _, key := range []string{"warmup.mode", "warmup.timeout_s"} {
		s, ok := FindSetting(key)
		if !ok {
			t.Fatalf("%s is not settable", key)
		}
		if got := s.Default(); got != map[string]any{"warmup.mode": "auto", "warmup.timeout_s": 120}[key] {
			t.Errorf("%s default %v", key, got)
		}
	}
}

func TestWarmupPluginOptionsUsedWhenKeysUnset(t *testing.T) {
	c, _, _ := loadPreset(t, `{}`, "", map[string]string{PluginWarmupEnv: " ON ", PluginWarmupTimeoutEnv: "300"})
	if c.Warmup.Mode != "on" || c.Warmup.TimeoutS != 300 {
		t.Errorf("options: %+v", c.Warmup)
	}
	c, _, _ = loadPreset(t, `{}`, "", map[string]string{PluginWarmupEnv: "off", PluginWarmupTimeoutEnv: "10.0"})
	if c.Warmup.Mode != "off" || c.Warmup.TimeoutS != 10 {
		t.Errorf("options: %+v", c.Warmup)
	}
}

// A key in any layer wins over the plugin option, each key on its own.
func TestWarmupKeyBeatsPluginOption(t *testing.T) {
	envv := map[string]string{PluginWarmupEnv: "on", PluginWarmupTimeoutEnv: "500"}
	c, _, _ := loadPreset(t, `{"warmup":{"mode":"off"}}`, "", envv)
	if c.Warmup.Mode != "off" || c.Warmup.TimeoutS != 500 {
		t.Errorf("central mode only: %+v", c.Warmup)
	}
	c, _, _ = loadPreset(t, `{"warmup":{"timeout_s":30}}`, "", envv)
	if c.Warmup.Mode != "on" || c.Warmup.TimeoutS != 30 {
		t.Errorf("central timeout only: %+v", c.Warmup)
	}
	c, _, _ = loadPreset(t, `{"warmup":{"mode":"off","timeout_s":30}}`, "", envv)
	if c.Warmup.Mode != "off" || c.Warmup.TimeoutS != 30 {
		t.Errorf("central: %+v", c.Warmup)
	}
	c, _, _ = loadPreset(t, `{"repos":{"@ROOT@":{"warmup":{"mode":"auto","timeout_s":45}}}}`, "", envv)
	if c.Warmup.Mode != "auto" || c.Warmup.TimeoutS != 45 {
		t.Errorf("repos entry: %+v", c.Warmup)
	}
	// a layer keeps the keys it leaves out from the layer below
	c, _, _ = loadPreset(t, `{"warmup":{"timeout_s":60},"repos":{"@ROOT@":{"warmup":{"mode":"off"}}}}`, "", nil)
	if c.Warmup.Mode != "off" || c.Warmup.TimeoutS != 60 {
		t.Errorf("merge: %+v", c.Warmup)
	}
}

func TestWarmupBadPluginOptionIsIgnored(t *testing.T) {
	for _, in := range []string{"", "maybe", "true", "1"} {
		c, _, _ := loadPreset(t, `{}`, "", map[string]string{PluginWarmupEnv: in})
		if c.Warmup.Mode != "auto" {
			t.Errorf("mode option %q: %q", in, c.Warmup.Mode)
		}
	}
	for _, in := range []string{"", "abc", "0", "9", "9.4", "901", "-5", "1e9", "NaN", "Inf", "2m"} {
		c, _, _ := loadPreset(t, `{}`, "", map[string]string{PluginWarmupTimeoutEnv: in})
		if c.Warmup.TimeoutS != 120 {
			t.Errorf("timeout option %q: %d", in, c.Warmup.TimeoutS)
		}
	}
}

func TestWarmupSourceNamesThePluginOption(t *testing.T) {
	cp, root := layeredSetup(t, `{"warmup":{"timeout_s":200}}`, "")
	get := env(map[string]string{PluginWarmupEnv: "on", PluginWarmupTimeoutEnv: "50"})
	c, _, _, err := LoadLayered(cp, root, get)
	if err != nil {
		t.Fatal(err)
	}
	src := KeySources(cp, root, c.Resolved(), get)
	if src["warmup.mode"] != "plugin option" || src["warmup.timeout_s"] != "central file" {
		t.Errorf("sources: mode %q, timeout %q", src["warmup.mode"], src["warmup.timeout_s"])
	}
}

func TestWarmupValidation(t *testing.T) {
	for in, want := range map[string]string{
		`{"warmup":{"mode":"sometimes"}}`: "warmup.mode must be auto, on or off",
		`{"warmup":{"timeout_s":5}}`:      "warmup.timeout_s must be between 10 and 900",
		`{"warmup":{"timeout_s":901}}`:    "warmup.timeout_s must be between 10 and 900",
		`{"warmup":{"timeout_s":-1}}`:     "warmup.timeout_s must be between 10 and 900",
	} {
		c, _, _ := loadPreset(t, in, "", nil)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
	c, _, _ := loadPreset(t, `{"warmup":{"mode":"on","timeout_s":900}}`, "", nil)
	if err := c.Validate(); err != nil {
		t.Errorf("valid: %v", err)
	}
}

// A repo's own file cannot make a run load models: the section is dropped with a note.
func TestWarmupInAnUntrustedRepoFileIsDropped(t *testing.T) {
	cp, root := layeredSetup(t, `{}`, `{"warmup":{"mode":"on","timeout_s":600}}`)
	c, _, notes, err := LoadLayered(cp, root, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if c.Resolved().Warmup.Mode != "auto" || c.Resolved().Warmup.TimeoutS != 120 {
		t.Errorf("untrusted file applied: %+v", c.Warmup)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "ignored warmup") {
		t.Errorf("no note: %v", notes)
	}
}

func TestWarmupSettableRejectsWhatValidationRejects(t *testing.T) {
	dir := t.TempDir()
	p, root := dir+"/config.json", dir+"/repo"
	if _, err := ParsePairs([]string{"warmup.mode=sometimes"}); err == nil {
		t.Error("an unknown mode was accepted")
	}
	if _, err := ApplyPairs(p, root, true, []Pair{{"warmup.timeout_s", "5"}}); err == nil {
		t.Error("a timeout under 10 s was accepted")
	}
	if _, err := ApplyPairs(p, root, true, []Pair{{"warmup.timeout_s", "901"}}); err == nil {
		t.Error("a timeout over 900 s was accepted")
	}
	if _, err := ApplyPairs(p, root, true, []Pair{{"warmup.mode", "off"}, {"warmup.timeout_s", "60"}}); err != nil {
		t.Errorf("valid pair: %v", err)
	}
}
