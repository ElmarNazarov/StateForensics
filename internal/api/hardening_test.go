package api_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func csvSourceSpec(id string) map[string]any {
	return map[string]any{"sourceId": id, "adapter": "csv-v1", "location": id + ".csv", "schemaVersion": "v1", "completeness": "declared-complete",
		"scope": map[string]any{"entityType": "order"}, "keys": map[string]any{"order": []string{"order_no"}},
		"fields": map[string]any{"order_no": map[string]any{"type": "id"}}, "time": map[string]any{"observedZone": "UTC"}}
}

// SF-FR-01: a Server-Sent Events stream re-checks its credential while it runs: revoking
// the token ends the stream, as it refuses the next request.
func TestStreamsEndWhenTheTokenIsRevoked(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	_, prj, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "stream"}, nil)
	pid := prj["id"].(string)
	code, issued, _ := alice.do("POST", "/v1/tokens", map[string]any{"ttl_hours": 1}, nil)
	if code != 201 {
		t.Fatalf("issue: %d %v", code, issued)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/v1/projects/"+pid+"/alerts/stream", nil)
	req.Header.Set("Authorization", "Bearer "+issued["token"].(string))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("stream: %d", resp.StatusCode)
	}
	if code, _, _ := alice.do("POST", "/v1/tokens/"+issued["id"].(string)+"/revoke", nil, nil); code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	revoked := time.Now()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatalf("stream did not end after revocation: %v", err)
	}
	if d := time.Since(revoked); d > 10*time.Second {
		t.Fatalf("stream ended %s after revocation", d)
	}
}

// §17.1 / SF-FR-34: unknown /v1 routes and methods answer with problem+json (code, request id).
func TestUnknownV1RoutesAreProblemJSON(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	for _, tc := range []struct {
		method, path string
		status       int
		code         string
	}{
		{"GET", "/v1/no-such-route", 404, "NOT_FOUND"},
		{"GET", "/v1/projects/prj_x/no-such-thing", 404, "NOT_FOUND"},
		{"DELETE", "/v1/capabilities", 405, "UNSUPPORTED"},
		{"PATCH", "/v1/projects", 405, "UNSUPPORTED"},
	} {
		status, body, hdr := alice.do(tc.method, tc.path, nil, nil)
		if status != tc.status || body["code"] != tc.code || body["request_id"] == nil || !strings.HasPrefix(hdr.Get("Content-Type"), "application/problem+json") {
			t.Errorf("%s %s: %d %v %s", tc.method, tc.path, status, body, hdr.Get("Content-Type"))
		}
	}
}

// SF-FR-38 / §13: without a metrics token, /metrics on the API listener serves anonymous
// scrapes without project-labelled series (tenant ids); a global administrator credential
// gets the full catalogue; a bad credential is refused.
func TestMetricsHideProjectLabelsFromAnonymousScrapes(t *testing.T) {
	svc, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	_, prj, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "metrics"}, nil)
	pid := prj["id"].(string)
	a := domain.ScheduleAlert{ID: "alr_0000000000000001", Seq: 1, ProjectID: pid, ScheduleID: "sch_x", Status: domain.AlertCompleted, Severity: domain.SeverityCritical,
		RuleSetID: "rs_x", Rules: []domain.AlertRule{}, ByCategory: map[string]int{}, CreatedAt: time.Unix(1000, 0)}
	if err := svc.Store.Create(context.Background(), storage.KScheduleAlert, pid, a.ID, a); err != nil {
		t.Fatal(err)
	}
	get := func(auth string) (int, string) {
		req, _ := http.NewRequest("GET", base+"/metrics", nil)
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, anon := get("")
	if code != 200 || !strings.Contains(anon, "# TYPE") || strings.Contains(anon, pid) || strings.Contains(anon, "project=") {
		t.Fatalf("anonymous scrape: %d, project ids present=%v", code, strings.Contains(anon, pid))
	}
	if code, body := get(alice.token); code != 200 || strings.Contains(body, pid) {
		t.Fatalf("non-admin scrape: %d, project ids present=%v", code, strings.Contains(body, pid))
	}
	if code, body := get(mint("root", true)); code != 200 || !strings.Contains(body, `sf_schedule_alerts_total{project="`+pid+`",severity="critical"} 1`) {
		t.Fatalf("admin scrape: %d", code)
	}
	if code, _ := get("sf_bogus"); code != 401 {
		t.Fatalf("bad credential: %d", code)
	}
}

// §17.1 / §17.3: replaying an uploaded bundle needs bundle authority somewhere (a member
// with bundle.export or evidence.read, or a global administrator) and is audited.
func TestBundleReplayNeedsBundleAuthorityAndIsAudited(t *testing.T) {
	svc, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	alice.do("POST", "/v1/projects", map[string]any{"name": "replay"}, nil)
	newcomer := client{t: t, base: base, token: mint("newcomer", false)}
	junk := []byte("PK\x03\x04 not a bundle")
	if code, body, _ := newcomer.do("POST", "/v1/bundles/replay", junk, nil); code != 403 || body["code"] != "POLICY_DENIED" {
		t.Fatalf("subject without projects: %d %v", code, body)
	}
	code, body, _ := alice.do("POST", "/v1/bundles/replay", junk, nil)
	if code == 401 || code == 403 {
		t.Fatalf("project owner refused: %d %v", code, body)
	}
	ev, err := svc.Store.ListAudit(context.Background(), storage.GlobalProject, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range ev {
		found = found || (e.Action == "bundle.replay" && e.Actor == "alice")
	}
	if !found {
		t.Fatal("bundle replay not audited")
	}
}

// §13: the connector-health view pages through every source of a project (the cursor key is
// the source id), so no connector is hidden behind a page boundary.
func TestConnectorHealthPagesThroughEverySource(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	_, prj, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "health"}, nil)
	pid := prj["id"].(string)
	for i := range 3 {
		if code, body, _ := alice.do("POST", "/v1/projects/"+pid+"/sources", csvSourceSpec(fmt.Sprintf("src%d", i)), nil); code != 201 {
			t.Fatalf("create source: %d %v", code, body)
		}
	}
	seen := map[string]bool{}
	path := "/v1/ops/connector-health?project=" + pid + "&limit=1"
	for range 10 {
		code, page, _ := alice.do("GET", path, nil, nil)
		if code != 200 {
			t.Fatalf("health: %d %v", code, page)
		}
		for _, it := range page["items"].([]any) {
			seen[it.(map[string]any)["source_id"].(string)] = true
		}
		next, _ := page["next"].(string)
		if next == "" {
			break
		}
		path = "/v1/ops/connector-health?project=" + pid + "&limit=1&cursor=" + next
	}
	if len(seen) != 3 {
		t.Fatalf("paged through %d of 3 sources: %v", len(seen), seen)
	}
}

// SF-FR-01: over the API, an administrator's token for a project member needs a reason and
// is limited (break-glass impersonation); a reasoned request is issued and marked.
func TestAPIAdminTokenForMemberNeedsReason(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	alice.do("POST", "/v1/projects", map[string]any{"name": "members"}, nil)
	root := client{t: t, base: base, token: mint("root", true)}
	if code, body, _ := root.do("POST", "/v1/tokens", map[string]any{"subject": "alice", "ttl_hours": 2160}, nil); code != 400 || body["code"] != "INVALID_INPUT" {
		t.Fatalf("unreasoned impersonation: %d %v", code, body)
	}
	code, body, _ := root.do("POST", "/v1/tokens", map[string]any{"subject": "alice", "reason": "support case SC-12: reproduce a view", "ttl_hours": 2}, nil)
	if code != 201 {
		t.Fatalf("reasoned impersonation: %d %v", code, body)
	}
	imp := client{t: t, base: base, token: body["token"].(string)}
	if code, who, _ := imp.do("GET", "/v1/whoami", nil, nil); code != 200 || who["impersonated"] != true {
		t.Fatalf("whoami: %d %v", code, who)
	}
}

// SF-FR-39 / §17.2: the console setup an operator follows (and the keyboard review runs):
// an administrator provisions personal tokens before the subjects become project members;
// the members then open console sessions and read the evidence their role allows. Once a
// subject is a member, an administrator-issued token is break-glass impersonation instead:
// it needs a reason and never opens a console session.
func TestProvisionedPersonalTokensOpenConsoleSessionsAfterMembership(t *testing.T) {
	_, base, mint := setup(t)
	admin := client{t: t, base: base, token: mint("root", true)}
	personal := []string{"read", "write", "ingest", "reconcile", "lab", "export"}
	code, ownerTok, _ := admin.do("POST", "/v1/tokens", map[string]any{"subject": "owner", "scopes": personal, "ttl_hours": 1}, nil)
	if code != 201 {
		t.Fatalf("owner token: %d %v", code, ownerTok)
	}
	owner := client{t: t, base: base, token: ownerTok["token"].(string)}
	_, prj, _ := owner.do("POST", "/v1/projects", map[string]any{"name": "console"}, nil)
	pid := prj["id"].(string)
	code, revTok, _ := admin.do("POST", "/v1/tokens", map[string]any{"subject": "reviewer", "scopes": personal, "projects": []string{pid}, "ttl_hours": 1}, nil)
	if code != 201 {
		t.Fatalf("provisioning a non-member: %d %v", code, revTok)
	}
	if code, body, _ := owner.do("POST", "/v1/projects/"+pid+"/members", map[string]any{"subject": "reviewer", "role": "reviewer"}, nil); code != 201 && code != 200 {
		t.Fatalf("add member: %d %v", code, body)
	}
	reviewer := client{t: t, base: base, token: revTok["token"].(string)}
	if code, body, _ := reviewer.do("GET", "/v1/projects/"+pid+"/sources", nil, nil); code != 200 {
		t.Fatalf("member read: %d %v", code, body)
	}
	if r, body := raw(t, "POST", base+"/v1/sessions", reviewer.token, nil, map[string]any{}, nil); r.StatusCode != 201 {
		t.Fatalf("member session: %d %v", r.StatusCode, body)
	}
	if code, body, _ := admin.do("POST", "/v1/tokens", map[string]any{"subject": "reviewer", "scopes": personal, "projects": []string{pid}, "ttl_hours": 1}, nil); code != 400 || body["code"] != "INVALID_INPUT" {
		t.Fatalf("admin token for a member without a reason: %d %v", code, body)
	}
	code, imp, _ := admin.do("POST", "/v1/tokens", map[string]any{"subject": "reviewer", "projects": []string{pid}, "ttl_hours": 1, "reason": "support case: console access check"}, nil)
	if code != 201 || fmt.Sprint(imp["scopes"]) != "[read]" {
		t.Fatalf("impersonation token: %d %v", code, imp)
	}
	if _, who, _ := (client{t: t, base: base, token: imp["token"].(string)}).do("GET", "/v1/whoami", nil, nil); who["impersonated"] != true {
		t.Fatalf("impersonation whoami: %v", who)
	}
	if _, who, _ := reviewer.do("GET", "/v1/whoami", nil, nil); who["impersonated"] == true {
		t.Fatalf("provisioned token reads as impersonation: %v", who)
	}
	if r, _ := raw(t, "POST", base+"/v1/sessions", imp["token"].(string), nil, map[string]any{}, nil); r.StatusCode != 403 {
		t.Fatalf("impersonation session: %d", r.StatusCode)
	}
}
