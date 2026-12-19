package config

import (
	"os"
	"testing"
)

// The tests of this package must give the same result on a small laptop, a big
// workstation, a Linux container and a Windows VM, so the capacity preset is
// pinned to custom (no preset defaults); the tests of the preset layer choose
// their own preset and machine (see withPreset).
func TestMain(m *testing.M) {
	DefaultPreset = PresetCustom
	os.Exit(m.Run())
}
