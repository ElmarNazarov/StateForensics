package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// ErrStoreLocked is returned when another process already holds the embedded store's
// data directory.
var ErrStoreLocked = errors.New("data directory is in use by another StateForensics process")

// lockDir takes an exclusive, non-blocking OS lock on dir/LOCK. The OS releases it when the
// process exits, so a crash never leaves a stale lock behind.
func lockDir(dir string) (*os.File, error) {
	p := filepath.Join(dir, "LOCK")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, errWouldBlock) {
			return nil, fmt.Errorf("%w (%s): wait for the other process to finish or stop it (a local MCP server holds it only during a call), or point this command at the running API server with SF_SERVER", ErrStoreLocked, dir)
		}
		return nil, fmt.Errorf("lock %s: %w", p, err)
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return f, nil
}

func unlockDir(f *os.File) error {
	err := unlockFile(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
