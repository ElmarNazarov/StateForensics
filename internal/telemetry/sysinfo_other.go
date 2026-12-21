//go:build !linux && !darwin && !freebsd && !windows

package telemetry

func diskUsage(string) (uint64, uint64, error) { return 0, 0, ErrNotMeasured }
func writable(string) (bool, error)            { return false, ErrNotMeasured }
func hostMemory() (uint64, uint64, error)      { return 0, 0, ErrNotMeasured }
