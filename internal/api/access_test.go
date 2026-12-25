package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// raw sends a request with optional bearer token, cookie and headers.
func raw(t *testing.T, method, url, bearer string, cookie *http.Cookie, in any, hdr map[string]string) (*http.Response, map[string]any) {
	t.Helper()
	var rd io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, rd)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func sessionCookie(t *testing.T, resp *http.Response) *http.Cookie {
	t.Helper()
	for _, c := range resp.Cookies() {
		if c.Name == "sf_session" || c.Name == "__Host-sf_session" {
			return c
		}
	}
	t.Fatalf("no session cookie in %v", resp.Header.Values("Set-Cookie"))
	return nil
}

// SF-NFR-15 / SF-T-01: a token revoked through the API is refused on the very next request,
// together with every token minted with it; another subject cannot revoke it.
func TestAPIRevokedTokenIsRefusedAtOnce(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	mallory := client{t: t, base: base, token: mint("mallory", false)}
	code, issued, hdr := alice.do("POST", "/v1/tokens", map[string]any{"scopes": []string{"read"}, "ttl_hours": 1}, nil)
	if code != 201 || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("issue: %d %v", code, issued)
	}
	child := client{t: t, base: base, token: issued["token"].(string)}
	code, list, _ := alice.do("GET", "/v1/tokens", nil, nil)
	items, _ := list["items"].([]any)
	if code != 200 || len(items) != 2 {
		t.Fatalf("list: %d %v", code, list)
	}
	var parentID string
	for _, it := range items {
		m := it.(map[string]any)
		if _, ok := m["hash"]; ok {
			t.Fatal("token hash returned")
		}
		if m["id"] != issued["id"] {
			parentID = m["id"].(string)
		}
	}
	if code, body, _ := mallory.do("POST", "/v1/tokens/"+parentID+"/revoke", nil, nil); code != 404 || body["code"] != "NOT_FOUND" {
		t.Fatalf("foreign revoke: %d %v", code, body)
	}
	if code, _, _ := child.do("GET", "/v1/projects", nil, nil); code != 200 {
		t.Fatal("child token works before revocation")
	}
	if code, body, _ := alice.do("POST", "/v1/tokens/"+parentID+"/revoke", nil, nil); code != 200 || body["revoked_at"] == nil {
		t.Fatalf("revoke: %d %v", code, body)
	}
	for _, c := range []client{alice, child} {
		if code, body, _ := c.do("GET", "/v1/projects", nil, nil); code != 401 || body["code"] != "UNAUTHENTICATED" {
			t.Fatalf("revoked token still accepted: %d %v", code, body)
		}
	}
}

// §17.2 / SF-FR-39 / SF-NFR-15: the browser gets a short-lived HttpOnly SameSite=Strict
// session cookie in exchange for a personal token; cookie-authenticated writes need the CSRF
// token and a same-origin Origin; global admin tokens never open a session and are refused
// from a browser; the session secret is never a bearer token; sign-out and revocation end it.
func TestAPIBrowserSessionCookieAndCSRF(t *testing.T) {
	_, base, mint := setup(t)
	aliceTok := mint("alice", false)
	resp, sess := raw(t, "POST", base+"/v1/sessions", aliceTok, nil, map[string]any{}, nil)
	if resp.StatusCode != 201 || sess["csrf_token"] == "" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("session: %d %v", resp.StatusCode, sess)
	}
	ck := sessionCookie(t, resp)
	if !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" || ck.Secure {
		t.Fatalf("cookie attributes: %+v", ck)
	}
	if _, ok := sess["token"]; ok || strings.Contains(strings.Join(resp.Header.Values("Set-Cookie"), ""), aliceTok) {
		t.Fatal("the session secret travels only in the cookie; the API token never does")
	}
	csrf := sess["csrf_token"].(string)
	if r, who := raw(t, "GET", base+"/v1/whoami", "", ck, nil, nil); r.StatusCode != 200 || who["subject"] != "alice" || who["via"] != "session" {
		t.Fatalf("whoami via cookie: %d %v", r.StatusCode, who)
	}
	if r, cur := raw(t, "GET", base+"/v1/sessions/current", "", ck, nil, nil); r.StatusCode != 200 || cur["csrf_token"] != csrf {
		t.Fatalf("current session: %d %v", r.StatusCode, cur)
	}
	if r, _ := raw(t, "GET", base+"/v1/sessions/current", aliceTok, nil, nil, nil); r.StatusCode != 404 {
		t.Fatalf("current session with a bearer token: %d", r.StatusCode)
	}
	// The wrong token differs from the real one in its first character whatever that character
	// is: overwriting it with a fixed "00" left the token unchanged for the one session in 256
	// whose token starts with "00", and the request was then rightly accepted.
	wrong := []byte(csrf)
	if wrong[0] == '0' {
		wrong[0] = '1'
	} else {
		wrong[0] = '0'
	}
	if string(wrong) == csrf {
		t.Fatal("the wrong CSRF token equals the real one")
	}
	for name, h := range map[string]map[string]string{"no csrf": {}, "wrong csrf": {"X-SF-CSRF": string(wrong)}, "cross origin": {"X-SF-CSRF": csrf, "Origin": "https://evil.example.test"}} {
		if r, body := raw(t, "POST", base+"/v1/projects", "", ck, map[string]any{"name": "x"}, h); r.StatusCode != 403 || body["code"] != "POLICY_DENIED" {
			t.Fatalf("%s: %d %v", name, r.StatusCode, body)
		}
	}
	origin := base
	if r, body := raw(t, "POST", base+"/v1/projects", "", ck, map[string]any{"name": "via cookie"}, map[string]string{"X-SF-CSRF": csrf, "Origin": origin}); r.StatusCode != 201 {
		t.Fatalf("write with csrf: %d %v", r.StatusCode, body)
	}
	if r, _ := raw(t, "GET", base+"/v1/projects", ck.Value, nil, nil, nil); r.StatusCode != 401 {
		t.Fatal("session secret accepted as a bearer token")
	}
	if r, _ := raw(t, "POST", base+"/v1/sessions", "", ck, map[string]any{}, map[string]string{"X-SF-CSRF": csrf}); r.StatusCode != 403 {
		t.Fatalf("session opened from a session: %d", r.StatusCode)
	}
	admin := mint("root", true)
	if r, body := raw(t, "POST", base+"/v1/sessions", admin, nil, map[string]any{}, nil); r.StatusCode != 403 || len(r.Cookies()) != 0 {
		t.Fatalf("admin session: %d %v", r.StatusCode, body)
	}
	if r, _ := raw(t, "GET", base+"/v1/ops/worker-pools", admin, nil, nil, map[string]string{"Sec-Fetch-Site": "same-origin"}); r.StatusCode != 403 {
		t.Fatalf("admin token accepted from a browser: %d", r.StatusCode)
	}
	if r, _ := raw(t, "GET", base+"/v1/ops/worker-pools", admin, nil, nil, nil); r.StatusCode != 200 {
		t.Fatalf("admin token from the CLI: %d", r.StatusCode)
	}
	// Sign-out revokes the session and clears the cookie.
	r, _ := raw(t, "DELETE", base+"/v1/sessions/current", "", ck, nil, map[string]string{"X-SF-CSRF": csrf})
	if r.StatusCode != 200 || !strings.Contains(strings.Join(r.Header.Values("Set-Cookie"), ";"), "Max-Age=0") {
		t.Fatalf("sign-out: %d %v", r.StatusCode, r.Header.Values("Set-Cookie"))
	}
	if r, _ := raw(t, "GET", base+"/v1/whoami", "", ck, nil, nil); r.StatusCode != 401 {
		t.Fatal("session survives sign-out")
	}
	// Revoking the personal token ends the sessions opened with it.
	resp, _ = raw(t, "POST", base+"/v1/sessions", aliceTok, nil, map[string]any{}, nil)
	ck2 := sessionCookie(t, resp)
	_, me := raw(t, "GET", base+"/v1/whoami", aliceTok, nil, nil, nil)
	if r, _ := raw(t, "POST", base+"/v1/tokens/"+me["token_id"].(string)+"/revoke", aliceTok, nil, nil, nil); r.StatusCode != 200 {
		t.Fatal("revoke")
	}
	if r, _ := raw(t, "GET", base+"/v1/whoami", "", ck2, nil, nil); r.StatusCode != 401 {
		t.Fatal("session survives revocation of its token")
	}
}

// With TLS (or a TLS-terminating proxy) the session cookie is Secure and __Host- prefixed.
func TestAPISessionCookieIsSecureBehindTLS(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir})
	srv := api.New(svc)
	srv.SecureCookies = true
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tok, _, _ := auth.IssueToken(context.Background(), st, "alice", nil, nil, time.Hour)
	resp, _ := raw(t, "POST", ts.URL+"/v1/sessions", tok, nil, map[string]any{}, nil)
	ck := sessionCookie(t, resp)
	if ck.Name != "__Host-sf_session" || !ck.Secure || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie: %+v", ck)
	}
}

// SF-T-01: substituting another project's source, finding, plan, bundle, artifact, job,
// reconciliation, rule set, schedule and SSE stream ids is indistinguishable from a missing
// object (404 problem+json, no detail), on the other project's paths and on the caller's own.
func TestAPIIDORSubstitutingAnotherProjectsIDs(t *testing.T) {
	svc, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	mallory := client{t: t, base: base, token: mint("mallory", false)}
	_, a, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "victim-confidential"}, nil)
	_, b, _ := mallory.do("POST", "/v1/projects", map[string]any{"name": "attacker"}, nil)
	pa, pb := a["id"].(string), b["id"].(string)
	ctx := context.Background()
	st := svc.Store
	now := time.Now().UTC()
	put := func(kind, project, id string, v any) {
		t.Helper()
		if err := st.Put(ctx, kind, project, id, v); err != nil {
			t.Fatal(err)
		}
	}
	put(storage.KSource, pa, "src_victim", domain.Source{ID: "src_victim", ProjectID: pa, Spec: domain.SourceSpec{SourceID: "erp", Adapter: "csv-v1"}, State: domain.SrcStopped, CreatedAt: now, UpdatedAt: now})
	put(storage.KJob, storage.GlobalProject, "job_victim", domain.Job{ID: "job_victim", ProjectID: pa, Kind: "reconcile", State: domain.JobSucceeded, Result: json.RawMessage(`{"secret":"x"}`),
		Events: []domain.JobEvent{{Seq: 1, Type: "state", Message: "victim event", Time: now}}, CreatedAt: now, UpdatedAt: now})
	put(storage.KReconciliation, pa, "rec_victim", domain.Reconciliation{ID: "rec_victim", ProjectID: pa, JobID: "job_victim", CreatedAt: now})
	put(storage.KPlan, pa, "plan_victim", domain.RecoveryPlan{ID: "plan_victim", ProjectID: pa, FindingIDs: []string{"fnd_victim"}, State: "PROPOSED", CreatedBy: "alice", CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	put(storage.KBundle, pa, "bnd_victim", domain.Bundle{ID: "bnd_victim", ProjectID: pa, CreatedAt: now})
	put(storage.KArtifact, pa, "art_victim", domain.Artifact{ID: "art_victim", ProjectID: pa, Kind: "bundle", CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	put(storage.KRuleSet, pa, "rs_victim", domain.RuleSet{ID: "rs_victim", ProjectID: pa, Name: "r", Version: 1, Status: "draft", CreatedBy: "alice", CreatedAt: now})
	put(storage.KSchedule, pa, "sch_victim", domain.Schedule{ID: "sch_victim", ProjectID: pa, RuleSetID: "rs_victim", IntervalSeconds: 300, BudgetRuns: 1, CreatedBy: "alice", CreatedAt: now})
	put(storage.KGap, pa, "gap_victim", domain.Gap{ID: "gap_victim", SourceID: "src_victim", Source: "erp", Reason: "test"})

	// The owner sees them (the 404s below are not because the objects are missing).
	for _, path := range []string{"/sources/src_victim", "/recovery-plans/plan_victim", "/rulesets/rs_victim", "/sources/src_victim/gaps"} {
		if code, body, _ := alice.do("GET", "/v1/projects/"+pa+path, nil, nil); code != 200 {
			t.Fatalf("owner %s: %d %v", path, code, body)
		}
	}
	if code, _, _ := alice.do("GET", "/v1/jobs/job_victim", nil, nil); code != 200 {
		t.Fatal("owner job")
	}
	probes := []struct {
		method, path string
		body         any
	}{
		{"GET", "/sources/src_victim", nil}, {"POST", "/sources/src_victim/validate", nil}, {"POST", "/sources/src_victim/approve", nil},
		{"POST", "/sources/src_victim/revoke", nil}, {"POST", "/sources/src_victim/snapshot", map[string]any{}}, {"POST", "/sources/src_victim/stream/pause", nil},
		{"GET", "/sources/src_victim/checkpoints", nil}, {"GET", "/sources/src_victim/gaps", nil}, {"GET", "/sources/src_victim/quarantine", nil},
		{"GET", "/sources/src_victim/batches", nil}, {"POST", "/gaps/gap_victim/resolve", map[string]any{"note": "x"}},
		{"GET", "/findings/fnd_victim", nil}, {"GET", "/findings/fnd_victim/timeline", nil}, {"POST", "/findings/fnd_victim/investigate", map[string]any{}},
		{"POST", "/findings/fnd_victim/recovery-plans", nil}, {"POST", "/findings/fnd_victim/export", nil},
		{"GET", "/recovery-plans/plan_victim", nil}, {"POST", "/recovery-plans/plan_victim/approvals", map[string]any{"decision": "approve", "scope": "lab_rehearsal"}},
		{"POST", "/recovery-plans/plan_victim/lab-rehearse", map[string]any{}}, {"GET", "/recovery-plans/plan_victim/trials", nil},
		{"GET", "/recovery-plans/plan_victim/effects", nil}, {"POST", "/recovery-plans/plan_victim/export", nil},
		{"POST", "/recovery-plans/plan_victim/verify-current-state", nil},
		{"GET", "/bundles/bnd_victim", nil}, {"GET", "/bundles/bnd_victim/download", nil}, {"POST", "/bundles/bnd_victim/replay", nil},
		{"GET", "/bundles/art_victim", nil}, {"GET", "/bundles/art_victim/download", nil},
		{"GET", "/reconciliations/rec_victim", nil}, {"GET", "/reconciliations/rec_victim/findings", nil}, {"GET", "/reconciliations/rec_victim/coverage", nil},
		{"GET", "/reconciliations/rec_victim/events", nil}, {"POST", "/reconciliations/rec_victim/cancel", nil},
		{"GET", "/rulesets/rs_victim", nil}, {"POST", "/rulesets/rs_victim/approve", nil},
		{"POST", "/schedules/sch_victim/approve", nil}, {"POST", "/schedules/sch_victim/revoke", nil},
	}
	check := func(label string, code int, body map[string]any) {
		t.Helper()
		if code != 404 || body["code"] != "NOT_FOUND" || body["detail"] != "not found" {
			t.Errorf("%s: %d %v", label, code, body)
		}
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), "victim") || strings.Contains(string(raw), pa) {
			t.Errorf("%s leaks the other project: %s", label, raw)
		}
	}
	for _, pr := range probes {
		for _, prj := range []string{pa, pb} {
			code, body, _ := mallory.do(pr.method, "/v1/projects/"+prj+pr.path, pr.body, nil)
			check(pr.method+" "+prj+pr.path, code, body)
		}
	}
	for _, pr := range []struct{ method, path string }{{"GET", "/v1/jobs/job_victim"}, {"GET", "/v1/jobs/job_victim/events"}, {"POST", "/v1/jobs/job_victim/cancel"}} {
		code, body, _ := mallory.do(pr.method, pr.path, nil, nil)
		check(pr.method+" "+pr.path, code, body)
	}
	// Nothing was changed by the probes.
	var job domain.Job
	_ = st.Get(ctx, storage.KJob, storage.GlobalProject, "job_victim", &job)
	var src domain.Source
	_ = st.Get(ctx, storage.KSource, pa, "src_victim", &src)
	if job.CancelRequested || job.State != domain.JobSucceeded || src.Approved || src.State != domain.SrcStopped {
		t.Fatalf("a probe changed the victim's objects: job=%+v source=%+v", job, src)
	}
}

// §17.3: the operations views go through the service: a project operator sees its project
// (?project=), never another's; without a project the deployment view needs a global admin.
func TestAPIOpsViewsScopedToProjectOperators(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	mallory := client{t: t, base: base, token: mint("mallory", false)}
	ops := client{t: t, base: base, token: mint("ops", false)}
	_, a, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "A"}, nil)
	_, b, _ := mallory.do("POST", "/v1/projects", map[string]any{"name": "B"}, nil)
	pa, pb := a["id"].(string), b["id"].(string)
	if code, _, _ := alice.do("POST", "/v1/projects/"+pa+"/members", map[string]any{"subject": "ops", "role": "operator"}, nil); code != 201 {
		t.Fatal("add operator")
	}
	for _, p := range []string{"/v1/ops/connector-health?project=" + pa, "/v1/ops/worker-pools?project=" + pa} {
		if code, body, _ := ops.do("GET", p, nil, nil); code != 200 {
			t.Fatalf("operator %s: %d %v", p, code, body)
		}
	}
	if code, _, _ := ops.do("GET", "/v1/ops/connector-health?project="+pb, nil, nil); code != 404 {
		t.Fatalf("operator reads another project's ops: %d", code)
	}
	if code, _, _ := ops.do("GET", "/v1/ops/connector-health", nil, nil); code != 403 {
		t.Fatalf("operator got the deployment view: %d", code)
	}
}
