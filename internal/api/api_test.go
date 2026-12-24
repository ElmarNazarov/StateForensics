package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

type client struct {
	t     *testing.T
	base  string
	token string
}

func (c client) do(method, path string, in any, hdr map[string]string) (int, map[string]any, http.Header) {
	c.t.Helper()
	var rd io.Reader
	if b, ok := in.([]byte); ok {
		rd = bytes.NewReader(b)
	} else if in != nil {
		b, _ := json.Marshal(in)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out, resp.Header
}

func setup(t *testing.T) (*service.Service, string, func(subject string, admin bool) string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir})
	svc.Jobs.Inline = true
	srv := httptest.NewServer(api.New(svc).Handler())
	t.Cleanup(srv.Close)
	mint := func(subject string, admin bool) string {
		scopes := []string(nil)
		if admin {
			scopes = []string{"admin"}
		}
		tok, _, err := auth.IssueToken(context.Background(), st, subject, scopes, nil, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	return svc, srv.URL, mint
}

func TestAPIAuthProblemsAndIDOR(t *testing.T) {
	_, base, mint := setup(t)
	anon := client{t: t, base: base}
	if code, body, _ := anon.do("GET", "/v1/projects", nil, nil); code != 401 || body["code"] != "UNAUTHENTICATED" {
		t.Fatalf("anonymous: %d %v", code, body)
	}
	if code, _, _ := anon.do("GET", "/healthz", nil, nil); code != 200 {
		t.Fatal("healthz")
	}
	alice := client{t: t, base: base, token: mint("alice", false)}
	mallory := client{t: t, base: base, token: mint("mallory", false)}
	code, prj, hdr := alice.do("POST", "/v1/projects", map[string]any{"name": "demo"}, nil)
	if code != 201 || hdr.Get("X-Request-ID") == "" {
		t.Fatalf("create project: %d %v", code, prj)
	}
	pid := prj["id"].(string)
	if _, ok := prj["salt"]; ok {
		t.Fatal("salt must never be returned")
	}
	// Unknown/unauthorized objects are indistinguishable (404 problem+json).
	code, body, hdr := mallory.do("GET", "/v1/projects/"+pid, nil, nil)
	if code != 404 || body["code"] != "NOT_FOUND" || !strings.HasPrefix(hdr.Get("Content-Type"), "application/problem+json") || body["request_id"] == "" {
		t.Fatalf("IDOR: %d %v %v", code, body, hdr)
	}
	if code, _, _ := mallory.do("GET", "/v1/projects/prj_doesnotexist", nil, nil); code != 404 {
		t.Fatal("unknown project must be 404")
	}
	// Validation errors carry field errors.
	code, body, _ = alice.do("POST", "/v1/projects/"+pid+"/sources", map[string]any{"sourceId": "BAD ID", "adapter": "ftp"}, nil)
	if code != 400 || body["code"] != "INVALID_INPUT" || body["fields"] == nil {
		t.Fatalf("validation: %d %v", code, body)
	}
	// Unknown JSON fields are rejected (strict contracts).
	if code, _, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "x", "evil": true}, nil); code != 400 {
		t.Fatal("unknown fields must be rejected")
	}
	// Admin-only ops.
	if code, _, _ := alice.do("GET", "/v1/ops/worker-pools", nil, nil); code != 403 {
		t.Fatal("ops must require admin")
	}
	admin := client{t: t, base: base, token: mint("root", true)}
	if code, _, _ := admin.do("GET", "/v1/ops/worker-pools", nil, nil); code != 200 {
		t.Fatal("admin ops")
	}
	// Service tokens cannot create projects; scopes are enforced.
	svcTok := client{t: t, base: base, token: mint("svc:ci", false)}
	if code, _, _ := svcTok.do("POST", "/v1/projects", map[string]any{"name": "x"}, nil); code != 403 {
		t.Fatal("service principal must not create projects")
	}
	// No live execution endpoint exists.
	if code, _, _ := alice.do("POST", "/v1/projects/"+pid+"/recovery-plans/x/execute", nil, nil); code != 404 && code != 405 {
		t.Fatalf("execute endpoint must not exist (%d)", code)
	}
}

func TestAPIWebhookSignatureAndReplay(t *testing.T) {
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("needs engine")
	}
	svc, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	_, prj, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "wh"}, nil)
	pid := prj["id"].(string)
	whEnv := sources.ProjectSecretEnvPrefix(pid) + "WH"
	t.Setenv(whEnv, "whsec-test-value")
	spec := domain.SourceSpec{SourceID: "shop", Adapter: "webhook-v1", SchemaVersion: "v1", SecretRef: "env://" + whEnv, Scope: domain.SourceScope{EntityType: "order"},
		Keys: map[string][]string{"order": {"order_id"}}, Fields: map[string]domain.FieldDef{"order_id": {Type: "id"}, "total": {Type: "decimal"}}, EventID: domain.EventIDSpec{Field: "event_id"}}
	code, src, _ := alice.do("POST", "/v1/projects/"+pid+"/sources", spec, nil)
	if code != 201 {
		t.Fatalf("create webhook source: %d %v", code, src)
	}
	sid := src["id"].(string)
	// Source approval is four-eyes: the registrant cannot approve; a second admin does.
	if code, _, _ := alice.do("POST", "/v1/projects/"+pid+"/sources/"+sid+"/approve", nil, nil); code != 403 {
		t.Fatalf("registrant approved their own source: %d", code)
	}
	if code, body, _ := alice.do("POST", "/v1/projects/"+pid+"/members", map[string]any{"subject": "bob", "role": "admin"}, nil); code != 201 {
		t.Fatalf("add member: %d %v", code, body)
	}
	bob := client{t: t, base: base, token: mint("bob", false)}
	if code, body, _ := bob.do("POST", "/v1/projects/"+pid+"/sources/"+sid+"/approve", nil, nil); code != 200 {
		t.Fatalf("second-member source approval: %d %v", code, body)
	}
	payload := []byte(`{"event_id":"e-1","order_id":"A1","total":"10.50"}`)
	sig := sources.SignWebhook([]byte("whsec-test-value"), svc.Now(), payload)
	anon := client{t: t, base: base}
	code, body, _ := anon.do("POST", "/v1/webhooks/"+pid+"/"+sid, payload, map[string]string{"X-SF-Signature": sig})
	if code != 202 || body["accepted"].(float64) != 1 {
		t.Fatalf("signed webhook: %d %v", code, body)
	}
	if code, _, _ := anon.do("POST", "/v1/webhooks/"+pid+"/"+sid, payload, map[string]string{"X-SF-Signature": sig}); code != 409 {
		t.Fatalf("replay must be rejected (%d)", code)
	}
	if code, _, _ := anon.do("POST", "/v1/webhooks/"+pid+"/"+sid, []byte(`{"event_id":"e-2"}`), map[string]string{"X-SF-Signature": sig}); code != 401 {
		t.Fatalf("bad signature must be 401 (%d)", code)
	}
	// Idempotency-Key on job creation: same body → same job; different body → 409.
	h := map[string]string{"Idempotency-Key": "k1"}
	c1, j1, _ := alice.do("POST", "/v1/projects/"+pid+"/sources/"+sid+"/snapshot", map[string]any{"max_pages": 1}, h)
	c2, j2, _ := alice.do("POST", "/v1/projects/"+pid+"/sources/"+sid+"/snapshot", map[string]any{"max_pages": 1}, h)
	c3, _, _ := alice.do("POST", "/v1/projects/"+pid+"/sources/"+sid+"/snapshot", map[string]any{"max_pages": 2}, h)
	if c1 != 202 || c2 != 202 || j1["id"] != j2["id"] || c3 != 409 {
		t.Fatalf("idempotency: %d %d %d %v %v", c1, c2, c3, j1["id"], j2["id"])
	}
}
