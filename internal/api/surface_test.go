package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
)

// §9 surface routes (SF-FR-34): routed, authorized in the service layer, problem+json errors.
func TestSurfaceRoutesAuthorization(t *testing.T) {
	svc, base, mint := setup(t)
	owner := client{t: t, base: base, token: mint("alice", false)}
	st, prj, _ := owner.do("POST", "/v1/projects", map[string]any{"name": "surface"}, nil)
	if st != 201 {
		t.Fatalf("create project: %d", st)
	}
	p := "/v1/projects/" + prj["id"].(string)
	readTok, _, err := auth.IssueToken(context.Background(), svc.Store, "alice", []string{"read"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	reader := client{t: t, base: base, token: readTok}
	outsider := client{t: t, base: base, token: mint("mallory", false)}

	// Read scope may list rule components and read entity views, never change anything.
	for _, c := range []string{"mappings", "authorities", "invariants"} {
		if st, body, _ := reader.do("GET", p+"/"+c, nil, nil); st != 200 || body["items"] == nil {
			t.Fatalf("GET %s with read scope: %d %v", c, st, body)
		}
		if st, body, _ := reader.do("POST", p+"/"+c, map[string]any{"ruleset": "x", "spec": []any{}}, nil); st != 403 || body["code"] != "POLICY_DENIED" {
			t.Fatalf("POST %s with read scope: %d %v", c, st, body)
		}
		if st, body, _ := reader.do("POST", p+"/"+c+"/rs_x/approve", nil, nil); st != 403 || body["code"] != "POLICY_DENIED" {
			t.Fatalf("approve %s with read scope: %d %v", c, st, body)
		}
		if st, _, _ := outsider.do("GET", p+"/"+c, nil, nil); st != 404 && st != 403 {
			t.Fatalf("GET %s by a non-member: %d", c, st)
		}
	}
	writes := []struct {
		path string
		body any
	}{
		{p + "/reconciliations/rec_x/resume", nil},
		{p + "/reconciliations/rec_x/review", map[string]any{"decision": "accept"}},
		{p + "/recovery-plans/plan_x/cancel", map[string]any{"reason": "r"}},
	}
	for _, w := range writes {
		if st, body, _ := reader.do("POST", w.path, w.body, nil); st != 403 || body["code"] != "POLICY_DENIED" {
			t.Fatalf("POST %s with read scope: %d %v", w.path, st, body)
		}
		if st, _, _ := outsider.do("POST", w.path, w.body, nil); st != 404 && st != 403 {
			t.Fatalf("POST %s by a non-member: %d", w.path, st)
		}
		if st, body, _ := owner.do("POST", w.path, w.body, nil); st != 404 || body["code"] != "NOT_FOUND" || body["request_id"] == nil {
			t.Fatalf("POST %s on an unknown id: %d %v", w.path, st, body)
		}
	}
	// Entity ids are URL-escaped logical ids; nothing is reconciled yet.
	if st, body, _ := reader.do("GET", p+"/entities/order_line%3A10482%7C1/views", nil, nil); st != 404 || body["code"] != "NOT_FOUND" {
		t.Fatalf("entity views without a run: %d %v", st, body)
	}
	if st, body, _ := reader.do("GET", p+"/entities/no-type/views", nil, nil); st != 400 || body["code"] != "INVALID_INPUT" {
		t.Fatalf("entity id without type: %d %v", st, body)
	}
	if st, _, _ := outsider.do("GET", p+"/entities/order_line%3A1/views", nil, nil); st != 404 && st != 403 {
		t.Fatalf("entity views by a non-member: %d", st)
	}
	// Unknown body fields are refused like every other route.
	if st, body, _ := owner.do("POST", p+"/recovery-plans/plan_x/cancel", map[string]any{"force": true}, nil); st != 400 || body["code"] != "INVALID_INPUT" {
		t.Fatalf("unknown field: %d %v", st, body)
	}
	if st, _, _ := owner.do("GET", p+"/mappings?ruleset=none", nil, nil); st != http.StatusOK {
		t.Fatalf("filtered list: %d", st)
	}
}
