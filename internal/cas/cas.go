// Package cas stores immutable evidence objects by SHA-256 (spec §6 "immutable CAS").
// Raw/restricted and sanitized objects live in separate namespaces; metadata (class,
// expiry, ACL) is in the metadata store, never in object names.
package cas

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

var ErrNotFound = errors.New("object not found")

type Store interface {
	Put(ctx context.Context, ns string, b []byte) (string, error)
	Get(ctx context.Context, ns, digest string) ([]byte, error)
	Delete(ctx context.Context, ns, digest string) error
}

func Digest(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

func validNS(ns string) error {
	if ns != "sanitized" && ns != "restricted" && ns != "bundles" {
		return fmt.Errorf("invalid namespace %q", ns)
	}
	return nil
}

func hexOf(d string) (string, error) {
	h := strings.TrimPrefix(d, "sha256:")
	if len(h) != 64 {
		return "", errors.New("invalid digest")
	}
	if _, err := hex.DecodeString(h); err != nil || strings.ToLower(h) != h {
		return "", errors.New("invalid digest")
	}
	return h, nil
}

// FS is a local filesystem CAS.
type FS struct{ Root string }

func (f FS) path(ns, d string) (string, error) {
	if err := validNS(ns); err != nil {
		return "", err
	}
	h, err := hexOf(d)
	if err != nil {
		return "", err
	}
	return filepath.Join(f.Root, ns, h[:2], h[2:]), nil
}

func (f FS) Put(_ context.Context, ns string, b []byte) (string, error) {
	d := Digest(b)
	p, err := f.path(ns, d)
	if err != nil {
		return "", err
	}
	if cur, err := os.ReadFile(p); err == nil {
		if !bytes.Equal(cur, b) {
			return "", errors.New("CAS corruption: existing object differs")
		}
		return d, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return "", err
	}
	return d, os.Rename(tmp, p)
}

func (f FS) Get(_ context.Context, ns, d string) ([]byte, error) {
	p, err := f.path(ns, d)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if Digest(b) != d {
		return nil, errors.New("CAS integrity failure")
	}
	return b, nil
}

func (f FS) Delete(_ context.Context, ns, d string) error {
	p, err := f.path(ns, d)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// S3 is an S3-compatible CAS for team profiles (private bucket; browsers never get credentials).
type S3 struct {
	client *minio.Client
	bucket string
}

func NewS3(endpoint, accessKey, secretKey, bucket string, secure bool) (*S3, error) {
	c, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(accessKey, secretKey, ""), Secure: secure})
	if err != nil {
		return nil, err
	}
	return &S3{client: c, bucket: bucket}, nil
}

func (s *S3) key(ns, d string) (string, error) {
	if err := validNS(ns); err != nil {
		return "", err
	}
	h, err := hexOf(d)
	if err != nil {
		return "", err
	}
	return ns + "/" + h[:2] + "/" + h[2:], nil
}

func (s *S3) Put(ctx context.Context, ns string, b []byte) (string, error) {
	d := Digest(b)
	k, err := s.key(ns, d)
	if err != nil {
		return "", err
	}
	_, err = s.client.PutObject(ctx, s.bucket, k, bytes.NewReader(b), int64(len(b)), minio.PutObjectOptions{ContentType: "application/octet-stream"})
	return d, err
}

func (s *S3) Get(ctx context.Context, ns, d string) ([]byte, error) {
	k, err := s.key(ns, d)
	if err != nil {
		return nil, err
	}
	o, err := s.client.GetObject(ctx, s.bucket, k, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer o.Close()
	b, err := io.ReadAll(o)
	if err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if Digest(b) != d {
		return nil, errors.New("CAS integrity failure")
	}
	return b, nil
}

func (s *S3) Delete(ctx context.Context, ns, d string) error {
	k, err := s.key(ns, d)
	if err != nil {
		return err
	}
	return s.client.RemoveObject(ctx, s.bucket, k, minio.RemoveObjectOptions{})
}
