package cas

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A rename that fails (Windows refuses to rename onto an object another writer is moving
// into place or reading) is a success when the object is already there with the same
// bytes, ErrCorrupt when other bytes sit under the digest, and the rename error otherwise.
// The failing rename is simulated with a temporary file that does not exist.
func TestSettleAcceptsIdenticalObjectAfterFailedRename(t *testing.T) {
	dir := t.TempDir()
	missingTmp := filepath.Join(dir, ".put-gone.tmp")
	obj := filepath.Join(dir, "obj")
	if err := os.WriteFile(obj, []byte("same"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := settle(missingTmp, obj, []byte("same")); err != nil {
		t.Fatalf("identical object already in place: %v", err)
	}
	if err := settle(missingTmp, obj, []byte("other")); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("other bytes under the digest: want ErrCorrupt, got %v", err)
	}
	if err := settle(missingTmp, filepath.Join(dir, "absent"), []byte("x")); err == nil {
		t.Fatal("failed rename with no object in place must be an error")
	}
}
