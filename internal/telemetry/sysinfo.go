package telemetry

import "errors"

// ErrNotMeasured is returned by the host probes on platforms where they are not implemented.
var ErrNotMeasured = errors.New("not measured on this platform")

// HostMemory reports the memory available to this process: total is the host memory capped
// by a cgroup limit when there is one; available is 0 when unknown.
func HostMemory() (total, available uint64, err error) { return hostMemory() }

// DiskUsage reports the free (available to unprivileged users) and total bytes of the
// filesystem holding path.
func DiskUsage(path string) (free, total uint64, err error) { return diskUsage(path) }

// Writable reports whether this process may write to path (permission bits and read-only
// mounts) without creating anything; ErrNotMeasured where it cannot be checked.
func Writable(path string) (bool, error) { return writable(path) }
