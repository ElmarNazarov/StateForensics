package api_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// apiProjectRoutes is every project-scoped route, with object ids replaced by an unknown id.
var apiProjectRoutes = [][2]string{
	{"GET", ""},
	{"DELETE", ""},
	{"PUT", "/ai"},
	{"GET", "/limits"},
	{"PUT", "/limits"},
	{"GET", "/policy"},
	{"PUT", "/policy"},
	{"GET", "/policy/versions/0"},
	{"POST", "/break-glass"},
	{"GET", "/members"},
	{"POST", "/members"},
	{"DELETE", "/members/x"},
	{"GET", "/audit"},
	{"GET", "/jobs"},
	{"POST", "/sources"},
	{"GET", "/sources"},
	{"GET", "/sources/x"},
	{"POST", "/sources/x/validate"},
	{"POST", "/sources/x/approve"},
	{"POST", "/sources/x/revoke"},
	{"POST", "/sources/x/snapshot"},
	{"POST", "/sources/x/stream/start"},
	{"GET", "/sources/x/checkpoints"},
	{"POST", "/sources/x/checkpoints/reset"},
	{"GET", "/sources/x/gaps"},
	{"GET", "/sources/x/quarantine"},
	{"GET", "/sources/x/quarantine/x/raw"},
	{"POST", "/sources/x/quarantine/reprocess"},
	{"GET", "/sources/x/profile"},
	{"GET", "/sources/x/schema-versions"},
	{"GET", "/sources/x/revisions"},
	{"POST", "/sources/x/revisions"},
	{"POST", "/sources/x/revisions/x/approve"},
	{"GET", "/sources/x/batches"},
	{"GET", "/gaps"},
	{"POST", "/gaps/x/resolve"},
	{"POST", "/gaps/x/attest"},
	{"POST", "/gaps/x/attest/approve"},
	{"POST", "/rulesets"},
	{"GET", "/rulesets"},
	{"GET", "/rulesets/x"},
	{"POST", "/rulesets/x/approve"},
	{"GET", "/crosswalk"},
	{"POST", "/crosswalk"},
	{"GET", "/match-candidates"},
	{"POST", "/match-candidates/x/review"},
	{"POST", "/reconciliations"},
	{"GET", "/reconciliations"},
	{"GET", "/reconciliations/x"},
	{"GET", "/reconciliations/x/findings"},
	{"GET", "/reconciliations/x/coverage"},
	{"GET", "/reconciliations/x/events"},
	{"POST", "/reconciliations/x/cancel"},
	{"GET", "/findings"},
	{"GET", "/findings/x"},
	{"GET", "/findings/x/timeline"},
	{"GET", "/findings/x/graph"},
	{"GET", "/findings/x/hypotheses"},
	{"POST", "/findings/x/investigate"},
	{"POST", "/findings/x/review"},
	{"POST", "/findings/x/recovery-plans"},
	{"POST", "/findings/x/experiments"},
	{"GET", "/findings/x/experiments"},
	{"POST", "/findings/x/experiments/approvals"},
	{"POST", "/findings/x/export"},
	{"POST", "/findings/x/approvals"},
	{"GET", "/recovery-plans"},
	{"GET", "/recovery-plans/x"},
	{"POST", "/recovery-plans/x/approvals"},
	{"POST", "/recovery-plans/x/lab-rehearse"},
	{"GET", "/recovery-plans/x/trials"},
	{"GET", "/recovery-plans/x/effects"},
	{"GET", "/recovery-plans/x/manifest"},
	{"POST", "/recovery-plans/x/export"},
	{"POST", "/recovery-plans/x/verify-current-state"},
	{"GET", "/bundles/x"},
	{"GET", "/bundles/x/download"},
	{"POST", "/bundles/x/replay"},
	{"POST", "/bundles/detokenize"},
	{"POST", "/schedules"},
	{"GET", "/schedules"},
	{"POST", "/schedules/x/approve"},
	{"POST", "/schedules/x/revoke"},
	{"GET", "/alerts"},
	{"GET", "/alerts/stream"},
}

// apiProjectBodyRoutes are the project-scoped routes that decode a JSON body.
var apiProjectBodyRoutes = [][2]string{
	{"PUT", "/ai"},
	{"PUT", "/limits"},
	{"PUT", "/policy"},
	{"POST", "/break-glass"},
	{"POST", "/members"},
	{"POST", "/sources"},
	{"POST", "/sources/x/snapshot"},
	{"POST", "/sources/x/checkpoints/reset"},
	{"POST", "/sources/x/quarantine/reprocess"},
	{"POST", "/sources/x/revisions"},
	{"POST", "/gaps/x/resolve"},
	{"POST", "/gaps/x/attest"},
	{"POST", "/gaps/x/attest/approve"},
	{"POST", "/rulesets"},
	{"POST", "/crosswalk"},
	{"POST", "/match-candidates/x/review"},
	{"POST", "/reconciliations"},
	{"POST", "/findings/x/investigate"},
	{"POST", "/findings/x/review"},
	{"POST", "/findings/x/experiments"},
	{"POST", "/findings/x/experiments/approvals"},
	{"POST", "/findings/x/approvals"},
	{"POST", "/recovery-plans/x/approvals"},
	{"POST", "/recovery-plans/x/lab-rehearse"},
	{"POST", "/bundles/detokenize"},
	{"POST", "/schedules"},
}

func apiNewProject(t *testing.T, c client, name string) string {
	t.Helper()
	code, prj, _ := c.do("POST", "/v1/projects", map[string]any{"name": name}, nil)
	if code != 201 {
		t.Fatalf("create project: %d %v", code, prj)
	}
	return prj["id"].(string)
}

// SF-FR-01 / §17.2: a caller who is not a member of a project gets the same 404 problem on
// every project route as for a project that does not exist (no object enumeration);
// break-glass is refused outright because it needs a global administrator.
func TestApiForeignProjectRoutesAreNotFound(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	mallory := client{t: t, base: base, token: mint("mallory", false)}
	pid := apiNewProject(t, alice, "foreign")
	for _, r := range apiProjectRoutes {
		code, body, hdr := mallory.do(r[0], "/v1/projects/"+pid+r[1], map[string]any{}, nil)
		want, wantCode := 404, "NOT_FOUND"
		if r[1] == "/break-glass" {
			want, wantCode = 403, "POLICY_DENIED"
		}
		if code != want || body["code"] != wantCode || !strings.HasPrefix(hdr.Get("Content-Type"), "application/problem+json") {
			t.Errorf("%s %s as non-member: %d %v", r[0], r[1], code, body)
		}
	}
	// The project is untouched by the attempts above.
	if code, prj, _ := alice.do("GET", "/v1/projects/"+pid, nil, nil); code != 200 || prj["id"] != pid {
		t.Fatalf("owner read after foreign attempts: %d %v", code, prj)
	}
}

// Strict contracts (§9): a body that is not valid JSON or carries an unknown field is
// rejected with INVALID_INPUT before the service is called.
func TestApiMalformedBodiesAreInvalidInput(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	admin := client{t: t, base: base, token: mint("root", true)}
	pid := apiNewProject(t, alice, "strict")
	check := func(c client, method, path string) {
		t.Helper()
		for _, in := range [][]byte{[]byte("{"), []byte(`{"zz_unknown_field":1}`)} {
			code, body, _ := c.do(method, path, in, nil)
			if code != 400 || body["code"] != "INVALID_INPUT" || !strings.HasPrefix(body["detail"].(string), "invalid JSON body") {
				t.Errorf("%s %s %s: %d %v", method, path, in, code, body)
			}
		}
	}
	for _, r := range apiProjectBodyRoutes {
		check(alice, r[0], "/v1/projects/"+pid+r[1])
	}
	check(alice, "POST", "/v1/projects")
	check(alice, "POST", "/v1/tokens")
	check(alice, "POST", "/v1/sessions")
	check(admin, "POST", "/v1/plugins")
	check(admin, "POST", "/v1/plugins/x/approve")
	// An empty body decodes as the zero request and reaches validation.
	if code, body, _ := alice.do("POST", "/v1/projects", nil, nil); code != 400 || body["detail"] != "name must be 1..120 characters" {
		t.Fatalf("empty body: %d %v", code, body)
	}
}

// Owners see empty lists, 404 for unknown objects and field-level validation errors.
func TestApiOwnProjectUnknownObjectsAndValidation(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	pid := apiNewProject(t, alice, "own")
	P := "/v1/projects/" + pid
	for _, p := range []string{"/jobs", "/sources", "/gaps", "/rulesets", "/match-candidates", "/reconciliations", "/findings", "/recovery-plans", "/schedules", "/alerts"} {
		code, body, _ := alice.do("GET", P+p, nil, nil)
		if items, ok := body["items"].([]any); code != 200 || !ok || len(items) != 0 {
			t.Errorf("GET %s: %d %v", p, code, body)
		}
	}
	for _, p := range []string{"/sources/x", "/rulesets/x", "/reconciliations/x", "/reconciliations/x/findings", "/reconciliations/x/coverage", "/reconciliations/x/events",
		"/findings/x", "/findings/x/timeline", "/findings/x/graph", "/findings/x/hypotheses", "/findings/x/experiments", "/recovery-plans/x", "/recovery-plans/x/trials",
		"/recovery-plans/x/effects", "/recovery-plans/x/manifest", "/bundles/x", "/bundles/x/download", "/sources/x/checkpoints", "/sources/x/profile",
		"/sources/x/quarantine/r1/raw", "/policy/versions/abc", "/policy/versions/-1", "/policy/versions/7"} {
		if code, body, _ := alice.do("GET", P+p, nil, nil); code != 404 || body["code"] != "NOT_FOUND" {
			t.Errorf("GET %s: %d %v", p, code, body)
		}
	}
	for _, p := range []string{"/sources/x/validate", "/sources/x/approve", "/sources/x/revoke", "/sources/x/snapshot", "/sources/x/stream/start", "/sources/x/stream/bogus",
		"/sources/x/revisions/r1/approve", "/gaps/x/resolve", "/rulesets/x/approve", "/reconciliations", "/reconciliations/x/cancel", "/findings/x/investigate",
		"/findings/x/recovery-plans", "/findings/x/export", "/recovery-plans/x/export", "/recovery-plans/x/lab-rehearse", "/recovery-plans/x/verify-current-state",
		"/bundles/x/replay", "/schedules/x/approve", "/schedules/x/revoke"} {
		if code, body, _ := alice.do("POST", P+p, map[string]any{}, nil); code != 404 || body["code"] != "NOT_FOUND" {
			t.Errorf("POST %s: %d %v", p, code, body)
		}
	}
	for _, c := range []struct {
		method, path string
		in           any
		detail       string
	}{
		{"POST", "/match-candidates/x/review", map[string]any{}, "decision must be accept or reject"},
		{"POST", "/findings/x/review", map[string]any{}, "unknown disposition"},
		{"POST", "/recovery-plans/x/approvals", map[string]any{}, "decision must be approve or reject"},
		{"POST", "/schedules", map[string]any{}, "interval_seconds must be between 60 and 2678400"},
		{"POST", "/rulesets", map[string]any{}, "name required"},
		{"POST", "/bundles/detokenize", map[string]any{}, "tokens: between 1 and 1000 identifier tokens required"},
		{"PUT", "/ai", map[string]any{"enabled": true, "provider": "nope"}, "provider must be off|local|openai|anthropic"},
		{"PUT", "/policy", map[string]any{"expected_version": 0}, "allow_self_approval and export_allowed are required"},
	} {
		if code, body, _ := alice.do(c.method, P+c.path, c.in, nil); code != 400 || body["code"] != "INVALID_INPUT" || body["detail"] != c.detail {
			t.Errorf("%s %s: %d %v", c.method, c.path, code, body)
		}
	}
	// Break-glass needs a global administrator token even for the owner.
	if code, body, _ := alice.do("POST", P+"/break-glass", map[string]any{"role": "auditor", "reason": "incident review"}, nil); code != 403 || body["code"] != "POLICY_DENIED" {
		t.Fatalf("owner break-glass: %d %v", code, body)
	}
	// Crosswalk: empty, then a first revision.
	if code, body, _ := alice.do("GET", P+"/crosswalk", nil, nil); code != 200 || body["revision"] != float64(0) {
		t.Fatalf("crosswalk: %d %v", code, body)
	}
	if code, body, _ := alice.do("POST", P+"/crosswalk", map[string]any{"entries": []any{}}, nil); code != 201 || body["revision"] != float64(1) || body["created_by"] != "alice" {
		t.Fatalf("add crosswalk: %d %v", code, body)
	}
}

// SF-FR-39: policy versions are addressable; limits read back what was set.
func TestApiPolicyVersionsAndLimits(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	pid := apiNewProject(t, alice, "policy")
	P := "/v1/projects/" + pid
	code, pol, _ := alice.do("GET", P+"/policy", nil, nil)
	if code != 200 || pol["version"] != float64(0) || pol["project_id"] != pid {
		t.Fatalf("policy: %d %v", code, pol)
	}
	code, v0, _ := alice.do("GET", P+"/policy/versions/0", nil, nil)
	if code != 200 || v0["hash"] != pol["hash"] {
		t.Fatalf("policy version 0: %d %v", code, v0)
	}
	f := false
	code, upd, _ := alice.do("PUT", P+"/policy", map[string]any{"expected_version": 0, "allow_self_approval": &f, "export_allowed": &f}, nil)
	if code != 200 || upd["version"] != float64(1) || upd["export_allowed"] != false {
		t.Fatalf("set policy: %d %v", code, upd)
	}
	if code, v1, _ := alice.do("GET", P+"/policy/versions/1", nil, nil); code != 200 || v1["version"] != float64(1) {
		t.Fatalf("policy version 1: %d %v", code, v1)
	}
	// A stale expected version is a conflict, not a silent overwrite.
	if code, body, _ := alice.do("PUT", P+"/policy", map[string]any{"expected_version": 0, "allow_self_approval": &f, "export_allowed": &f}, nil); code != 409 {
		t.Fatalf("stale policy update: %d %v", code, body)
	}
	code, lim, _ := alice.do("GET", P+"/limits", nil, nil)
	if code != 200 || lim["reconcile_event_budget_default"] != true {
		t.Fatalf("limits: %d %v", code, lim)
	}
	code, lim, _ = alice.do("PUT", P+"/limits", map[string]any{"reconcile_event_budget": 1000}, nil)
	if code != 200 || lim["reconcile_event_budget"] != float64(1000) {
		t.Fatalf("set limits: %d %v", code, lim)
	}
}

// The audit chain pages by opaque cursor and still accepts the legacy ?after=<seq>.
func TestApiAuditPagingAndAfter(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	pid := apiNewProject(t, alice, "audit")
	P := "/v1/projects/" + pid
	if code, body, _ := alice.do("POST", P+"/members", map[string]any{"subject": "bob", "role": "admin"}, nil); code != 201 {
		t.Fatalf("add member: %d %v", code, body)
	}
	for _, q := range []string{"?after=abc", "?after=-1", "?limit=0"} {
		if code, body, _ := alice.do("GET", P+"/audit"+q, nil, nil); code != 400 || body["code"] != "INVALID_INPUT" {
			t.Errorf("audit%s: %d %v", q, code, body)
		}
	}
	code, p1, _ := alice.do("GET", P+"/audit?limit=1", nil, nil)
	items, _ := p1["items"].([]any)
	if code != 200 || len(items) != 1 || p1["next"] == nil {
		t.Fatalf("audit page 1: %d %v", code, p1)
	}
	first := items[0].(map[string]any)["seq"].(float64)
	code, p2, _ := alice.do("GET", P+"/audit?limit=1&cursor="+p1["next"].(string), nil, nil)
	items, _ = p2["items"].([]any)
	if code != 200 || len(items) != 1 || items[0].(map[string]any)["seq"].(float64) <= first {
		t.Fatalf("audit page 2: %d %v", code, p2)
	}
	code, all, _ := alice.do("GET", P+"/audit?after=1", nil, nil)
	for _, it := range all["items"].([]any) {
		if it.(map[string]any)["seq"].(float64) <= 1 {
			t.Fatalf("after=1 returned %v", it)
		}
	}
	if code != 200 {
		t.Fatalf("after=1: %d", code)
	}
	if code, body, _ := alice.do("GET", P+"/audit?after=100000", nil, nil); code != 200 || len(body["items"].([]any)) != 0 {
		t.Fatalf("after beyond head: %d %v", code, body)
	}
}

// §17.3: operations endpoints need a global administrator; with one they work and report.
func TestApiAdminOperations(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	admin := client{t: t, base: base, token: mint("root", true)}
	pid := apiNewProject(t, alice, "ops")
	for _, r := range [][2]string{{"GET", "/v1/ops/doctor"}, {"POST", "/v1/ops/purge"}, {"GET", "/v1/ops/backup"}, {"POST", "/v1/ops/restore"},
		{"GET", "/v1/ops/audit/verify"}, {"POST", "/v1/ops/audit/anchor"}, {"POST", "/v1/plugins"}, {"POST", "/v1/plugins/x/conformance"},
		{"GET", "/v1/plugins/x/conformance"}, {"POST", "/v1/plugins/x/revoke"}, {"GET", "/v1/ops/connector-health"}, {"GET", "/v1/ops/worker-pools"}} {
		if code, body, _ := alice.do(r[0], r[1], map[string]any{}, nil); code != 403 || body["code"] != "POLICY_DENIED" {
			t.Errorf("%s %s as non-admin: %d %v", r[0], r[1], code, body)
		}
	}
	// A project operator passes ?project=; the view is scoped to it.
	if code, body, _ := alice.do("GET", "/v1/ops/worker-pools?project="+pid, nil, nil); code != 200 || body["scope"] != "projects" {
		t.Fatalf("project worker pools: %d %v", code, body)
	}
	if code, body, _ := alice.do("GET", "/v1/ops/connector-health?project="+pid, nil, nil); code != 200 || body["items"] == nil {
		t.Fatalf("project connector health: %d %v", code, body)
	}
	if code, body, _ := admin.do("GET", "/v1/ops/worker-pools", nil, nil); code != 200 || body["scope"] != "deployment" {
		t.Fatalf("deployment worker pools: %d %v", code, body)
	}
	if code, _, _ := admin.do("GET", "/v1/ops/connector-health", nil, nil); code != 200 {
		t.Fatalf("deployment connector health: %d", code)
	}
	if code, _, _ := admin.do("GET", "/v1/ops/doctor", nil, nil); code != 200 {
		t.Fatalf("doctor: %d", code)
	}
	if code, _, _ := admin.do("POST", "/v1/ops/purge", nil, nil); code != 200 {
		t.Fatalf("purge: %d", code)
	}
	code, rep, _ := admin.do("GET", "/v1/ops/audit/verify", nil, nil)
	if code != 200 || rep["status"] != "unanchored" || rep["ok"] != false {
		t.Fatalf("verify before anchor: %d %v", code, rep)
	}
	code, anc, _ := admin.do("POST", "/v1/ops/audit/anchor", nil, nil)
	if code != 200 || anc["seq"].(float64) < 1 || anc["reason"] != "on_demand" || anc["signature"] == "" {
		t.Fatalf("anchor: %d %v", code, anc)
	}
	if code, rep, _ := admin.do("GET", "/v1/ops/audit/verify", nil, nil); code != 200 || rep["status"] != "verified" || rep["ok"] != true {
		t.Fatalf("verify after anchor: %d %v", code, rep)
	}
	// Backup streams JSON; a body that is not a backup is refused.
	req, _ := http.NewRequest("GET", base+"/v1/ops/backup", nil)
	req.Header.Set("Authorization", "Bearer "+admin.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" || len(b) == 0 || !strings.Contains(string(b), pid) {
		t.Fatalf("backup: %d %s (%d bytes)", resp.StatusCode, resp.Header.Get("Content-Type"), len(b))
	}
	if code, body, _ := admin.do("POST", "/v1/ops/restore", map[string]any{}, nil); code != 400 || !strings.Contains(body["detail"].(string), "invalid backup") {
		t.Fatalf("restore garbage: %d %v", code, body)
	}
	// Plugins: unknown names are 404, invalid manifests 400.
	for _, p := range []string{"/v1/plugins/x/approve", "/v1/plugins/x/conformance", "/v1/plugins/x/revoke"} {
		if code, body, _ := admin.do("POST", p, map[string]any{}, nil); code != 404 || body["code"] != "NOT_FOUND" {
			t.Errorf("%s: %d %v", p, code, body)
		}
	}
	if code, body, _ := admin.do("GET", "/v1/plugins/x/conformance", nil, nil); code != 200 || len(body["items"].([]any)) != 0 {
		t.Fatalf("conformance list: %d %v", code, body)
	}
	for in, detail := range map[*domain.PluginManifest]string{
		{}: "invalid plugin name",
		{Name: "p1", Version: "1.0.0", Kind: "transform"}: "digest must be a pinned sha256",
	} {
		if code, body, _ := admin.do("POST", "/v1/plugins", in, nil); code != 400 || !strings.HasPrefix(body["detail"].(string), detail) {
			t.Errorf("register %+v: %d %v", in, code, body)
		}
	}
	// Break-glass: a reason is required; with one the administrator gets an expiring role.
	P := "/v1/projects/" + pid
	if code, body, _ := admin.do("POST", P+"/break-glass", map[string]any{"role": "auditor"}, nil); code != 400 || body["code"] != "INVALID_INPUT" {
		t.Fatalf("break-glass without reason: %d %v", code, body)
	}
	code, bg, _ := admin.do("POST", P+"/break-glass", map[string]any{"role": "auditor", "reason": "incident review", "ttl_hours": 1}, nil)
	if code != 201 || bg["break_glass"] != true || bg["subject"] != "root" || bg["expires_at"] == nil {
		t.Fatalf("break-glass: %d %v", code, bg)
	}
	if code, _, _ := admin.do("GET", P, nil, nil); code != 200 {
		t.Fatalf("auditor read after break-glass: %d", code)
	}
}

// apiWebhookSpec is a synthetic webhook source whose HMAC secret lives in a project-scoped
// environment variable.
func apiWebhookSpec(t *testing.T, pid, id string) domain.SourceSpec {
	env := sources.ProjectSecretEnvPrefix(pid) + "WH"
	t.Setenv(env, "whsec-test-value")
	return domain.SourceSpec{SourceID: id, Adapter: "webhook-v1", SchemaVersion: "v1", SecretRef: "env://" + env, Scope: domain.SourceScope{EntityType: "order"},
		Keys: map[string][]string{"order": {"order_id"}}, Fields: map[string]domain.FieldDef{"order_id": {Type: "id"}, "total": {Type: "decimal"}}, EventID: domain.EventIDSpec{Field: "event_id"}}
}

// apiSSE reads a job event stream to its end event and returns the event ids and the end line.
func apiSSE(t *testing.T, url, token string, hdr map[string]string) ([]string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream %s: %d", url, resp.StatusCode)
	}
	var ids []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		l := sc.Text()
		if strings.HasPrefix(l, "id: ") {
			ids = append(ids, strings.TrimPrefix(l, "id: "))
		}
		if l == "event: end" && sc.Scan() {
			return ids, sc.Text()
		}
	}
	t.Fatalf("stream %s ended without an end event (ids %v)", url, ids)
	return nil, ""
}

// SF-FR-34: a snapshot job is visible through the job API and its ordered SSE events; the
// stream resumes after Last-Event-ID or ?after= and ends with the terminal job state.
func TestApiSourceSnapshotJobAndEvents(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	bob := client{t: t, base: base, token: mint("bob", false)}
	pid := apiNewProject(t, alice, "jobs")
	P := "/v1/projects/" + pid
	var ids []string
	for _, name := range []string{"shop", "shop2"} {
		code, src, _ := alice.do("POST", P+"/sources", apiWebhookSpec(t, pid, name), nil)
		if code != 201 || src["approved"] != false {
			t.Fatalf("create source: %d %v", code, src)
		}
		ids = append(ids, src["id"].(string))
	}
	sid := ids[0]
	code, list, _ := alice.do("GET", P+"/sources?limit=1", nil, nil)
	if items := list["items"].([]any); code != 200 || len(items) != 1 || list["next"] == nil {
		t.Fatalf("source page: %d %v", code, list)
	}
	if code, _, _ := alice.do("POST", P+"/members", map[string]any{"subject": "bob", "role": "admin"}, nil); code != 201 {
		t.Fatalf("add bob: %d", code)
	}
	if code, members, _ := alice.do("GET", P+"/members", nil, nil); code != 200 || len(members["items"].([]any)) != 2 {
		t.Fatalf("members: %d %v", code, members)
	}
	// Snapshot of an unapproved source is refused; bob approves; then it runs.
	if code, src, _ := bob.do("POST", P+"/sources/"+sid+"/approve", nil, nil); code != 200 || src["approved_by"] != "bob" {
		t.Fatalf("approve: %d %v", code, src)
	}
	code, job, _ := alice.do("POST", P+"/sources/"+sid+"/snapshot", map[string]any{"max_pages": 1}, nil)
	if code != 202 || job["kind"] != "ingest" {
		t.Fatalf("snapshot: %d %v", code, job)
	}
	jid := job["id"].(string)
	code, got, _ := alice.do("GET", "/v1/jobs/"+jid, nil, nil)
	if code != 200 || got["state"] != domain.JobSucceeded {
		t.Fatalf("job: %d %v", code, got)
	}
	evs, end := apiSSE(t, base+"/v1/jobs/"+jid+"/events", alice.token, nil)
	if strings.Join(evs, ",") != "1,2,3" || !strings.Contains(end, `"job_state":"SUCCEEDED"`) {
		t.Fatalf("events %v end %q", evs, end)
	}
	if evs, _ := apiSSE(t, base+"/v1/jobs/"+jid+"/events", alice.token, map[string]string{"Last-Event-ID": "2"}); strings.Join(evs, ",") != "3" {
		t.Fatalf("resume after Last-Event-ID 2: %v", evs)
	}
	if evs, _ := apiSSE(t, base+"/v1/jobs/"+jid+"/events?after=3", alice.token, nil); len(evs) != 0 {
		t.Fatalf("resume after 3: %v", evs)
	}
	if code, body, _ := (client{t: t, base: base, token: mint("mallory", false)}).do("GET", "/v1/jobs/"+jid+"/events", nil, nil); code != 404 || body["code"] != "NOT_FOUND" {
		t.Fatalf("foreign job events: %d %v", code, body)
	}
	// Cancelling a finished job is idempotent and leaves it as it was.
	if code, body, _ := alice.do("POST", "/v1/jobs/"+jid+"/cancel", nil, nil); code != 200 || body["state"] != domain.JobSucceeded {
		t.Fatalf("cancel finished job: %d %v", code, body)
	}
	code, jobs, _ := alice.do("GET", P+"/jobs", nil, nil)
	if code != 200 || len(jobs["items"].([]any)) != 1 {
		t.Fatalf("jobs: %d %v", code, jobs)
	}
	for _, p := range []string{"/checkpoints", "/gaps", "/quarantine", "/batches", "/schema-versions", "/revisions"} {
		if code, body, _ := alice.do("GET", P+"/sources/"+sid+p, nil, nil); code != 200 || body["items"] == nil {
			t.Errorf("GET source %s: %d %v", p, code, body)
		}
	}
	if code, body, _ := alice.do("GET", P+"/sources/"+sid+"/batches", nil, nil); code != 200 || len(body["items"].([]any)) != 1 {
		t.Fatalf("batches: %d %v", code, body)
	}
	if code, body, _ := alice.do("GET", P+"/sources/"+sid, nil, nil); code != 200 || body["id"] != sid {
		t.Fatalf("get source: %d %v", code, body)
	}
	if code, body, _ := alice.do("POST", P+"/sources/"+sid+"/stream/pause", nil, nil); code != 200 || body["state"] != domain.SrcPaused {
		t.Fatalf("pause: %d %v", code, body)
	}
	if code, body, _ := alice.do("POST", P+"/sources/"+sid+"/stream/rewind", nil, nil); code != 404 || body["code"] != "NOT_FOUND" {
		t.Fatalf("unknown stream action: %d %v", code, body)
	}
	for p, detail := range map[string]string{
		"/checkpoints/reset":    "partition is required",
		"/quarantine/reprocess": "nothing to reprocess",
		"/revisions":            "invalid source revision",
	} {
		if code, body, _ := alice.do("POST", P+"/sources/"+sid+p, map[string]any{}, nil); code != 400 || !strings.HasPrefix(body["detail"].(string), detail) {
			t.Errorf("POST %s: %d %v", p, code, body)
		}
	}
	if code, body, _ := alice.do("POST", P+"/sources/"+ids[1]+"/revoke", nil, nil); code != 200 || body["revoked"] != true {
		t.Fatalf("revoke source: %d %v", code, body)
	}
	if code, body, _ := alice.do("DELETE", P+"/members/bob", nil, nil); code != 200 || body["removed"] != true {
		t.Fatalf("remove member: %d %v", code, body)
	}
	if code, body, _ := alice.do("DELETE", P, nil, nil); code != 200 || body["deleted"] != true {
		t.Fatalf("delete project: %d %v", code, body)
	}
	if code, _, _ := alice.do("GET", P, nil, nil); code != 404 {
		t.Fatalf("deleted project still readable: %d", code)
	}
}

// §17.2: only "Bearer <token>" is accepted; unknown token kinds are refused without an
// OIDC verifier, and a global administrator token is refused from a browser.
func TestApiAuthorizationHeaderForms(t *testing.T) {
	_, base, mint := setup(t)
	adminTok := mint("root", true)
	for _, h := range []string{"Basic cm9vdDpwdw==", "Bearer ", "Bearer eyJhbGciOiJub25lIn0.e30.", "bearer " + adminTok} {
		req, _ := http.NewRequest("GET", base+"/v1/whoami", nil)
		req.Header.Set("Authorization", h)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("Authorization %q: %d", h, resp.StatusCode)
		}
	}
	if r, body := raw(t, "GET", base+"/v1/whoami", adminTok, nil, nil, map[string]string{"Sec-Fetch-Site": "same-origin"}); r.StatusCode != 403 || body["code"] != "POLICY_DENIED" {
		t.Fatalf("admin token from a browser: %d %v", r.StatusCode, body)
	}
	if r, body := raw(t, "GET", base+"/v1/whoami", adminTok, nil, nil, nil); r.StatusCode != 200 || body["subject"] != "root" {
		t.Fatalf("admin token from a client: %d %v", r.StatusCode, body)
	}
}

func apiServer(t *testing.T, st storage.Store, tune func(*api.Server)) (*service.Service, string, func(subject string) string) {
	t.Helper()
	dir := t.TempDir()
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir})
	svc.Jobs.Inline = true
	s := api.New(svc)
	if tune != nil {
		tune(s)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return svc, srv.URL, func(subject string) string {
		tok, _, err := auth.IssueToken(context.Background(), svc.Store, subject, nil, nil, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
}

func apiFileStore(t *testing.T) *storage.FileStore {
	t.Helper()
	st, err := storage.NewFileStore(t.TempDir() + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// SF-NFR-16: request bodies over the server limit are refused with RESOURCE_LIMIT (413) and
// counted as load shedding; webhook payloads have their own 4 MiB cap.
func TestApiBodyLimitsAreResourceLimit(t *testing.T) {
	_, base, mint := apiServer(t, apiFileStore(t), func(s *api.Server) { s.MaxBody = 64 })
	alice := client{t: t, base: base, token: mint("alice")}
	code, body, _ := alice.do("POST", "/v1/projects", map[string]any{"name": strings.Repeat("n", 200)}, nil)
	if code != 413 || body["code"] != "RESOURCE_LIMIT" || body["detail"] != "request body too large" {
		t.Fatalf("oversized body: %d %v", code, body)
	}
	pid := apiNewProject(t, alice, "small")
	code, body, _ = alice.do("POST", "/v1/webhooks/"+pid+"/src_x", make([]byte, 4<<20+1), nil)
	if code != 413 || body["code"] != "RESOURCE_LIMIT" || body["detail"] != "payload too large" {
		t.Fatalf("oversized webhook: %d %v", code, body)
	}
	resp, err := http.Get(base + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "sf_load_shed_total{") {
		t.Fatal("load shedding is not counted")
	}
}

// apiPingStore is a metadata store whose health check fails with a chosen error.
type apiPingStore struct {
	storage.Store
	err error
}

func (s apiPingStore) Ping(context.Context) error { return s.err }

// /readyz maps store failures to problem+json: internal errors are 500 with the detail kept
// in the server log only, a cancelled check is a conflict (409), never a raw 499.
func TestApiReadyzMapsStoreFailures(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		code   string
		detail string
	}{
		{nil, 200, "", ""},
		{errors.New("disk on fire at /var/lib/sf"), 500, "INTERNAL_ERROR", "internal error; see server logs with the request id"},
		{context.Canceled, 409, "INCONCLUSIVE", "cancelled"},
		{&service.Error{Code: "STORE_DOWN", Message: "store down"}, 500, "STORE_DOWN", "internal error; see server logs with the request id"},
	} {
		_, base, _ := apiServer(t, apiPingStore{Store: apiFileStore(t), err: c.err}, nil)
		code, body, hdr := (client{t: t, base: base}).do("GET", "/readyz", nil, nil)
		if c.err == nil {
			if code != 200 || body["status"] != "ready" {
				t.Fatalf("ready: %d %v", code, body)
			}
			continue
		}
		if code != c.status || body["code"] != c.code || body["detail"] != c.detail || body["request_id"] != hdr.Get("X-Request-ID") {
			t.Errorf("%v: %d %v", c.err, code, body)
		}
	}
}

// The API serves the exported web console with SPA fallback; unknown /v1 paths stay
// problem+json 404s and are never answered with the console.
func TestApiWebConsoleAndRegistry(t *testing.T) {
	web := t.TempDir()
	for name, body := range map[string]string{"index.html": "<html>index</html>", "app.js": "console.log(1)", "docs.html": "<html>docs</html>"} {
		if err := os.WriteFile(filepath.Join(web, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(web, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	var srv *api.Server
	_, base, mint := apiServer(t, apiFileStore(t), func(s *api.Server) { s.WebDir = web; srv = s })
	get := func(path string, hdr map[string]string) (int, string, http.Header) {
		req, _ := http.NewRequest("GET", base+path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	for path, want := range map[string]string{"/app.js": "console.log(1)", "/docs": "<html>docs</html>", "/cases/abc": "<html>index</html>", "/assets": "<html>index</html>"} {
		if code, body, _ := get(path, nil); code != 200 || body != want {
			t.Errorf("GET %s: %d %q", path, code, body)
		}
	}
	code, body, hdr := get("/v1/no-such-resource", map[string]string{"Authorization": "Bearer " + mint("alice")})
	if code != 404 || !strings.Contains(body, `"code":"NOT_FOUND"`) || !strings.HasPrefix(hdr.Get("Content-Type"), "application/problem+json") {
		t.Fatalf("unknown API path: %d %s", code, body)
	}
	// Collectors registered on the server registry are exported on /metrics.
	g := prometheus.NewGauge(prometheus.GaugeOpts{Name: "sf_test_api_worker_gauge", Help: "test gauge"})
	g.Set(7)
	srv.Registry().MustRegister(g)
	if code, body, _ := get("/metrics", nil); code != 200 || !strings.Contains(body, "sf_test_api_worker_gauge 7") {
		t.Fatalf("registry gauge missing from /metrics: %d", code)
	}
}

// Without a web console, an unrouted path is a plain 404.
func TestApiUnroutedPathWithoutConsole(t *testing.T) {
	_, base, _ := apiServer(t, apiFileStore(t), nil)
	resp, err := http.Get(base + "/no-such-page")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("unrouted path: %d", resp.StatusCode)
	}
}
