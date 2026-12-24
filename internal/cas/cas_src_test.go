package cas

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// srcS3 is an in-memory fake of the S3 API subset the CAS uses (bucket location, get, put,
// delete, list v2), so the S3 store runs the shared CAS contract without a live server.
type srcS3 struct {
	mu      sync.Mutex
	bucket  string
	objects map[string][]byte
	failGet int // HTTP status for every object GET (0 = normal)
	puts    int
}

func (f *srcS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, _ := strings.Cut(path, "/")
	if bucket != f.bucket {
		srcS3Error(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && key == "" && r.URL.Query().Has("location"):
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">us-east-1</LocationConstraint>`)
	case r.Method == http.MethodGet && key == "":
		prefix := r.URL.Query().Get("prefix")
		type content struct {
			Key  string
			Size int
		}
		res := struct {
			XMLName     xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
			Name        string
			Prefix      string
			KeyCount    int
			MaxKeys     int
			IsTruncated bool
			Contents    []content
		}{Name: f.bucket, Prefix: prefix, MaxKeys: 1000}
		keys := make([]string, 0, len(f.objects))
		for k := range f.objects {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			res.Contents = append(res.Contents, content{Key: k, Size: len(f.objects[k])})
		}
		res.KeyCount = len(keys)
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(res)
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		if f.failGet != 0 {
			srcS3Error(w, f.failGet, "AccessDenied")
			return
		}
		b, ok := f.objects[key]
		if !ok {
			srcS3Error(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Header().Set("ETag", `"0123456789abcdef0123456789abcdef"`)
		w.Header().Set("Last-Modified", "Thu, 24 Dec 2026 00:00:00 GMT")
		if r.Method == http.MethodGet {
			_, _ = w.Write(b)
		}
	case r.Method == http.MethodPut:
		body, err := srcReadS3Body(r)
		if err != nil {
			srcS3Error(w, http.StatusBadRequest, "IncompleteBody")
			return
		}
		f.objects[key] = body
		f.puts++
		w.Header().Set("ETag", `"0123456789abcdef0123456789abcdef"`)
	case r.Method == http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		srcS3Error(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

// srcReadS3Body decodes a plain or aws-chunked (streaming signature) upload body.
func srcReadS3Body(r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") && !strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") {
		return raw, nil
	}
	var out bytes.Buffer
	br := bufio.NewReader(bytes.NewReader(raw))
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		sizeHex, _, _ := strings.Cut(strings.TrimSpace(line), ";")
		n, err := strconv.ParseInt(sizeHex, 16, 64)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return out.Bytes(), nil
		}
		if _, err := io.CopyN(&out, br, n); err != nil {
			return nil, err
		}
		if _, err := br.ReadString('\n'); err != nil {
			return nil, err
		}
	}
}

func srcS3Error(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>`+code+`</Code><Message>synthetic</Message></Error>`)
}

func srcNewS3(t *testing.T) (*srcS3, *S3) {
	t.Helper()
	f := &srcS3{bucket: "sf-src-cas", objects: map[string][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	host, secure, err := ParseS3Endpoint(srv.URL, false)
	if err != nil || secure {
		t.Fatalf("endpoint %s: %v", srv.URL, err)
	}
	s, err := NewS3(host, "synthetic-access", "synthetic-secret", f.bucket, secure)
	if err != nil {
		t.Fatal(err)
	}
	return f, s
}

// §17.4: the S3 store satisfies the shared CAS contract (idempotent puts, separate
// namespaces, verified reads, no overwrite of corrupt objects, delete, listing).
func TestSrcS3ContractAgainstFake(t *testing.T) {
	f, s := srcNewS3(t)
	casContract(t, s, func(ns, d string, b []byte) {
		k, err := s.key(ns, d)
		if err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.objects[k] = append([]byte(nil), b...)
		f.mu.Unlock()
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.objects {
		if !strings.HasPrefix(k, "sanitized/") && !strings.HasPrefix(k, "restricted/") && !strings.HasPrefix(k, "bundles/") {
			t.Fatalf("object outside the namespaces: %s", k)
		}
	}
}

// S3 listing skips keys that are not objects, stops on a callback error, and invalid
// namespaces or digests are refused before any request; server errors are not hidden as
// "not found".
func TestSrcS3ListAndErrorPaths(t *testing.T) {
	f, s := srcNewS3(t)
	ctx := context.Background()
	d, err := s.Put(ctx, "restricted", []byte("raw evidence"))
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.objects["restricted/zz/not-an-object"] = []byte("x")
	f.mu.Unlock()
	var got []string
	if err := s.List(ctx, "restricted", func(x string) error { got = append(got, x); return nil }); err != nil || len(got) != 1 || got[0] != d {
		t.Fatalf("list: %v %v", got, err)
	}
	stop := errors.New("stop")
	if err := s.List(ctx, "restricted", func(string) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("callback error must stop the listing: %v", err)
	}
	if err := s.List(ctx, "public", func(string) error { return nil }); err == nil {
		t.Fatal("invalid namespace listed")
	}
	if _, err := s.Get(ctx, "sanitized", "sha256:XYZ"); err == nil {
		t.Fatal("invalid digest")
	}
	if err := s.Delete(ctx, "public", d); err == nil {
		t.Fatal("invalid namespace deleted")
	}
	f.mu.Lock()
	f.failGet = http.StatusForbidden
	puts := f.puts
	f.mu.Unlock()
	if _, err := s.Get(ctx, "restricted", d); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("server error must not read as not found: %v", err)
	}
	if _, err := s.Put(ctx, "restricted", []byte("other evidence")); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("put must not write when the existence check failed: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.puts != puts {
		t.Fatal("an object was written although its existence could not be checked")
	}
	if _, err := NewS3("bad host/with path", "a", "b", "bkt", false); err == nil {
		t.Fatal("invalid endpoint accepted")
	}
}

// Filesystem CAS edge cases: invalid digests, unreadable or blocked paths, listing a missing
// namespace and skipping temporary files.
func TestSrcFSErrorPaths(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	f := FS{Root: root}
	if _, err := hexOf("sha256:" + strings.Repeat("A", 64)); err == nil {
		t.Fatal("upper-case digests are not canonical")
	}
	if _, err := hexOf("sha256:" + strings.Repeat("g", 64)); err == nil {
		t.Fatal("non-hex digest")
	}
	if err := f.List(ctx, "sanitized", func(string) error { t.Fatal("empty"); return nil }); err != nil {
		t.Fatalf("missing namespace lists nothing: %v", err)
	}
	if err := f.List(ctx, "../x", func(string) error { return nil }); err == nil {
		t.Fatal("invalid namespace listed")
	}
	if err := f.Delete(ctx, "sanitized", "sha256:nope"); err == nil {
		t.Fatal("invalid digest deleted")
	}
	d, err := f.Put(ctx, "sanitized", []byte("a"))
	if err != nil {
		t.Fatal(err)
	}
	h := d[7:]
	if err := os.WriteFile(filepath.Join(root, "sanitized", h[:2], ".put-1.tmp"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	stop := errors.New("stop")
	err = f.List(ctx, "sanitized", func(x string) error { got = append(got, x); return stop })
	if !errors.Is(err, stop) || len(got) != 1 || got[0] != d {
		t.Fatalf("list must skip temporary files and stop on error: %v %v", got, err)
	}
	// A directory where an object should be: reads and deletes fail, they are not "missing".
	dirObj := Digest([]byte("b"))
	dh := dirObj[7:]
	p := filepath.Join(root, "sanitized", dh[:2], dh[2:])
	if err := os.MkdirAll(filepath.Join(p, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Get(ctx, "sanitized", dirObj); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("unreadable object: %v", err)
	}
	if err := f.Delete(ctx, "sanitized", dirObj); err == nil {
		t.Fatal("deleting a non-empty directory must fail")
	}
	// The namespace path is blocked by a file: puts fail.
	blocked := FS{Root: filepath.Join(root, "file-root")}
	if err := os.WriteFile(blocked.Root, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := blocked.Put(ctx, "bundles", []byte("c")); err == nil {
		t.Fatal("put under a file must fail")
	}
}
