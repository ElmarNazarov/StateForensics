//go:build linux || darwin || freebsd

package telemetry

import (
	"errors"

	"golang.org/x/sys/unix"
)

func diskUsage(path string) (uint64, uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize)                                     //nolint:gosec // block size is positive
	return uint64(st.Bavail) * bs, uint64(st.Blocks) * bs, nil //nolint:unconvert,gosec // field types differ across platforms
}

func writable(path string) (bool, error) {
	err := unix.Access(path, unix.W_OK)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, unix.EACCES) || errors.Is(err, unix.EROFS) || errors.Is(err, unix.EPERM):
		return false, nil
	}
	return false, err
}
