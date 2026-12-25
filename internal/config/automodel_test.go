package config

import "testing"

func TestAutoModelDefaultIs600(t *testing.T) {
	if DefaultAutoModelS != 600 {
		t.Fatalf("default %d", DefaultAutoModelS)
	}
	c, _, _ := loadPreset(t, `{}`, "", nil)
	if c.Index.AutoModelS != 600 {
		t.Errorf("auto_model_s = %d", c.Index.AutoModelS)
	}
}

func TestAutoModelPluginOptionUsedWhenKeyUnset(t *testing.T) {
	for in, want := range map[string]int{"10": 600, "10.0": 600, "2.5": 150, "1": 60, "240": 14400, " 15 ": 900} {
		c, _, _ := loadPreset(t, `{}`, "", map[string]string{PluginTimeLimitEnv: in})
		if c.Index.AutoModelS != want {
			t.Errorf("option %q: auto_model_s = %d, want %d", in, c.Index.AutoModelS, want)
		}
		if c.Index.AutoDeadlineS != DefaultAutoDeadlineS {
			t.Errorf("option %q changed auto_deadline_s to %d", in, c.Index.AutoDeadlineS)
		}
	}
}

func TestAutoModelKeyBeatsPluginOption(t *testing.T) {
	env := map[string]string{PluginTimeLimitEnv: "30"}
	c, _, _ := loadPreset(t, `{"index":{"auto_model_s":45}}`, "", env)
	if c.Index.AutoModelS != 45 {
		t.Errorf("central key: %d", c.Index.AutoModelS)
	}
	c, _, _ = loadPreset(t, `{}`, `{"index":{"auto_model_s":70}}`, env)
	if c.Index.AutoModelS != 70 {
		t.Errorf("repo key: %d", c.Index.AutoModelS)
	}
	c, _, _ = loadPreset(t, `{"repos":{"@ROOT@":{"index":{"auto_model_s":80}}}}`, "", env)
	if c.Index.AutoModelS != 80 {
		t.Errorf("repos entry key: %d", c.Index.AutoModelS)
	}
}

func TestAutoModelBadPluginOptionIsIgnored(t *testing.T) {
	for _, in := range []string{"", "abc", "0", "0.9", "-5", "241", "1e9", "NaN", "Inf", "10m"} {
		c, _, _ := loadPreset(t, `{}`, "", map[string]string{PluginTimeLimitEnv: in})
		if c.Index.AutoModelS != DefaultAutoModelS {
			t.Errorf("option %q: auto_model_s = %d, want the default", in, c.Index.AutoModelS)
		}
	}
}

func TestAutoModelSourceNamesThePluginOption(t *testing.T) {
	cp, root := layeredSetup(t, `{}`, "")
	get := env(map[string]string{PluginTimeLimitEnv: "5"})
	c, _, _, err := LoadLayered(cp, root, get)
	if err != nil {
		t.Fatal(err)
	}
	if got := KeySources(cp, root, c.Resolved(), get)["index.auto_model_s"]; got != "plugin option" {
		t.Errorf("source %q", got)
	}
}
