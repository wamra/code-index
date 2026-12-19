//go:build !linux && !darwin && !windows

package config

// totalRAM is not read on this system: 0 means unreadable.
func totalRAM() uint64 { return 0 }
