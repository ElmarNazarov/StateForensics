package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/service"
)

// apiclientRecorder captures what the server saw of one request.
type apiclientRecorder struct {
	method, path, query, ctype, auth, idem string
	body                                   []byte
}

func apiclientServer(t *testing.T, status int, reply string, hdr map[string]string, got *apiclientRecorder) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if got != nil {
			*got = apiclientRecorder{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Content-Type"), r.Header.Get("Authorization"), r.Header.Get("Idempotency-Key"), b}
		}
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Do sends JSON with the bearer token, raw bytes as octet-stream, and decodes into the
// requested output (JSON value, raw bytes, or nothing).
func TestApiclientDoEncodesRequestsAndDecodesReplies(t *testing.T) {
	ctx := context.Background()
	var got apiclientRecorder
	srv := apiclientServer(t, 200, `{"id":"job_1","state":"QUEUED"}`, nil, &got)
	c := New(srv.URL+"/", "sf_synthetic")
	if c.Base != srv.URL {
		t.Fatalf("base keeps a trailing slash: %q", c.Base)
	}
	var j Job
	if err := c.PostIdem(ctx, "/v1/x", map[string]any{"a": 1}, &j, "key-1"); err != nil {
		t.Fatal(err)
	}
	if j.ID != "job_1" || got.method != "POST" || got.ctype != "application/json" || got.auth != "Bearer sf_synthetic" || got.idem != "key-1" || string(got.body) != `{"a":1}` {
		t.Fatalf("job %+v request %+v", j, got)
	}
	if err := c.PostIdem(ctx, "/v1/x", nil, nil, ""); err != nil || got.idem != "" || got.ctype != "" {
		t.Fatalf("no key, no body: %v %+v", err, got)
	}
	var raw []byte
	if err := c.Do(ctx, "PUT", "/v1/raw", []byte("zip-bytes"), &raw, map[string]string{"X-Extra": "1"}); err != nil {
		t.Fatal(err)
	}
	if got.ctype != "application/octet-stream" || string(got.body) != "zip-bytes" || string(raw) != `{"id":"job_1","state":"QUEUED"}` {
		t.Fatalf("raw: %+v %q", got, raw)
	}
	anon := New(srv.URL, "")
	if err := anon.Get(ctx, "/v1/healthz", nil); err != nil || got.auth != "" {
		t.Fatalf("anonymous: %v %+v", err, got)
	}
	var bad struct{ ID int }
	if err := c.Get(ctx, "/v1/x", &bad); err == nil {
		t.Fatal("a reply that does not fit the output must be an error")
	}
	if err := c.Post(ctx, "/v1/x", map[string]any{"c": make(chan int)}, nil); err == nil {
		t.Fatal("an unencodable body must be an error")
	}
	if err := c.Get(ctx, "/v1/\x7f", nil); err == nil {
		t.Fatal("an invalid URL must be an error")
	}
}

// Errors: problems keep their code, fields and ids (falling back to the response headers);
// a non-problem error body is INTERNAL_ERROR with the HTTP status; an unreachable server is
// a 503 INTERNAL_ERROR.
func TestApiclientErrorsCarryStableCodes(t *testing.T) {
	ctx := context.Background()
	srv := apiclientServer(t, 409, `{"code":"CONFLICT","detail":"busy","fields":{"name":"taken"}}`, map[string]string{"X-Request-ID": "req_hdr", "X-Correlation-Ref": "corr_hdr"}, nil)
	err := New(srv.URL, "t").Get(ctx, "/v1/x", nil)
	var e *service.Error
	if !errors.As(err, &e) || e.Code != "CONFLICT" || e.Status != 409 || e.Message != "busy" || e.Fields["name"] != "taken" || e.RequestID != "req_hdr" || e.CorrelationRef != "corr_hdr" {
		t.Fatalf("problem: %#v", err)
	}
	srv = apiclientServer(t, 502, "<html>bad gateway</html>", nil, nil)
	if err := New(srv.URL, "t").Get(ctx, "/v1/x", nil); !errors.As(err, &e) || e.Code != service.CodeInternal || e.Message != "HTTP 502" || e.Status != 502 {
		t.Fatalf("non-problem error: %#v", err)
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	if err := New(url, "t").Get(ctx, "/v1/x", nil); !errors.As(err, &e) || e.Status != 503 || !strings.HasPrefix(e.Message, "server unreachable") {
		t.Fatalf("unreachable: %#v", err)
	}
}

// WithPage adds paging parameters to paths with or without a query; P escapes the project
// and every part as one path segment.
func TestApiclientPathHelpers(t *testing.T) {
	for _, c := range []struct {
		path   string
		limit  int
		cursor string
		want   string
	}{
		{"/v1/x", 0, "", "/v1/x"},
		{"/v1/x", 5, "", "/v1/x?limit=5"},
		{"/v1/x?decision=open", 0, "c1_a", "/v1/x?decision=open&cursor=c1_a"},
		{"/v1/x", 2, "c1_b", "/v1/x?cursor=c1_b&limit=2"},
	} {
		if got := WithPage(c.path, c.limit, c.cursor); got != c.want {
			t.Errorf("WithPage(%q, %d, %q) = %q, want %q", c.path, c.limit, c.cursor, got, c.want)
		}
	}
	if got := P("a/b", "sources", "x"); got != "/v1/projects/a%2Fb/sources/x" {
		t.Fatalf("P = %q", got)
	}
	if got := P("p", "sources", "x/../y"); got != "/v1/projects/p/sources/x%2F..%2Fy" {
		t.Fatalf("P with a slash inside a part = %q", got)
	}
}

// ListAll follows cursors to the end, stops on a repeated cursor and surfaces page errors.
func TestApiclientListAllFollowsCursors(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Query().Get("cursor") {
		case "":
			_, _ = io.WriteString(w, `{"items":[1,2],"next":"c1"}`)
		case "c1":
			_, _ = io.WriteString(w, `{"items":[3],"next":"c2"}`)
		case "c2":
			_, _ = io.WriteString(w, `{"items":[4],"next":"c2"}`)
		default:
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":"INVALID_INPUT"}`)
		}
	})
	c := InProcess(h, "t")
	got, err := ListAll[int](ctx, c, "/v1/x")
	if err != nil || len(got) != 4 || got[3] != 4 || calls.Load() != 3 {
		t.Fatalf("ListAll = %v %v after %d calls", got, err, calls.Load())
	}
	p, err := GetPage[int](ctx, c, "/v1/x", 1, "c1")
	if err != nil || len(p.Items) != 1 || p.Next != "c2" {
		t.Fatalf("GetPage = %+v %v", p, err)
	}
	if _, err := ListAll[int](ctx, InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = io.WriteString(w, `{"code":"POLICY_DENIED"}`)
	}), "t"), "/v1/x"); service.AsError(err).Code != "POLICY_DENIED" {
		t.Fatalf("page error: %v", err)
	}
}

// Wait polls until a terminal state, returns API errors at once and honours cancellation.
func TestApiclientWaitPollsToTerminalState(t *testing.T) {
	var polls atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/v1/jobs/") {
		case "job_done":
			state := "RUNNING"
			if polls.Add(1) >= 2 {
				state = "SUCCEEDED"
			}
			_ = json.NewEncoder(w).Encode(Job{ID: "job_done", State: state})
		case "job_stuck":
			_ = json.NewEncoder(w).Encode(Job{ID: "job_stuck", State: "RUNNING"})
		default:
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"code":"NOT_FOUND"}`)
		}
	})
	c := InProcess(h, "t")
	j, err := c.Wait(context.Background(), "job_done")
	if err != nil || j.State != "SUCCEEDED" || polls.Load() != 2 {
		t.Fatalf("Wait = %+v %v after %d polls", j, err, polls.Load())
	}
	if _, err := c.Wait(context.Background(), "job_missing"); service.AsError(err).Code != service.CodeNotFound {
		t.Fatalf("missing job: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	j, err = c.Wait(ctx, "job_stuck")
	if !errors.Is(err, context.DeadlineExceeded) || j.State != "RUNNING" {
		t.Fatalf("cancelled wait = %+v %v", j, err)
	}
}

// The in-process transport keeps the first status written and serves streamed bodies.
func TestApiclientInProcessRecorder(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "{")
		w.WriteHeader(500) // after the body: ignored, as on a real connection
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, `"ok":true}`)
	})
	var out map[string]bool
	if err := InProcess(h, "").Get(context.Background(), "/v1/x", &out); err != nil || !out["ok"] {
		t.Fatalf("in-process: %v %v", out, err)
	}
}
