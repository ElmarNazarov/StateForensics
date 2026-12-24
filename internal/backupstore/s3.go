package backupstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// checksumMeta is the user metadata key that carries the SHA-256 of an object's bytes.
const checksumMeta = "Sf-Sha256"

// S3 keeps backup objects in an S3-compatible bucket under an optional key prefix. Every
// object is uploaded with Content-MD5 (the store rejects bytes damaged in transit) and its
// SHA-256 in user metadata; Put reads the object's size and checksum back, and Get refuses
// bytes that do not match the recorded SHA-256 (ErrChecksum).
type S3 struct {
	client *minio.Client
	bucket string
	prefix string
}

// NewS3 connects to endpoint (host[:port], see cas.ParseS3Endpoint) with static
// credentials. prefix ("" or a valid object name) is prepended to every object key.
func NewS3(endpoint, accessKey, secretKey, bucket, prefix string, secure bool) (*S3, error) {
	prefix = strings.Trim(prefix, "/")
	if err := validDir(prefix); err != nil {
		return nil, fmt.Errorf("backup key prefix: %w", err)
	}
	if bucket == "" {
		return nil, errors.New("backup bucket name is empty")
	}
	c, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(accessKey, secretKey, ""), Secure: secure})
	if err != nil {
		return nil, err
	}
	return &S3{client: c, bucket: bucket, prefix: prefix}, nil
}

// EnsureBucket creates the bucket when it does not exist yet.
func (s *S3) EnsureBucket(ctx context.Context) error {
	ok, err := s.client.BucketExists(ctx, s.bucket)
	if err != nil || ok {
		return err
	}
	return s.client.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{})
}

func (s *S3) key(name string) (string, error) {
	if err := ValidName(name); err != nil {
		return "", err
	}
	return join(s.prefix, name), nil
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (s *S3) Put(ctx context.Context, name string, b []byte) error {
	k, err := s.key(name)
	if err != nil {
		return err
	}
	want := sum(b)
	_, err = s.client.PutObject(ctx, s.bucket, k, bytes.NewReader(b), int64(len(b)), minio.PutObjectOptions{
		ContentType:    "application/octet-stream",
		SendContentMd5: true,
		UserMetadata:   map[string]string{checksumMeta: want},
	})
	if err != nil {
		return fmt.Errorf("upload %s: %w", s.Location(name), err)
	}
	st, err := s.client.StatObject(ctx, s.bucket, k, minio.StatObjectOptions{})
	if err != nil {
		return fmt.Errorf("check upload %s: %w", s.Location(name), err)
	}
	if st.Size != int64(len(b)) || recordedSum(st) != want {
		return fmt.Errorf("upload %s: %w", s.Location(name), ErrChecksum)
	}
	return nil
}

// recordedSum returns the SHA-256 recorded in an object's user metadata ("" when absent).
func recordedSum(o minio.ObjectInfo) string {
	for k, v := range o.UserMetadata {
		if strings.EqualFold(k, checksumMeta) || strings.EqualFold(k, "X-Amz-Meta-"+checksumMeta) {
			return v
		}
	}
	return o.Metadata.Get("X-Amz-Meta-" + checksumMeta)
}

func notFound(err error) bool {
	code := minio.ToErrorResponse(err).Code
	return code == "NoSuchKey" || code == "NotFound"
}

func (s *S3) Get(ctx context.Context, name string) ([]byte, error) {
	k, err := s.key(name)
	if err != nil {
		return nil, err
	}
	o, err := s.client.GetObject(ctx, s.bucket, k, minio.GetObjectOptions{})
	if err != nil {
		if notFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	defer o.Close()
	st, err := o.Stat()
	if err != nil {
		if notFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	b, err := io.ReadAll(o)
	if err != nil {
		if notFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if want := recordedSum(st); want == "" || want != sum(b) {
		return nil, fmt.Errorf("%s: %w", s.Location(name), ErrChecksum)
	}
	return b, nil
}

func (s *S3) Has(ctx context.Context, name string) (bool, error) {
	k, err := s.key(name)
	if err != nil {
		return false, err
	}
	if _, err := s.client.StatObject(ctx, s.bucket, k, minio.StatObjectOptions{}); err != nil {
		if notFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *S3) List(ctx context.Context, dir string) ([]string, error) {
	if err := validDir(dir); err != nil {
		return nil, err
	}
	p := s.prefix
	if dir != "" {
		p = join(p, dir)
	}
	if p != "" {
		p += "/"
	}
	var out []string
	for o := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: p}) {
		if o.Err != nil {
			return nil, o.Err
		}
		base := strings.TrimPrefix(o.Key, p)
		if strings.Contains(base, "/") || validSegment(base) != nil {
			continue // a common prefix ("directory") or a foreign key
		}
		out = append(out, join(dir, base))
	}
	sort.Strings(out)
	return out, nil
}

func (s *S3) Delete(ctx context.Context, name string) error {
	k, err := s.key(name)
	if err != nil {
		return err
	}
	return s.client.RemoveObject(ctx, s.bucket, k, minio.RemoveObjectOptions{})
}

func (s *S3) Location(name string) string {
	return "s3://" + s.bucket + "/" + join(s.prefix, name)
}
