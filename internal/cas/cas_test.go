package cas

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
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

// casContract is the CAS contract shared by the FS and S3 stores (§17.4): idempotent puts,
// separate namespaces, verified reads, never overwriting different bytes under a digest,
// delete, listing for backups and concurrent writers of the same bytes.
func casContract(t *testing.T, s Store, corrupt func(ns, digest string, b []byte)) {
	ctx := context.Background()
	payload := []byte(fmt.Sprintf("evidence %d", time.Now().UnixNano()))
	d, err := s.Put(ctx, "sanitized", payload)
	if err != nil {
		t.Fatal(err)
	}
	if d2, err := s.Put(ctx, "sanitized", payload); err != nil || d2 != d {
		t.Fatalf("put is idempotent: %q %v", d2, err)
	}
	if b, err := s.Get(ctx, "sanitized", d); err != nil || !bytes.Equal(b, payload) {
		t.Fatalf("get: %q %v", b, err)
	}
	if _, err := s.Get(ctx, "restricted", d); !errors.Is(err, ErrNotFound) {
		t.Fatalf("namespaces are separate: %v", err)
	}
	if _, err := s.Get(ctx, "sanitized", Digest([]byte("never stored "+d))); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing object: want ErrNotFound, got %v", err)
	}
	if _, err := s.Put(ctx, "../etc", payload); err == nil {
		t.Fatal("namespace traversal")
	}
	if l, ok := s.(Lister); ok {
		found := false
		if err := l.List(ctx, "sanitized", func(x string) error {
			found = found || x == d
			return nil
		}); err != nil || !found {
			t.Fatalf("list must return stored digests: found=%v err=%v", found, err)
		}
	} else {
		t.Fatal("CAS stores must be listable for backups")
	}
	// Concurrent writers of identical bytes all succeed (unique temporary files).
	same := []byte(fmt.Sprintf("deterministic artifact %d", time.Now().UnixNano()))
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Put(ctx, "sanitized", same); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent put of identical bytes: %v", err)
	}
	if b, err := s.Get(ctx, "sanitized", Digest(same)); err != nil || !bytes.Equal(b, same) {
		t.Fatalf("after concurrent puts: %v", err)
	}
	// Different bytes under a digest: reads fail closed and a put never overwrites them.
	victim := []byte(fmt.Sprintf("victim %d", time.Now().UnixNano()))
	vd, err := s.Put(ctx, "bundles", victim)
	if err != nil {
		t.Fatal(err)
	}
	corrupt("bundles", vd, []byte("tampered bytes"))
	if _, err := s.Get(ctx, "bundles", vd); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("tampered object must fail closed, got %v", err)
	}
	if _, err := s.Put(ctx, "bundles", victim); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("put over a corrupt object must refuse, not overwrite: %v", err)
	}
	// Delete (idempotent).
	if err := s.Delete(ctx, "sanitized", d); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "sanitized", d); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := s.Delete(ctx, "sanitized", d); err != nil {
		t.Fatalf("deleting a missing object is not an error: %v", err)
	}
	_ = s.Delete(ctx, "bundles", vd)
	_ = s.Delete(ctx, "sanitized", Digest(same))
}

func TestFSContract(t *testing.T) {
	f := FS{Root: t.TempDir()}
	corrupt := func(ns, d string, b []byte) {
		h := d[7:]
		if err := os.WriteFile(filepath.Join(f.Root, ns, h[:2], h[2:]), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	casContract(t, f, corrupt)
	filePutContract(t, f, f, corrupt)
	// Open streams an object and checks its digest at the end.
	d, _ := f.Put(context.Background(), "sanitized", []byte("streamed object"))
	rc, err := f.Open(context.Background(), "sanitized", d)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || string(b) != "streamed object" {
		t.Fatalf("open: %q %v", b, err)
	}
	corrupt("sanitized", d, []byte("tampered"))
	rc, _ = f.Open(context.Background(), "sanitized", d)
	if _, err := io.ReadAll(rc); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("open of a tampered object: %v", err)
	}
	rc.Close()
	// No temporary files are left behind.
	_ = filepath.WalkDir(f.Root, func(p string, de os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".tmp") {
			t.Errorf("temporary file left: %s", p)
		}
		return nil
	})
}

// TestS3Contract runs the CAS contract against an S3-compatible store (a minio/minio
// container in `just go-test-s3`). It is skipped without SF_TEST_S3_ENDPOINT.
func TestS3Contract(t *testing.T) {
	ep := os.Getenv("SF_TEST_S3_ENDPOINT")
	if ep == "" {
		t.Skip("SF_TEST_S3_ENDPOINT not set (run `just go-test-s3`)")
	}
	host, secure, err := ParseS3Endpoint(ep, false)
	if err != nil {
		t.Fatal(err)
	}
	bucket := fmt.Sprintf("sf-test-%d", time.Now().UnixNano())
	s, err := NewS3(host, os.Getenv("SF_TEST_S3_ACCESS_KEY"), os.Getenv("SF_TEST_S3_SECRET_KEY"), bucket, secure)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
		t.Fatal(err)
	}
	corrupt := func(ns, d string, b []byte) {
		k, _ := s.key(ns, d)
		if _, err := s.client.PutObject(ctx, bucket, k, bytes.NewReader(b), int64(len(b)), minio.PutObjectOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	casContract(t, s, corrupt)
	filePutContract(t, s, s, corrupt)
}

// filePutContract: PutFile stores a file under the digest Put gives its bytes, is a no-op for
// an identical object and refuses to cover a corrupted one (SF-NFR-01 streamed artifacts).
func filePutContract(t *testing.T, fp FilePutter, s Store, corrupt func(ns, d string, b []byte)) {
	t.Helper()
	ctx := context.Background()
	body := bytes.Repeat([]byte("finding line\n"), 10000)
	src := filepath.Join(t.TempDir(), "findings.jsonl")
	if err := os.WriteFile(src, body, 0o600); err != nil {
		t.Fatal(err)
	}
	d, n, err := fp.PutFile(ctx, "sanitized", src)
	if err != nil || n != int64(len(body)) || d != Digest(body) {
		t.Fatalf("PutFile: %s %d %v", d, n, err)
	}
	got, err := s.Get(ctx, "sanitized", d)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("get after PutFile: %v", err)
	}
	if d2, _, err := fp.PutFile(ctx, "sanitized", src); err != nil || d2 != d {
		t.Fatalf("repeated PutFile: %s %v", d2, err)
	}
	corrupt("sanitized", d, []byte("tampered"))
	if _, _, err := fp.PutFile(ctx, "sanitized", src); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("PutFile over a corrupted object: %v", err)
	}
}

func TestParseS3Endpoint(t *testing.T) {
	for _, c := range []struct {
		in       string
		insecure bool
		host     string
		secure   bool
		ok       bool
	}{
		{"s3.example.test", false, "s3.example.test", true, true},
		{"minio:9000", true, "minio:9000", false, true},
		{"https://s3.example.test", false, "s3.example.test", true, true},
		{"https://s3.example.test/", true, "s3.example.test", true, true},
		{"http://minio:9000", false, "minio:9000", false, true},
		{"s3.example.test/bucket", false, "", false, false},
		{"https://s3.example.test/bucket", false, "", false, false},
		{"ftp://s3.example.test", false, "", false, false},
		{"https://user:pw@s3.example.test", false, "", false, false},
		{"", false, "", false, false},
	} {
		h, sec, err := ParseS3Endpoint(c.in, c.insecure)
		if (err == nil) != c.ok || h != c.host || sec != c.secure {
			t.Errorf("ParseS3Endpoint(%q, %v) = %q %v %v", c.in, c.insecure, h, sec, err)
		}
	}
}
