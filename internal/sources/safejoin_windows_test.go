package sources

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A directory junction needs no privilege on Windows and redirects like a symlink, so a
// path through one must be rejected too.
func TestSafeJoinRejectsDirectoryJunction(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeFile(t, outside, "shadow", "secret")
	link := filepath.Join(root, "junction")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
		t.Skipf("mklink /J unavailable: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(link, "shadow")); err != nil {
		t.Skipf("junction was created but cannot be followed: %v", err)
	}
	if _, err := SafeJoin(root, "junction/shadow"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("path through a directory junction must be rejected: %v", err)
	}
}
