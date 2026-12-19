//go:build linux

package config

import "os"

// totalRAM is MemTotal of /proc/meminfo in bytes, 0 when unreadable.
func totalRAM() uint64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	return parseMemTotal(b)
}
