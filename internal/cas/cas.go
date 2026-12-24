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
	"hash"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

var ErrNotFound = errors.New("object not found")

type Store interface {
	Put(ctx context.Context, ns string, b []byte) (string, error)
	Get(ctx context.Context, ns, digest string) ([]byte, error)
	Delete(ctx context.Context, ns, digest string) error
}

// Lister enumerates the digests stored in a namespace (backups copy every object).
type Lister interface {
	List(ctx context.Context, ns string, fn func(digest string) error) error
}

// FilePutter stores the content of a file without reading it into memory: an artifact of a
// large run (every finding of a million entities) is streamed (SF-NFR-01). Same semantics
// as Put: the digest is the content's, an identical object makes it a no-op and different
// bytes under the digest are ErrCorrupt.
type FilePutter interface {
	PutFile(ctx context.Context, ns, path string) (digest string, size int64, err error)
}

// fileDigest hashes a file by streaming it.
func fileDigest(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), n, nil
}

// Namespaces are the CAS namespaces, in backup order.
var Namespaces = []string{"sanitized", "restricted", "bundles"}

// ErrCorrupt reports an object whose stored bytes do not hash to its digest. A put never
// overwrites such an object: the store must be repaired from a verified backup.
var ErrCorrupt = errors.New("CAS corruption: stored object does not match its digest")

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
			return "", ErrCorrupt
		}
		return d, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	// A unique temporary name per writer: concurrent puts of the same bytes (deterministic
	// artifacts) must not write into one shared temp file. Every writer renames a complete
	// file with identical content into place.
	tmp, err := os.CreateTemp(filepath.Dir(p), ".put-*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	return d, settle(tmp.Name(), p, b)
}

// settle moves a complete temporary file into place. On Windows a rename onto an object
// another writer is moving into place or reading at that moment fails with "access
// denied"; an object that is already there with the same bytes is the success the caller
// wanted (content addressing), so that is not an error.
func settle(tmp, p string, b []byte) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		if err = os.Rename(tmp, p); err == nil {
			return nil
		}
		if cur, rerr := os.ReadFile(p); rerr == nil {
			if !bytes.Equal(cur, b) {
				return ErrCorrupt
			}
			return nil
		}
		time.Sleep(time.Duration(attempt+1) * 10 * time.Millisecond)
	}
	return err
}

// PutFile is Put of a file's content, copied in a stream.
func (f FS) PutFile(_ context.Context, ns, src string) (string, int64, error) {
	d, n, err := fileDigest(src)
	if err != nil {
		return "", 0, err
	}
	p, err := f.path(ns, d)
	if err != nil {
		return "", 0, err
	}
	if _, err := os.Stat(p); err == nil {
		cur, _, err := fileDigest(p)
		if err != nil {
			return "", 0, err
		}
		if cur != d {
			return "", 0, ErrCorrupt
		}
		return d, n, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", 0, err
	}
	in, err := os.Open(src)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(p), ".put-*.tmp")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), in); err != nil {
		tmp.Close()
		return "", 0, err
	}
	// The file changed while it was copied: what was copied is not the hashed content.
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != d {
		tmp.Close()
		return "", 0, fmt.Errorf("%s changed while it was stored", filepath.Base(src))
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", 0, err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, err
	}
	return d, n, os.Rename(tmp.Name(), p)
}

// Open streams a stored object; reading it to the end fails with ErrCorrupt when the bytes
// do not hash to the digest.
func (f FS) Open(_ context.Context, ns, d string) (io.ReadCloser, error) {
	p, err := f.path(ns, d)
	if err != nil {
		return nil, err
	}
	fh, err := os.Open(p)
	if os.IsNotExist(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &verifyingReader{f: fh, h: sha256.New(), want: d}, nil
}

type verifyingReader struct {
	f    *os.File
	h    hash.Hash
	want string
}

func (v *verifyingReader) Read(p []byte) (int, error) {
	n, err := v.f.Read(p)
	v.h.Write(p[:n])
	if err == io.EOF && "sha256:"+hex.EncodeToString(v.h.Sum(nil)) != v.want {
		return n, ErrCorrupt
	}
	return n, err
}

func (v *verifyingReader) Close() error { return v.f.Close() }

// List walks a namespace directory (temporary files are skipped).
func (f FS) List(_ context.Context, ns string, fn func(digest string) error) error {
	if err := validNS(ns); err != nil {
		return err
	}
	root := filepath.Join(f.Root, ns)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		h := strings.ReplaceAll(filepath.ToSlash(rel), "/", "")
		if _, err := hexOf(h); err != nil {
			return nil //nolint:nilerr // not an object (temporary file)
		}
		return fn("sha256:" + h)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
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
		return nil, ErrCorrupt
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

// ParseS3Endpoint turns SF_S3_ENDPOINT into the host[:port] the S3 client expects and
// whether to use TLS. It accepts "host[:port]" (TLS unless insecure is set) and
// "https://host[:port]" or "http://host[:port]" (the scheme decides); a path, query, user
// info or another scheme is refused with a message naming the expected form.
func ParseS3Endpoint(endpoint string, insecure bool) (string, bool, error) {
	ep := strings.TrimSpace(endpoint)
	hint := "SF_S3_ENDPOINT must be host[:port] or https://host[:port] (no path; the bucket is SF_S3_BUCKET)"
	if ep == "" {
		return "", false, errors.New(hint)
	}
	if !strings.Contains(ep, "://") {
		if strings.ContainsAny(ep, "/?#@") {
			return "", false, fmt.Errorf("invalid S3 endpoint %q: %s", endpoint, hint)
		}
		return ep, !insecure, nil
	}
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", false, fmt.Errorf("invalid S3 endpoint %q: %s", endpoint, hint)
	}
	switch u.Scheme {
	case "https":
		return u.Host, true, nil
	case "http":
		return u.Host, false, nil
	}
	return "", false, fmt.Errorf("invalid S3 endpoint scheme %q: %s", u.Scheme, hint)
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

// Put stores b under its digest. An existing object is never overwritten: identical bytes
// make the put a no-op, different bytes under the digest are corruption (ErrCorrupt).
func (s *S3) Put(ctx context.Context, ns string, b []byte) (string, error) {
	d := Digest(b)
	k, err := s.key(ns, d)
	if err != nil {
		return "", err
	}
	cur, err := s.Get(ctx, ns, d)
	switch {
	case err == nil:
		if !bytes.Equal(cur, b) {
			return "", ErrCorrupt
		}
		return d, nil
	case errors.Is(err, ErrCorrupt):
		return "", err
	case !errors.Is(err, ErrNotFound):
		return "", err
	}
	_, err = s.client.PutObject(ctx, s.bucket, k, bytes.NewReader(b), int64(len(b)), minio.PutObjectOptions{ContentType: "application/octet-stream"})
	return d, err
}

// PutFile is Put of a file's content, uploaded in a stream.
func (s *S3) PutFile(ctx context.Context, ns, src string) (string, int64, error) {
	d, n, err := fileDigest(src)
	if err != nil {
		return "", 0, err
	}
	k, err := s.key(ns, d)
	if err != nil {
		return "", 0, err
	}
	// An existing object that reads back under its digest holds the same bytes.
	_, err = s.Get(ctx, ns, d)
	switch {
	case err == nil:
		return d, n, nil
	case !errors.Is(err, ErrNotFound):
		return "", 0, err
	}
	f, err := os.Open(src)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	_, err = s.client.PutObject(ctx, s.bucket, k, f, n, minio.PutObjectOptions{ContentType: "application/octet-stream"})
	return d, n, err
}

// List enumerates the objects of a namespace.
func (s *S3) List(ctx context.Context, ns string, fn func(digest string) error) error {
	if err := validNS(ns); err != nil {
		return err
	}
	for o := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: ns + "/", Recursive: true}) {
		if o.Err != nil {
			return o.Err
		}
		h := strings.ReplaceAll(strings.TrimPrefix(o.Key, ns+"/"), "/", "")
		if _, err := hexOf(h); err != nil {
			continue
		}
		if err := fn("sha256:" + h); err != nil {
			return err
		}
	}
	return nil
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
		return nil, ErrCorrupt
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
