package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/wamra/code-index/internal/provider"
)

// Environment variables that carry the plugin options model_warmup and
// model_warmup_timeout_seconds. They apply only while the config key
// (warmup.mode, warmup.timeout_s) is unset in every layer.
const (
	PluginWarmupEnv        = "CLAUDE_PLUGIN_OPTION_MODEL_WARMUP"
	PluginWarmupTimeoutEnv = "CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS"
)

// Bounds and default of warmup.timeout_s (seconds).
const (
	MinWarmupTimeoutS     = 10
	MaxWarmupTimeoutS     = 900
	DefaultWarmupTimeoutS = 120
)

// Warmup is the "warmup" section: before a model stage the run checks that the
// model is installed and, when it is installed but not loaded, may load it. Mode
// is auto (load only a cold model, the default), on (always ask the driver to
// load) or off (never); TimeoutS bounds the load in seconds (10 to 900, default
// 120). Zero values mean "not set". A repo's own file cannot set it unless
// trusted.
type Warmup struct {
	Mode     string `json:"mode,omitempty"`
	TimeoutS int    `json:"timeout_s,omitempty"`
}

// validate checks the warm-up keys; an unset key is fine.
func (w Warmup) validate(prefix string) error {
	if w.Mode != "" && !provider.ValidWarmupMode(w.Mode) {
		return fmt.Errorf("%swarmup.mode must be %s, %s or %s, got %q", prefix, provider.WarmupAuto, provider.WarmupOn, provider.WarmupOff, w.Mode)
	}
	if w.TimeoutS != 0 && (w.TimeoutS < MinWarmupTimeoutS || w.TimeoutS > MaxWarmupTimeoutS) {
		return fmt.Errorf("%swarmup.timeout_s must be between %d and %d, got %d", prefix, MinWarmupTimeoutS, MaxWarmupTimeoutS, w.TimeoutS)
	}
	return nil
}

// resolved fills the defaults.
func (w Warmup) resolved() Warmup {
	if w.Mode == "" {
		w.Mode = provider.WarmupAuto
	}
	if w.TimeoutS == 0 {
		w.TimeoutS = DefaultWarmupTimeoutS
	}
	return w
}

// merge applies the keys layer sets over w.
func (w Warmup) merge(layer Warmup) Warmup {
	if layer.Mode != "" {
		w.Mode = layer.Mode
	}
	if layer.TimeoutS != 0 {
		w.TimeoutS = layer.TimeoutS
	}
	return w
}

// ParseWarmupMode reads the plugin option model_warmup; a value that is not one
// of the modes is not ok.
func ParseWarmupMode(s string) (mode string, ok bool) {
	m := strings.ToLower(strings.TrimSpace(s))
	return m, provider.ValidWarmupMode(m)
}

// ParseWarmupTimeout reads the plugin option model_warmup_timeout_seconds (an
// integer or a decimal) in seconds; a value outside 10 to 900, or one that is
// not a number, is not ok.
func ParseWarmupTimeout(s string) (seconds int, ok bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || v < MinWarmupTimeoutS || v > MaxWarmupTimeoutS {
		return 0, false
	}
	return int(math.Round(v)), true
}

// applyWarmupOptions fills the warm-up keys no layer set from the plugin options.
func applyWarmupOptions(c *Config, getenv func(string) string) {
	if c.Warmup.Mode == "" {
		if m, ok := ParseWarmupMode(getenv(PluginWarmupEnv)); ok {
			c.Warmup.Mode, c.warmupModeFromOption = m, true
		}
	}
	if c.Warmup.TimeoutS == 0 {
		if s, ok := ParseWarmupTimeout(getenv(PluginWarmupTimeoutEnv)); ok {
			c.Warmup.TimeoutS, c.warmupTimeoutFromOption = s, true
		}
	}
}
