package config

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Capacity presets. A preset supplies DEFAULTS only, for the keys that no
// config layer sets. Precedence, highest first: a command flag, an environment
// variable, an explicit key in any config layer, the preset's default, the
// built-in default. Files are never rewritten.
const (
	PresetAuto     = "auto"     // measure this machine (the default)
	PresetLite     = "lite"     // a small machine: no summaries unless asked for
	PresetStandard = "standard" // a 10 minute budget for a manual summarize run
	PresetFull     = "full"     // a 30 minute budget for a manual summarize run
	PresetCustom   = "custom"   // no preset: only config.json and the built-in defaults
)

// PresetNames are the accepted values of the preset key, in the order they are listed to users.
var PresetNames = []string{PresetAuto, PresetLite, PresetStandard, PresetFull, PresetCustom}

// presetEnv is the environment variable that overrides the preset key, and
// pluginPresetEnv the one Claude Code sets for hook processes from the plugin
// option of the same name (lower precedence than the key in config.json).
const (
	presetEnv       = "CODE_INDEX_PRESET"
	PluginPresetEnv = "CLAUDE_PLUGIN_OPTION_PRESET"
	// PluginTimeLimitEnv carries the plugin option auto_time_limit_minutes (minutes,
	// integer or decimal): the time limit of the embed and summarize stages of an
	// automatic run, used only while index.auto_model_s is unset in every layer.
	PluginTimeLimitEnv = "CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES"
)

// DefaultPreset is what applies when neither the environment nor a config file
// chooses one. Tests of other packages pin it to custom.
var DefaultPreset = PresetAuto

// Machine is what the automatic preset measures. RAMBytes is 0 when it could
// not be read.
type Machine struct {
	RAMBytes uint64
	CPUs     int
}

// ProbeMachine measures this machine without any model call. A variable so that
// tests can replace it.
var ProbeMachine = hostProbe

// hostProbe reads this machine; RAM and the CPU count honour a Linux container's
// cgroup limits (the smaller of the host value and the limit).
func hostProbe() Machine {
	cpus := runtime.NumCPU()
	if l := cpuLimit(); l > 0 && l < cpus {
		cpus = l
	}
	return Machine{RAMBytes: totalRAM(), CPUs: cpus}
}

// Starting values of the automatic choice. They are first guesses, to be tuned
// with measurements: below LiteBelowRAM or LiteBelowCPUs the machine is lite;
// at FullFromRAM and FullFromCPUs it is full; anything else, or an unreadable
// RAM size, is standard.
var autoThresholds = struct {
	LiteBelowRAM  uint64
	LiteBelowCPUs int
	FullFromRAM   uint64
	FullFromCPUs  int
}{
	LiteBelowRAM:  16 << 30,
	LiteBelowCPUs: 8,
	FullFromRAM:   32 << 30,
	FullFromCPUs:  10,
}

// ChoosePreset is the preset the automatic choice gives for m.
func ChoosePreset(m Machine) string {
	switch {
	case m.RAMBytes == 0:
		return PresetStandard
	case m.RAMBytes < autoThresholds.LiteBelowRAM || m.CPUs < autoThresholds.LiteBelowCPUs:
		return PresetLite
	case m.RAMBytes >= autoThresholds.FullFromRAM && m.CPUs >= autoThresholds.FullFromCPUs:
		return PresetFull
	}
	return PresetStandard
}

// DefaultSummarizeBudget is the time one manual summarize run may take when
// neither --budget, summarize.budget_s nor a preset says otherwise.
const DefaultSummarizeBudget = 10 * time.Minute

// presetDefaults are the values a concrete preset supplies. A nil pointer or
// zero field leaves the built-in default.
type presetDefaults struct {
	summarizeEnabled *bool
	autoSummarize    *bool
	budget           time.Duration
}

func presetValues(name string) presetDefaults {
	off := false
	switch name {
	case PresetLite:
		return presetDefaults{summarizeEnabled: &off, autoSummarize: &off}
	case PresetStandard:
		return presetDefaults{budget: 10 * time.Minute}
	case PresetFull:
		return presetDefaults{budget: 30 * time.Minute}
	}
	return presetDefaults{}
}

// PresetValid reports whether name is an accepted preset ("" counts: not set).
func PresetValid(name string) bool {
	if name == "" {
		return true
	}
	for _, n := range PresetNames {
		if n == name {
			return true
		}
	}
	return false
}

// presetState is what the loader decided; it is read by Effective, doctor and status.
type presetState struct {
	chosen   string   // auto, lite, standard, full or custom
	resolved string   // the concrete preset (chosen unless it was auto)
	by       string   // "CODE_INDEX_PRESET", "config", "plugin option" or "default"
	machine  Machine  // measured, when chosen is auto
	fromKeys []string // keys whose value came from the preset
	err      error    // an invalid CODE_INDEX_PRESET
}

// applyPreset picks the preset (CODE_INDEX_PRESET, then the preset key, then the
// plugin option, then DefaultPreset) and fills the keys no layer set.
func applyPreset(c *Config, getenv func(string) string) {
	st := presetState{}
	switch v := strings.ToLower(strings.TrimSpace(getenv(presetEnv))); {
	case v != "" && !PresetValid(v):
		st.err = fmt.Errorf("%s: %q is not a preset (%s)", presetEnv, v, strings.Join(PresetNames, ", "))
		st.chosen, st.by = PresetCustom, "env "+presetEnv
	case v != "":
		st.chosen, st.by = v, "env "+presetEnv
	case c.Preset != "":
		st.chosen, st.by = c.Preset, "config"
	default:
		st.chosen, st.by = DefaultPreset, "default"
		if v := strings.ToLower(strings.TrimSpace(getenv(PluginPresetEnv))); v != "" && PresetValid(v) {
			st.chosen, st.by = v, "plugin option"
		}
	}
	st.resolved = st.chosen
	if st.chosen == PresetAuto {
		st.machine = ProbeMachine()
		st.resolved = ChoosePreset(st.machine)
	}
	d := presetValues(st.resolved)
	if d.summarizeEnabled != nil && c.Summarize.Enabled == nil {
		v := *d.summarizeEnabled
		c.Summarize.Enabled = &v
		st.fromKeys = append(st.fromKeys, "summarize.enabled")
	}
	if d.autoSummarize != nil && c.Index.AutoSummarize == nil {
		v := *d.autoSummarize
		c.Index.AutoSummarize = &v
		st.fromKeys = append(st.fromKeys, "index.auto_summarize")
	}
	if d.budget > 0 && c.Summarize.BudgetS == nil {
		v := int(d.budget / time.Second)
		c.Summarize.BudgetS = &v
		st.fromKeys = append(st.fromKeys, "summarize.budget_s")
	}
	if c.Index.AutoModelS == 0 {
		if s, ok := ParseTimeLimitMinutes(getenv(PluginTimeLimitEnv)); ok {
			c.Index.AutoModelS, c.autoModelFromOption = s, true
		}
	}
	c.preset = st
}

// Bounds of the plugin option auto_time_limit_minutes.
const (
	MinTimeLimitMinutes = 1
	MaxTimeLimitMinutes = 240
)

// ParseTimeLimitMinutes reads minutes written as an integer or a decimal ("10",
// "10.0", "2.5") and returns seconds. A value outside MinTimeLimitMinutes to
// MaxTimeLimitMinutes, or one that is not a number, is not ok.
func ParseTimeLimitMinutes(s string) (seconds int, ok bool) {
	m, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(m) || m < MinTimeLimitMinutes || m > MaxTimeLimitMinutes {
		return 0, false
	}
	return int(math.Round(m * 60)), true
}

// PresetLine says which preset applies and how it was chosen, for config,
// doctor and status: "auto -> lite (11.7 GiB RAM, 8 CPUs)", with the source in
// square brackets when the choice did not come from the default: "lite [env CODE_INDEX_PRESET]".
func (c Config) PresetLine() string {
	st := c.preset
	if st.chosen == "" {
		return "not evaluated"
	}
	s := st.chosen
	if st.chosen == PresetAuto {
		ram := "RAM unreadable"
		if st.machine.RAMBytes > 0 {
			ram = fmt.Sprintf("%s RAM", gib(st.machine.RAMBytes))
		}
		s += fmt.Sprintf(" -> %s (%s, %d CPUs)", st.resolved, ram, st.machine.CPUs)
	}
	if st.by != "default" {
		s += " [" + st.by + "]"
	}
	return s
}

// PresetFromKeys lists the keys whose value is the preset's default.
func (c Config) PresetFromKeys() []string { return c.preset.fromKeys }

// PresetName is the concrete preset in force (never auto).
func (c Config) PresetName() string { return c.preset.resolved }

func gib(b uint64) string {
	return strings.TrimSuffix(strconv.FormatFloat(float64(b)/(1<<30), 'f', 1, 64), ".0") + " GiB"
}

// SummariesState says whether summaries are on for the status check "summaries":
// "on", "off (preset lite)" when the preset switched them off, else "off (config)".
func (c Config) SummariesState() string {
	switch {
	case c.Summarize.Enabled == nil || *c.Summarize.Enabled:
		return "on"
	case slices.Contains(c.preset.fromKeys, "summarize.enabled"):
		return "off (preset " + c.preset.resolved + ")"
	}
	return "off (config)"
}

// SummarizeBudget is how long one manual summarize run may take: summarize.budget_s,
// else the preset's default, else DefaultSummarizeBudget. 0 means no limit.
func (c Config) SummarizeBudget() time.Duration {
	if c.Summarize.BudgetS == nil {
		return DefaultSummarizeBudget
	}
	return time.Duration(*c.Summarize.BudgetS) * time.Second
}

// parseMemTotal reads MemTotal (kB) from the text of /proc/meminfo; 0 when absent.
func parseMemTotal(b []byte) uint64 {
	for _, line := range strings.Split(string(b), "\n") {
		rest, ok := strings.CutPrefix(line, "MemTotal:")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			return 0
		}
		kb, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return 0
		}
		return kb << 10
	}
	return 0
}
