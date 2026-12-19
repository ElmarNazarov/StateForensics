package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/service"
)

var testSecret = []byte("test-only-lab-secret-0123456789")

// post sends a call signed for project p1 and trial t1 (run ids start with "t1-").
func post(t *testing.T, h http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return signed(t, h, http.MethodPost, path, body, "p1", "t1")
}

func signed(t *testing.T, h http.Handler, method, path string, body any, project, trial string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set(HeaderProject, project)
	req.Header.Set(HeaderTrial, trial)
	req.Header.Set("Authorization", "Bearer "+Sign(testSecret, project, trial))
	h.ServeHTTP(rec, req)
	return rec
}

// The naive-redelivery negative control must not panic for an entity that has no
// warehouse state yet (missing-reservation findings).
func TestNaiveRedeliveryWithoutWarehouseState(t *testing.T) {
	f := NewFixture(ComposeDemo(), testSecret)
	qty := Value{T: "dec", V: "10"}
	ent := EntityView{LogicalID: "order_line:lab-00000000000000a1", EntityType: "order_line", Identity: "resolved",
		Sources: map[string]SourceState{"erp": {Present: true, Fields: map[string]Value{"quantity": qty}}}}
	if rec := post(t, f, "/v1/lab/t1-run1/reset", map[string]any{"entities": []EntityView{ent}}); rec.Code != 200 {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
	rec := post(t, f, "/v1/lab/t1-run1/actions/warehouse.naive-redelivery@1", map[string]any{"logical_id": ent.LogicalID, "params": map[string]string{"qty": "10"}, "idempotency_key": "k"})
	if rec.Code != 200 {
		t.Fatalf("naive redelivery: %d %s", rec.Code, rec.Body)
	}
	// An entity with no sources at all must not panic either.
	bare := EntityView{LogicalID: "order_line:lab-00000000000000a2", EntityType: "order_line", Identity: "resolved"}
	if rec := post(t, f, "/v1/lab/t1-run2/reset", map[string]any{"entities": []EntityView{bare}}); rec.Code != 200 {
		t.Fatalf("reset: %d", rec.Code)
	}
	if rec := post(t, f, "/v1/lab/t1-run2/actions/warehouse.naive-redelivery@1", map[string]any{"logical_id": bare.LogicalID, "params": map[string]string{"qty": "1"}, "idempotency_key": "k"}); rec.Code != 200 {
		t.Fatalf("naive redelivery on a bare entity: %d %s", rec.Code, rec.Body)
	}
}

// Only loopback or explicitly allowlisted lab hosts are accepted; a substring "lab" in the
// URL is not isolation.
func TestRunnerRefusesNonAllowlistedHosts(t *testing.T) {
	for _, base := range []string{"https://gitlab.corp.example", "https://erp-prod.example.com/?lab", "http://lab.example.com", "http://127.0.0.1.evil.example"} {
		r := &Runner{Profiles_: map[string]string{Profile: base}, HTTP: &http.Client{}, AllowHosts: []string{"lab"}}
		_, err := r.Rehearse(context.Background(), service.LabRequest{Profile: Profile, RunID: "r"})
		if service.AsError(err).Code != service.CodePolicyDenied {
			t.Errorf("%s: want POLICY_DENIED, got %v", base, err)
		}
	}
	for _, base := range []string{"http://lab:8099", "http://LAB:8099"} {
		if !(&Runner{AllowHosts: []string{"lab"}}).isolatedHost(base) {
			t.Errorf("%s should be accepted by the allowlist", base)
		}
	}
}

// The lab endpoint must declare itself isolated before any action is sent, and redirects
// are not followed.
func TestRunnerRequiresIsolationHandshake(t *testing.T) {
	notLab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/profile") {
			_ = json.NewEncoder(w).Encode(map[string]string{"profile": Profile, "network": "shared"})
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer notLab.Close()
	r := &Runner{Profiles_: map[string]string{Profile: notLab.URL}, HTTP: &http.Client{}}
	if _, err := r.Rehearse(context.Background(), service.LabRequest{Profile: Profile, RunID: "r"}); service.AsError(err).Code != service.CodePolicyDenied {
		t.Fatalf("non-isolated endpoint: %v", err)
	}
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://erp-prod.example.com"+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	r = &Runner{Profiles_: map[string]string{Profile: redirect.URL}, HTTP: &http.Client{}}
	if _, err := r.Rehearse(context.Background(), service.LabRequest{Profile: Profile, RunID: "r"}); service.AsError(err).Code != service.CodePolicyDenied {
		t.Fatalf("redirecting endpoint: %v", err)
	}
	// The in-process fixture passes the handshake.
	ok, stop, err := StartInProcess()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := ok.Rehearse(context.Background(), service.LabRequest{Profile: Profile, RunID: "r"}); err != nil {
		t.Fatalf("fixture: %v", err)
	}
}
