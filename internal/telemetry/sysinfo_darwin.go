//go:build darwin

package telemetry

import "golang.org/x/sys/unix"

func hostMemory() (uint64, uint64, error) {
	total, err := unix.SysctlUint64("hw.memsize")
	return total, 0, err
}
