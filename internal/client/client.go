// Package client is a thin typed REST client for /v1, shared by the CLI (remote and local
// backends) and the MCP server. Problems are decoded into *service.Error so exit codes and
// tool errors use the stable error codes.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

type Client struct {
	Base  string
	Token string
	HTTP  *http.Client
}

func New(base, token string) *Client {
	// Requests carry the caller's W3C traceparent (CLI command span → API → jobs).
	return &Client{Base: strings.TrimRight(base, "/"), Token: token, HTTP: &http.Client{Timeout: 10 * time.Minute, Transport: telemetry.Transport(nil)}}
}

// handlerTransport serves requests directly from an in-process handler (local backend).
type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := &recorder{header: http.Header{}, code: 200}
	t.h.ServeHTTP(rec, r)
	return &http.Response{StatusCode: rec.code, Header: rec.header, Body: io.NopCloser(bytes.NewReader(rec.buf.Bytes())), Request: r, ContentLength: int64(rec.buf.Len())}, nil
}

type recorder struct {
	header http.Header
	buf    bytes.Buffer
	code   int
	wrote  bool
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.buf.Write(b)
}
func (r *recorder) WriteHeader(c int) {
	if !r.wrote {
		r.code = c
		r.wrote = true
	}
}
func (r *recorder) Flush() {}

// InProcess returns a client bound to a handler without opening a network listener.
func InProcess(h http.Handler, token string) *Client {
	return &Client{Base: "http://local", Token: token, HTTP: &http.Client{Transport: telemetry.Transport(handlerTransport{h})}}
}

// Do sends JSON (or raw bytes) and decodes JSON into out. Non-2xx → *service.Error.
func (c *Client) Do(ctx context.Context, method, path string, in, out any, hdr map[string]string) error {
	var rd io.Reader
	ct := "application/json"
	switch v := in.(type) {
	case nil:
	case []byte:
		rd, ct = bytes.NewReader(v), "application/octet-stream"
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return err
	}
	if rd != nil {
		req.Header.Set("Content-Type", ct)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return &service.Error{Code: service.CodeInternal, Status: 503, Message: "server unreachable: " + err.Error()}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var p struct {
			Code           string            `json:"code"`
			Detail         string            `json:"detail"`
			Fields         map[string]string `json:"fields"`
			RequestID      string            `json:"request_id"`
			CorrelationRef string            `json:"correlation_ref"`
		}
		_ = json.Unmarshal(body, &p)
		if p.Code == "" {
			p.Code, p.Detail = service.CodeInternal, fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		if p.RequestID == "" {
			p.RequestID = resp.Header.Get("X-Request-ID")
		}
		if p.CorrelationRef == "" {
			p.CorrelationRef = resp.Header.Get("X-Correlation-Ref")
		}
		return &service.Error{Code: p.Code, Status: resp.StatusCode, Message: p.Detail, Fields: p.Fields, RequestID: p.RequestID, CorrelationRef: p.CorrelationRef}
	}
	if out == nil {
		return nil
	}
	if bp, ok := out.(*[]byte); ok {
		*bp = body
		return nil
	}
	return json.Unmarshal(body, out)
}

func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.Do(ctx, http.MethodGet, path, nil, out, nil)
}

func (c *Client) Post(ctx context.Context, path string, in, out any) error {
	return c.Do(ctx, http.MethodPost, path, in, out, nil)
}

// PostIdem posts a job-creating request with an idempotency key.
func (c *Client) PostIdem(ctx context.Context, path string, in, out any, key string) error {
	h := map[string]string{}
	if key != "" {
		h["Idempotency-Key"] = key
	}
	return c.Do(ctx, http.MethodPost, path, in, out, h)
}

// P builds a project resource path. Every part is one path segment and is escaped, so a
// value that came from a user or a model ("x/approvals?", "../../projects/q") can never
// address another route: it stays a single segment of the intended one.
func P(project string, parts ...string) string {
	s := "/v1/projects/" + escapeSegment(project)
	for _, p := range parts {
		s += "/" + escapeSegment(p)
	}
	return s
}

// escapeSegment escapes one path segment; "." and ".." are percent-encoded too, so a proxy
// that normalises dot segments cannot turn them into a parent route.
func escapeSegment(p string) string {
	switch p {
	case ".":
		return "%2E"
	case "..":
		return "%2E%2E"
	}
	return url.PathEscape(p)
}

// Page is one page of a list resource. Next is an opaque cursor, empty on the last page.
type Page[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next,omitempty"`
}

// WithPage adds the paging parameters to a list path (limit 0 = server default).
func WithPage(path string, limit int, cursor string) string {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if len(q) == 0 {
		return path
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + q.Encode()
}

// GetPage reads one page of a list resource.
func GetPage[T any](ctx context.Context, c *Client, path string, limit int, cursor string) (Page[T], error) {
	var p Page[T]
	err := c.Get(ctx, WithPage(path, limit, cursor), &p)
	return p, err
}

// ListAll follows the cursors of a list resource and returns every item.
func ListAll[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	out := []T{}
	cursor := ""
	for {
		p, err := GetPage[T](ctx, c, path, 0, cursor)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Items...)
		if p.Next == "" || p.Next == cursor {
			return out, nil
		}
		cursor = p.Next
	}
}

type Job struct {
	ID        string          `json:"id"`
	ProjectID string          `json:"project_id"`
	Kind      string          `json:"kind"`
	State     string          `json:"state"`
	Result    json.RawMessage `json:"result"`
	Error     string          `json:"error"`
	ErrorCode string          `json:"error_code"`
}

// Wait polls a job until it is terminal.
func (c *Client) Wait(ctx context.Context, id string) (Job, error) {
	for {
		var j Job
		if err := c.Get(ctx, "/v1/jobs/"+url.PathEscape(id), &j); err != nil {
			return j, err
		}
		switch j.State {
		case "SUCCEEDED", "FAILED", "CANCELLED", "BLOCKED":
			return j, nil
		}
		select {
		case <-ctx.Done():
			return j, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}
