package api_test

import (
	"os"
	"testing"
)

// TestAuditVerifyAndAnchorEndpoints: global admins verify the audit trail and anchor its head;
// before an anchor the status is unanchored (not ok), after it verified; others are refused.
func TestAuditVerifyAndAnchorEndpoints(t *testing.T) {
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	_, base, mint := setup(t)
	root := client{t: t, base: base, token: mint("root", true)}
	alice := client{t: t, base: base, token: mint("alice", false)}
	if code, _, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "audited"}, nil); code != 201 {
		t.Fatal("create project")
	}
	if code, body, _ := alice.do("GET", "/v1/ops/audit/verify", nil, nil); code != 403 || body["code"] != "POLICY_DENIED" {
		t.Fatalf("non-admin verify: %d %v", code, body)
	}
	if code, _, _ := alice.do("POST", "/v1/ops/audit/anchor", nil, nil); code != 403 {
		t.Fatalf("non-admin anchor: %d", code)
	}
	code, rep, _ := root.do("GET", "/v1/ops/audit/verify", nil, nil)
	if code != 200 || rep["status"] != "unanchored" || rep["ok"] != false {
		t.Fatalf("verify before an anchor: %d %v", code, rep)
	}
	code, a, _ := root.do("POST", "/v1/ops/audit/anchor", nil, nil)
	if code != 200 || a["signature"] == "" || a["reason"] != "on_demand" {
		t.Fatalf("anchor: %d %v", code, a)
	}
	code, rep, _ = root.do("GET", "/v1/ops/audit/verify", nil, nil)
	if code != 200 || rep["status"] != "verified" || rep["ok"] != true || rep["anchored_seq"] != a["seq"] || rep["unanchored_events"] != float64(0) {
		t.Fatalf("verify after the anchor: %d %v", code, rep)
	}
}
