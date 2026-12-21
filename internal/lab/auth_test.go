package lab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/lab/sdk"
	"github.com/stateforensics/stateforensics/internal/service"
)

// Runner → lab calls are authenticated per trial; runs are scoped to their project; the lab
// accepts only synthetic tokenized state.
func TestFixtureAuthenticationAndScoping(t *testing.T) {
	f := NewFixture(ComposeDemo(), testSecret)
	ent := orderLine("00000000000000b1", "10", "8", nil)
	body := map[string]any{"entities": []sdk.EntityView{ent}}
	// Unsigned, wrongly signed, or a run id outside the trial → 401.
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/lab/t1-a/reset", strings.NewReader(`{"entities":[]}`)))
	if rec.Code != 401 {
		t.Fatalf("unsigned: %d", rec.Code)
	}
	bad := httptest.NewRequest(http.MethodPost, "/v1/lab/t1-a/reset", strings.NewReader(`{"entities":[]}`))
	bad.Header.Set(HeaderProject, "p1")
	bad.Header.Set(HeaderTrial, "t1")
	bad.Header.Set("Authorization", "Bearer "+Sign([]byte("another-secret-0123456789"), "p1", "t1"))
	rec = httptest.NewRecorder()
	f.ServeHTTP(rec, bad)
	if rec.Code != 401 {
		t.Fatalf("wrong key: %d", rec.Code)
	}
	if rec := signed(t, f, http.MethodPost, "/v1/lab/t2-a/reset", body, "p1", "t1"); rec.Code != 401 {
		t.Fatalf("run outside the trial: %d", rec.Code)
	}
	// The handshake needs no signature and names the auth scheme.
	rec = httptest.NewRecorder()
	f.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/lab/profile", nil))
	var hs map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &hs)
	if rec.Code != 200 || hs["auth"] != AuthScheme || hs["fixture_version"] == "" || hs["fingerprint"] == "" {
		t.Fatalf("handshake: %d %v", rec.Code, hs)
	}
	if rec := signed(t, f, http.MethodPost, "/v1/lab/t1-a/reset", body, "p1", "t1"); rec.Code != 200 {
		t.Fatalf("signed reset: %d %s", rec.Code, rec.Body)
	}
	// Another project with a valid signature for the same trial id cannot see the run.
	if rec := signed(t, f, http.MethodGet, "/v1/lab/t1-a/state", nil, "p2", "t1"); rec.Code != 404 {
		t.Fatalf("cross-project read: %d", rec.Code)
	}
	if rec := signed(t, f, http.MethodPost, "/v1/lab/t1-a/reset", body, "p2", "t1"); rec.Code != 404 {
		t.Fatalf("cross-project overwrite: %d", rec.Code)
	}
	// Real business keys and source evidence are refused.
	real := ent.Clone()
	real.LogicalID = "order_line:10482|1"
	if rec := signed(t, f, http.MethodPost, "/v1/lab/t1-b/reset", map[string]any{"entities": []sdk.EntityView{real}}, "p1", "t1"); rec.Code != 400 {
		t.Fatalf("non-lab id: %d", rec.Code)
	}
	withEv := ent.Clone()
	st := withEv.Sources["erp"]
	st.Evidence = []json.RawMessage{json.RawMessage(`{"event_id":"E1"}`)}
	withEv.Sources["erp"] = st
	if rec := signed(t, f, http.MethodPost, "/v1/lab/t1-b/reset", map[string]any{"entities": []sdk.EntityView{withEv}}, "p1", "t1"); rec.Code != 400 {
		t.Fatalf("evidence: %d", rec.Code)
	}
	// Per-project quota.
	f.MaxRunsPerProject = 1
	if rec := signed(t, f, http.MethodPost, "/v1/lab/t1-c/reset", body, "p1", "t1"); rec.Code != 429 {
		t.Fatalf("quota: %d", rec.Code)
	}
	// A fixture without a secret refuses every call.
	if rec := signed(t, NewFixture(ComposeDemo(), nil), http.MethodPost, "/v1/lab/t1-a/reset", body, "p1", "t1"); rec.Code != 401 {
		t.Fatalf("no secret: %d", rec.Code)
	}
}

func rawViews(t *testing.T, es ...sdk.EntityView) []json.RawMessage {
	t.Helper()
	out := []json.RawMessage{}
	for _, e := range es {
		b, _ := json.Marshal(e)
		out = append(out, b)
	}
	return out
}

func rawAction(t *testing.T, kind, adapter, lid, key string, params map[string]string, deps ...int) json.RawMessage {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"kind": kind, "adapter": adapter, "logical_id": lid, "params": params, "idempotency_key": key, "depends_on": deps})
	return b
}

func field(t *testing.T, views []json.RawMessage, lid, source, f string) string {
	t.Helper()
	for _, raw := range views {
		var e sdk.EntityView
		_ = json.Unmarshal(raw, &e)
		if e.LogicalID == lid {
			return e.Text(source, f)
		}
	}
	return ""
}

// The runner reads the baseline back from the lab and exercises restart, out-of-order and
// newer-version runs; the environment fingerprint is recorded (SF-FR-29, SF-T-26/27).
func TestRunnerRobustnessRuns(t *testing.T) {
	r, stop, err := StartInProcess()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	target := orderLine("00000000000000a1", "10", "8", map[string]string{"allocated": "10"})
	control := orderLine("00000000000000a2", "7", "7", nil)
	req := service.LabRequest{Project: "p1", Profile: Profile, RunID: "trl_1", Before: rawViews(t, target, control),
		Actions: []json.RawMessage{
			rawAction(t, "replay_event", "warehouse.replay-reservation@1", target.LogicalID, "k1", nil),
			rawAction(t, "recompute_view", "warehouse.recompute-view@1", target.LogicalID, "k2", nil, 0),
		},
		Negative: []json.RawMessage{rawAction(t, "compensating_event", "warehouse.naive-redelivery@1", target.LogicalID, "n1", map[string]string{"qty": "10"})}}
	res, err := r.Rehearse(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got := field(t, res.LabBefore, target.LogicalID, "warehouse", "reserved"); got != "8" {
		t.Fatalf("baseline read back: %q", got)
	}
	if field(t, res.After, target.LogicalID, "warehouse", "reserved") != "10" || field(t, res.After, target.LogicalID, "warehouse", "reserved_view") != "10" {
		t.Fatalf("after: %s", res.After)
	}
	if field(t, res.RestartAfter, target.LogicalID, "warehouse", "reserved") != "10" || res.RestartLedger["k1"] != 1 {
		t.Fatalf("restart: %v", res.RestartLedger)
	}
	// Reverse order: the view recompute is refused until the replay was applied.
	if len(res.ReorderRejections) != 1 || !strings.Contains(res.ReorderRejections[0], "out-of-order") {
		t.Fatalf("reorder rejections: %v", res.ReorderRejections)
	}
	// Newer upstream version: the plan pinned to the baseline is refused as stale.
	if field(t, res.ConflictBase, target.LogicalID, "erp", "quantity") != "11" || len(res.ConflictRejections) == 0 {
		t.Fatalf("conflict: base %s rejections %v", res.ConflictBase, res.ConflictRejections)
	}
	if field(t, res.ConflictAfter, target.LogicalID, "warehouse", "reserved") != "8" {
		t.Fatalf("a stale plan changed state: %s", res.ConflictAfter)
	}
	if res.NegativeLedger["n1"] != 1 || field(t, res.NegativeAfter, target.LogicalID, "warehouse", "reserved") != "18" {
		t.Fatalf("negative control: %v", res.NegativeLedger)
	}
	if field(t, res.After, control.LogicalID, "warehouse", "reserved") != "7" {
		t.Fatal("control entity changed")
	}
	if res.Environment.FixtureVersion == "" || !strings.HasPrefix(res.Environment.Fingerprint, "sha256:") || res.Environment.Auth != AuthScheme {
		t.Fatalf("environment: %+v", res.Environment)
	}
	// An adapter the profile does not implement is refused before any run.
	req.Actions = []json.RawMessage{rawAction(t, "replay_event", "shipping.replay-order-event@1", target.LogicalID, "k1", nil)}
	if _, err := r.Rehearse(context.Background(), req); service.AsError(err).Code != service.CodeUnsupported {
		t.Fatalf("unimplemented adapter: %v", err)
	}
	// Without the shared secret the lab refuses the calls.
	r2 := *r
	r2.Secret = []byte("not-the-lab-secret-0123456789")
	if _, err := r2.Rehearse(context.Background(), service.LabRequest{Project: "p1", Profile: Profile, RunID: "trl_2", Before: rawViews(t, target)}); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("wrong secret: %v", err)
	}
}

// A cause-injection experiment provisions the pre-fault state twice and delivers the event
// with and without the fault (SF-T-21).
func TestRunnerExperiment(t *testing.T) {
	r, stop, err := StartInProcess()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	target := orderLine("00000000000000a1", "10", "8", nil)
	control := orderLine("00000000000000a2", "7", "7", nil)
	res, err := r.Experiment(context.Background(), service.LabExperimentRequest{Project: "p1", Profile: Profile, RunID: "exp_1", Entities: rawViews(t, target, control),
		Target: target.LogicalID, Fault: "handler_failure", Params: map[string]string{"expected": "10"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.FaultAcknowledged || !res.ControlFaultFree {
		t.Fatalf("ack %v control %v", res.FaultAcknowledged, res.ControlFaultFree)
	}
	if field(t, res.InjectedPre, target.LogicalID, "warehouse", "reserved") != "0" || field(t, res.InjectedPre, target.LogicalID, "erp", "quantity") != "0" {
		t.Fatalf("pre-fault: %s", res.InjectedPre)
	}
	if field(t, res.InjectedAfter, target.LogicalID, "warehouse", "reserved") != "0" || field(t, res.ControlAfter, target.LogicalID, "warehouse", "reserved") != "10" {
		t.Fatalf("injected %s control %s", res.InjectedAfter, res.ControlAfter)
	}
	if field(t, res.InjectedAfter, control.LogicalID, "warehouse", "reserved") != "7" {
		t.Fatal("unaffected entity changed")
	}
	if _, err := r.Experiment(context.Background(), service.LabExperimentRequest{Project: "p1", Profile: Profile, RunID: "exp_2", Entities: rawViews(t, target), Target: target.LogicalID, Fault: "clock_skew"}); service.AsError(err).Code != service.CodeUnsupported {
		t.Fatalf("unknown fault: %v", err)
	}
}
