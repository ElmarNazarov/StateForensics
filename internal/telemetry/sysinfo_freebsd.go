//go:build freebsd

package telemetry

import "golang.org/x/sys/unix"

func hostMemory() (uint64, uint64, error) {
	total, err := unix.SysctlUint64("hw.physmem")
	return total, 0, err
}
