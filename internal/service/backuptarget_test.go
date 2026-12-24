package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/stateforensics/stateforensics/internal/backupstore"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// plainSvc is a service on a fresh file store and FS CAS that signs audit anchors with seed
// (the engine derives the signing key).
func plainSvc(t *testing.T, seed string) *service.Service {
	t.Helper()
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	dir := t.TempDir()
	st, err := storage.NewFileStore(filepath.Join(dir, "meta"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return service.New(st, cas.FS{Root: filepath.Join(dir, "cas")}, engine.New(), service.Config{DataDir: dir, SigningKey: seed})
}

// checkTargetBackupRestore (SF-NFR-18, SF-FR-38): scheduled backups written to a backup
// target rotate (objects no kept backup lists leave the target), restore into a fresh
// deployment brings back metadata and evidence with a verified, anchored audit chain, and a
// damaged object in the target fails the restore before any metadata is replaced.
// damage overwrites one backup object's bytes in the target.
func checkTargetBackupRestore(t *testing.T, tg backupstore.Target, damage func(name string, b []byte)) {
	t.Helper()
	ctx := context.Background()
	seed, _ := testKeyPair(t)
	src := plainSvc(t, seed)
	src.Cfg.BackupTarget, src.Cfg.BackupKeep = tg, 2
	t0 := time.Now().UTC()
	at := func(min int) { src.Now = func() time.Time { return t0.Add(time.Duration(min) * time.Minute) } }
	objA := m(src.CAS.Put(ctx, "sanitized", []byte("synthetic object a")))
	at(10)
	first := m(src.ScheduledBackup(ctx))
	if first.Objects != 1 || first.Copied != 1 || first.Path != tg.Location(first.Name) {
		t.Fatalf("first backup: %+v", first)
	}
	if err := src.CAS.Delete(ctx, "sanitized", objA); err != nil { // evidence expired
		t.Fatal(err)
	}
	objB := m(src.CAS.Put(ctx, "restricted", []byte("synthetic object b")))
	kept := m(src.CreateProject(as("alice"), service.CreateProject{Name: "in-backup"}))
	at(20)
	m(src.ScheduledBackup(ctx))
	at(30)
	third := m(src.ScheduledBackup(ctx))
	names := m(service.ListBackups(ctx, tg))
	if third.Removed != 1 || len(names) != 2 || names[1] != third.Name {
		t.Fatalf("rotation: %+v %v", third, names)
	}
	objName := func(ns, d string) string { return "cas/" + ns + "/" + d[len("sha256:"):] }
	if ok, _ := tg.Has(ctx, objName("sanitized", objA)); ok {
		t.Fatal("an object no kept backup lists must leave the target")
	}
	if ok, _ := tg.Has(ctx, objName("restricted", objB)); !ok {
		t.Fatal("an object a kept backup lists must stay")
	}
	m(src.CreateProject(as("alice"), service.CreateProject{Name: "after-backup"}))

	dst := plainSvc(t, seed)
	if _, err := dst.RestoreScheduledBackupFrom(as("alice"), tg, third.Name); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin restore: %v", err)
	}
	if _, err := dst.RestoreScheduledBackupFrom(admin(), tg, "../"+third.Name); code(err) != service.CodeInvalidInput {
		t.Fatalf("restore of a name outside the target: %v", err)
	}
	n, err := dst.RestoreScheduledBackupFrom(admin(), tg, third.Name)
	if err != nil || n != 1 {
		t.Fatalf("restore: %d %v", n, err)
	}
	if b, err := dst.CAS.Get(ctx, "restricted", objB); err != nil || string(b) != "synthetic object b" {
		t.Fatalf("evidence object not restored: %q %v", b, err)
	}
	var pr domain.Project
	if err := dst.Store.Get(ctx, storage.KProject, kept.ID, kept.ID, &pr); err != nil {
		t.Fatalf("project in the backup must be restored: %v", err)
	}
	rep := m(dst.VerifyAudit(ctx))
	if !rep.OK || rep.Anchors == 0 {
		t.Fatalf("restored audit chain must verify with its signed anchors: %+v", rep)
	}

	damage(objName("restricted", objB), []byte("tampered evidence"))
	fresh := plainSvc(t, seed)
	if _, err := fresh.RestoreScheduledBackupFrom(admin(), tg, third.Name); err == nil {
		t.Fatal("a damaged backup object must fail the restore")
	}
	if err := fresh.Store.Get(ctx, storage.KProject, kept.ID, kept.ID, &pr); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("a failed restore must not replace metadata: %v", err)
	}
}

func TestScheduledBackupToTargetRestores(t *testing.T) {
	root := t.TempDir()
	checkTargetBackupRestore(t, backupstore.Dir{Root: root}, func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	})
}

// TestS3ScheduledBackupRestore runs the backup target check against an S3-compatible bucket
// (MinIO in `just go-test-s3`); the damaged object fails its upload checksum. It is skipped
// without SF_TEST_S3_ENDPOINT.
func TestS3ScheduledBackupRestore(t *testing.T) {
	ep := os.Getenv("SF_TEST_S3_ENDPOINT")
	if ep == "" {
		t.Skip("SF_TEST_S3_ENDPOINT not set (run `just go-test-s3`)")
	}
	host, secure, err := cas.ParseS3Endpoint(ep, false)
	if err != nil {
		t.Fatal(err)
	}
	ak, sk := os.Getenv("SF_TEST_S3_ACCESS_KEY"), os.Getenv("SF_TEST_S3_SECRET_KEY")
	bucket := fmt.Sprintf("sf-svc-backup-%d", time.Now().UnixNano())
	tg, err := backupstore.NewS3(host, ak, sk, bucket, "deployment-a", secure)
	if err != nil {
		t.Fatal(err)
	}
	if err := tg.EnsureBucket(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The damage goes through a plain S3 client: other bytes under the key, with the
	// checksum metadata the original upload recorded.
	raw, err := minio.New(host, &minio.Options{Creds: credentials.NewStaticV4(ak, sk, ""), Secure: secure})
	if err != nil {
		t.Fatal(err)
	}
	checkTargetBackupRestore(t, tg, func(name string, b []byte) {
		ctx := context.Background()
		k := "deployment-a/" + name
		st, err := raw.StatObject(ctx, bucket, k, minio.StatObjectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.PutObject(ctx, bucket, k, bytes.NewReader(b), int64(len(b)), minio.PutObjectOptions{UserMetadata: st.UserMetadata}); err != nil {
			t.Fatal(err)
		}
	})
}
