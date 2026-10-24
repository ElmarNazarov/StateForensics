package cas

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFSRoundTripAndIntegrity(t *testing.T) {
	ctx := context.Background()
	f := FS{Root: t.TempDir()}
	d, err := f.Put(ctx, "sanitized", []byte("evidence"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.Get(ctx, "sanitized", d)
	if err != nil || string(b) != "evidence" {
		t.Fatal(err)
	}
	if _, err := f.Get(ctx, "restricted", d); err != ErrNotFound {
		t.Fatal("namespaces are separate")
	}
	if _, err := f.Put(ctx, "../etc", []byte("x")); err == nil {
		t.Fatal("namespace traversal")
	}
	if _, err := f.Get(ctx, "sanitized", "sha256:../../x"); err == nil {
		t.Fatal("digest traversal")
	}
	h := d[7:]
	_ = os.WriteFile(filepath.Join(f.Root, "sanitized", h[:2], h[2:]), []byte("tampered"), 0o600)
	if _, err := f.Get(ctx, "sanitized", d); err == nil {
		t.Fatal("tamper must be detected")
	}
}
