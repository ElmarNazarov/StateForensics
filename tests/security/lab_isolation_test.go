package security_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/tests/internal/harness"
)

// labCall sends one signed runner→lab request as project/trial (secret nil: unsigned).
func labCall(t *testing.T, base string, secret []byte, method, path, project, trial string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(lab.HeaderProject, project)
	req.Header.Set(lab.HeaderTrial, trial)
	if secret != nil {
		req.Header.Set("Authorization", "Bearer "+lab.Sign(secret, project, trial))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// SF-T-33 (cross-project lab attack), SF-NFR-14, SF-FR-39: a lab worker acting for project B
// cannot reach project A's lab runs. Project A rehearses and experiments through the API;
// then a run is provisioned for A's trial on every lab profile from the very entities the
// service sent for A, and B, holding a valid lab signature for its own project (even for A's
// trial id), calls every lab route on that run: read, reset (overwrite), action, restart,
// upstream and deliver are not found, teardown answers as for a missing run, and A's run is
// unchanged. A signature for
// another trial is refused outright. What the service handed to the lab for A carries only
// tokenized synthetic state: no source location, no secret reference, no clear business key.
func TestLabWorkerOfAnotherProjectCannotReachFixtures(t *testing.T) {
	w := harness.New(t)
	alice, bob, carol := w.Client(t, "alice"), w.Client(t, "bob"), w.Client(t, "carol")
	a := w.RunS1(t, alice, bob, carol, "bob", "carol")
	if len(w.Lab.Rehearsals) == 0 {
		t.Fatal("the lab was not used")
	}
	sent, _ := json.Marshal(map[string]any{"rehearsals": w.Lab.Rehearsals, "experiments": w.Lab.Experiments})
	for _, n := range []string{"10482", "erp_order_lines.csv", "wms_reservations.jsonl", "secretRef", "secret_ref", "env://", "vault://", "file://", "SF_SECRET"} {
		if bytes.Contains(sent, []byte(n)) {
			t.Errorf("the lab request of project A carries %q", n)
		}
	}
	for _, r := range w.Lab.Rehearsals {
		if r.Project != a.Project {
			t.Errorf("lab request names project %q, want %q", r.Project, a.Project)
		}
	}
	req := w.Lab.Rehearsals[0]
	trial := req.RunID
	run := trial + "-security"
	var lid string
	if len(req.Before) > 0 {
		var e struct {
			LogicalID string `json:"logical_id"`
		}
		_ = json.Unmarshal(req.Before[0], &e)
		lid = e.LogicalID
	}
	if lid == "" {
		t.Fatal("no lab entity in A's request")
	}
	const pb = "prj_attacker"
	secret := w.Runner.Secret
	if len(w.Runner.Profiles_) < 2 {
		t.Fatalf("want every lab profile, got %v", w.Runner.Profiles_)
	}
	for profile, base := range w.Runner.Profiles_ {
		reset := map[string]any{"entities": req.Before}
		code, raw := labCall(t, base, secret, "POST", "/v1/lab/"+run+"/reset", a.Project, trial, reset)
		if code != 200 {
			t.Logf("%s: A's entities do not fit this profile (%d %s); provisioning an empty run", profile, code, raw)
			if code, raw = labCall(t, base, secret, "POST", "/v1/lab/"+run+"/reset", a.Project, trial, map[string]any{"entities": []any{}}); code != 200 {
				t.Fatalf("%s: provision A's run: %d %s", profile, code, raw)
			}
		}
		_, stateBefore := labCall(t, base, secret, "GET", "/v1/lab/"+run+"/state", a.Project, trial, nil)
		probes := []struct {
			method, path string
			body         any
		}{
			{"GET", "/state", nil}, {"POST", "/reset", map[string]any{"entities": []any{}}}, {"POST", "/restart", nil},
			{"POST", "/actions/warehouse.replay-reservation@1", map[string]any{"logical_id": lid, "idempotency_key": "x"}},
			{"POST", "/actions/shipping.replay-order-event@1", map[string]any{"logical_id": lid, "idempotency_key": "x"}},
			{"POST", "/upstream/" + lid, map[string]any{}}, {"POST", "/deliver/" + lid, map[string]any{}}, {"DELETE", "", nil},
		}
		for _, p := range probes {
			// B signs validly for its own project, even naming A's trial id. Teardown is
			// idempotent: B's DELETE must answer exactly as for a run that does not exist.
			want := 404
			if p.method == "DELETE" {
				want, _ = labCall(t, base, secret, "DELETE", "/v1/lab/"+trial+"-missing", pb, trial, nil)
			}
			if code, raw := labCall(t, base, secret, p.method, "/v1/lab/"+run+p.path, pb, trial, p.body); code != want {
				t.Errorf("%s: B %s %s: %d %s (want %d)", profile, p.method, p.path, code, raw, want)
			} else if bytes.Contains(raw, []byte(lid)) || bytes.Contains(raw, []byte(a.Project)) {
				t.Errorf("%s: B %s %s leaks A's run: %s", profile, p.method, p.path, raw)
			}
			// A signature for another trial does not cover A's run at all.
			if code, _ := labCall(t, base, secret, p.method, "/v1/lab/"+run+p.path, pb, "trl_attacker", p.body); code != 401 {
				t.Errorf("%s: B (own trial) %s %s: %d, want 401", profile, p.method, p.path, code)
			}
			// Unsigned and wrongly keyed calls are refused.
			if code, _ := labCall(t, base, nil, p.method, "/v1/lab/"+run+p.path, a.Project, trial, p.body); code != 401 {
				t.Errorf("%s: unsigned %s %s: %d", profile, p.method, p.path, code)
			}
			if code, _ := labCall(t, base, []byte("not-the-lab-secret-0123456789"), p.method, "/v1/lab/"+run+p.path, a.Project, trial, p.body); code != 401 {
				t.Errorf("%s: wrong key %s %s: %d", profile, p.method, p.path, code)
			}
		}
		code, stateAfter := labCall(t, base, secret, "GET", "/v1/lab/"+run+"/state", a.Project, trial, nil)
		if code != 200 || !bytes.Equal(stateBefore, stateAfter) {
			t.Errorf("%s: A's run changed under B's calls: %d\nbefore %s\nafter  %s", profile, code, stateBefore, stateAfter)
		}
		if strings.Contains(string(stateAfter), "10482") {
			t.Errorf("%s: lab state holds a clear business key", profile)
		}
	}
}
