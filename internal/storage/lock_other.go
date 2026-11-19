//go:build !unix && !windows

package storage

import (
	"errors"
	"os"
)

var errWouldBlock = errors.New("lock held")

// No portable advisory lock on this platform: the embedded store runs unlocked.
func lockFile(*os.File) error   { return nil }
func unlockFile(*os.File) error { return nil }
