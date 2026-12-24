package backupstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/stateforensics/stateforensics/internal/cas"
)

// targetContract is the behaviour every backup target shares (SF-NFR-18, SF-FR-38): put and
// get round trip, replace as a whole, Has, sorted listing of one level, delete, ErrNotFound
// and names that cannot escape the target. damage replaces an object's bytes behind the
// target's back; nil when the target records no checksum.
func targetContract(t *testing.T, tg Target, damage func(name string, b []byte)) {
	t.Helper()
	ctx := context.Background()
	if err := tg.Put(ctx, "sf-backup-1.json", []byte("snapshot one")); err != nil {
		t.Fatal(err)
	}
	if b, err := tg.Get(ctx, "sf-backup-1.json"); err != nil || string(b) != "snapshot one" {
		t.Fatalf("get: %q %v", b, err)
	}
	if err := tg.Put(ctx, "sf-backup-1.json", []byte("snapshot one, replaced")); err != nil {
		t.Fatal(err)
	}
	if b, _ := tg.Get(ctx, "sf-backup-1.json"); string(b) != "snapshot one, replaced" {
		t.Fatalf("replace: %q", b)
	}
	for _, n := range []string{"sf-backup-0.cas", "cas/sanitized/ab01", "cas/sanitized/ab00", "cas/restricted/cd"} {
		if err := tg.Put(ctx, n, []byte(n)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := tg.List(ctx, ""); err != nil || !reflect.DeepEqual(got, []string{"sf-backup-0.cas", "sf-backup-1.json"}) {
		t.Fatalf("top-level list: %v %v", got, err)
	}
	if got, err := tg.List(ctx, "cas/sanitized"); err != nil || !reflect.DeepEqual(got, []string{"cas/sanitized/ab00", "cas/sanitized/ab01"}) {
		t.Fatalf("namespace list: %v %v", got, err)
	}
	if got, err := tg.List(ctx, "cas/bundles"); err != nil || len(got) != 0 {
		t.Fatalf("empty list: %v %v", got, err)
	}
	if ok, err := tg.Has(ctx, "cas/restricted/cd"); err != nil || !ok {
		t.Fatalf("has: %v %v", ok, err)
	}
	if ok, err := tg.Has(ctx, "cas/restricted/missing"); err != nil || ok {
		t.Fatalf("has missing: %v %v", ok, err)
	}
	if _, err := tg.Get(ctx, "cas/restricted/missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing object: want ErrNotFound, got %v", err)
	}
	if err := tg.Delete(ctx, "cas/restricted/cd"); err != nil {
		t.Fatal(err)
	}
	if err := tg.Delete(ctx, "cas/restricted/cd"); err != nil {
		t.Fatalf("deleting a missing object: %v", err)
	}
	if _, err := tg.Get(ctx, "cas/restricted/cd"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted object: %v", err)
	}
	for _, bad := range []string{"", "../escape", "a/../b", "/abs", ".hidden", "a//b", "a b", "a\\b"} {
		if err := tg.Put(ctx, bad, []byte("x")); err == nil {
			t.Fatalf("name %q must be refused", bad)
		}
	}
	if damage != nil {
		damage("sf-backup-0.cas", []byte("tampered manifest"))
		if _, err := tg.Get(ctx, "sf-backup-0.cas"); !errors.Is(err, ErrChecksum) {
			t.Fatalf("damaged object: want ErrChecksum, got %v", err)
		}
	}
}

func TestDirContract(t *testing.T) {
	root := t.TempDir()
	targetContract(t, Dir{Root: root}, nil)
	// Temporary files and subdirectories are not listed.
	if err := os.WriteFile(filepath.Join(root, ".tmp-123"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Dir{Root: root}.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range got {
		if strings.HasPrefix(n, ".") || n == "cas" {
			t.Fatalf("listed %q", n)
		}
	}
	if (Dir{Root: root}).Location("cas/sanitized/ab") != filepath.Join(root, "cas", "sanitized", "ab") {
		t.Fatal("location")
	}
}

func TestValidName(t *testing.T) {
	for _, ok := range []string{"sf-backup-20261224T120000.000000000Z.json", "cas/sanitized/0123abcdef"} {
		if err := ValidName(ok); err != nil {
			t.Fatalf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "..", "a/..", "a/./b", "a?b", "a:b"} {
		if ValidName(bad) == nil {
			t.Fatalf("%q must be invalid", bad)
		}
	}
}

func TestNewS3RefusesBadPrefix(t *testing.T) {
	if _, err := NewS3("minio:9000", "k", "s", "bucket", "../x", false); err == nil {
		t.Fatal("prefix with .. must be refused")
	}
	if _, err := NewS3("minio:9000", "k", "s", "", "", false); err == nil {
		t.Fatal("empty bucket must be refused")
	}
	s, err := NewS3("minio:9000", "k", "s", "bucket", "/team-a/backups/", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Location("sf-backup-1.json"); got != "s3://bucket/team-a/backups/sf-backup-1.json" {
		t.Fatalf("location %q", got)
	}
}

// TestS3BackupContract runs the target contract against an S3-compatible store (MinIO in
// `just go-test-s3`), including the upload checksum and a damaged object. It is skipped
// without SF_TEST_S3_ENDPOINT.
func TestS3BackupContract(t *testing.T) {
	ep := os.Getenv("SF_TEST_S3_ENDPOINT")
	if ep == "" {
		t.Skip("SF_TEST_S3_ENDPOINT not set (run `just go-test-s3`)")
	}
	host, secure, err := cas.ParseS3Endpoint(ep, false)
	if err != nil {
		t.Fatal(err)
	}
	bucket := fmt.Sprintf("sf-backup-test-%d", time.Now().UnixNano())
	s, err := NewS3(host, os.Getenv("SF_TEST_S3_ACCESS_KEY"), os.Getenv("SF_TEST_S3_SECRET_KEY"), bucket, "team/backups", secure)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket on an existing bucket: %v", err)
	}
	targetContract(t, s, func(name string, b []byte) {
		k, _ := s.key(name)
		// Replaced bytes keep the old checksum metadata: what a damaged or swapped object
		// looks like to a reader.
		st, err := s.client.StatObject(ctx, bucket, k, minio.StatObjectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.client.PutObject(ctx, bucket, k, bytes.NewReader(b), int64(len(b)), minio.PutObjectOptions{UserMetadata: map[string]string{checksumMeta: recordedSum(st)}}); err != nil {
			t.Fatal(err)
		}
	})
	// An object written without a checksum (by another tool) is refused as well.
	if _, err := s.client.PutObject(ctx, bucket, "team/backups/foreign", bytes.NewReader([]byte("x")), 1, minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "foreign"); !errors.Is(err, ErrChecksum) {
		t.Fatalf("object without checksum: %v", err)
	}
	// Objects outside the prefix are invisible.
	if _, err := s.client.PutObject(ctx, bucket, "other/sf-backup-9.json", bytes.NewReader([]byte("x")), 1, minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.List(ctx, ""); len(got) != 3 { // sf-backup-0.cas, sf-backup-1.json, foreign
		t.Fatalf("prefix isolation: %v", got)
	}
}
