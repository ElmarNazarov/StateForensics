package sources

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// SafeJoin rejects a symlink in any path component, not only the last one.
func TestSafeJoinRejectsSymlinkedDirectory(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeFile(t, outside, "shadow", "secret")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "link", "shadow")); err != nil {
		// Some Windows emulation layers create an entry that cannot be followed.
		t.Skipf("symlink was created but cannot be followed: %v", err)
	}
	if _, err := SafeJoin(root, "link/shadow"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("path through a symlinked directory must be rejected: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "real", "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := SafeJoin(root, "real/sub/x.csv"); err != nil {
		t.Fatalf("plain nested path rejected: %v", err)
	}
}
