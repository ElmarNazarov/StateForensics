package plugins_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/internal/lab/sdk"
	"github.com/stateforensics/stateforensics/internal/plugins"
	"github.com/stateforensics/stateforensics/internal/plugins/plugintest"
	"github.com/stateforensics/stateforensics/internal/service"
)

var labSecret = []byte("test-only-plugin-lab-secret-0123")

// startPluginLab serves plugin-lab@1 with the sample lab-adapter plugin (set_status@1),
// enabled for project p1 only.
func startPluginLab(t *testing.T) (string, domain.PluginManifest) {
	t.Helper()
	h, dir := host(t)
	m := plugintest.Install(t, dir, plugintest.LabID, plugintest.Build(t, plugintest.LabID), nil)
	m.Approved, m.Projects = true, []string{"p1"}
	p := &plugins.LabProfile{Host: h, Secret: labSecret,
		Resolve: func(_ context.Context, project, adapter string) (domain.PluginManifest, error) {
			if adapter != "set_status@1" || project != "p1" {
				return domain.PluginManifest{}, errors.New("not enabled")
			}
			return m, nil
		},
		List: func(context.Context) ([]domain.PluginManifest, error) { return []domain.PluginManifest{m}, nil }}
	base, stop, err := plugins.StartLabProfile(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return base, m
}

// call sends a lab call signed for project and trial (an empty trial sends it unsigned).
func call(t *testing.T, method, url, project, trial string, body any) (int, map[string]any) {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, url, rd)
	if trial != "" {
		req.Header.Set(sdk.HeaderProject, project)
		req.Header.Set(sdk.HeaderTrial, trial)
		req.Header.Set("Authorization", "Bearer "+sdk.Sign(labSecret, project, trial))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

const labEnt = "order_line:lab-00000000000000c1"

func entity(status string) map[string]any {
	return map[string]any{"logical_id": labEnt, "entity_type": "order_line", "identity": "resolved", "parent": nil, "status": status,
		"sources": map[string]any{"erp": map[string]any{"present": true, "fields": map[string]any{"quantity": map[string]any{"t": "dec", "v": "10"}}, "evidence": []any{}}}}
}

// SF-FR-28 / SF-FR-37: the plugin-lab@1 profile executes approved lab-adapter plugins in the
// sandbox with the fixture service's guards: signed per-trial calls, per-project runs,
// synthetic ids, retries deduplicated, outbound effects mocked, and direct or manual adapters
// refused.
func TestLabProfileRunsAdapterPlugin(t *testing.T) {
	base, _ := startPluginLab(t)
	run := base + "/v1/lab/t1-run1"
	if c, _ := call(t, "POST", run+"/reset", "p1", "", map[string]any{"entities": []any{entity("APPROVED")}}); c != 401 {
		t.Fatalf("unsigned reset: %d, want 401", c)
	}
	if c, _ := call(t, "POST", base+"/v1/lab/other-run/reset", "p1", "t1", map[string]any{"entities": []any{entity("APPROVED")}}); c != 401 {
		t.Fatalf("run outside the trial: %d, want 401", c)
	}
	real := entity("APPROVED")
	real["logical_id"] = "order_line:10482-1"
	if c, _ := call(t, "POST", run+"/reset", "p1", "t1", map[string]any{"entities": []any{real}}); c != 400 {
		t.Fatalf("a real business key was provisioned: %d", c)
	}
	if c, _ := call(t, "POST", run+"/reset", "p1", "t1", map[string]any{"entities": []any{entity("APPROVED")}}); c != 200 {
		t.Fatalf("reset: %d", c)
	}
	// Another project cannot see or change the run.
	if c, _ := call(t, "GET", run+"/state", "p2", "t1", nil); c != 404 {
		t.Fatalf("other project's state: %d, want 404", c)
	}
	act := map[string]any{"logical_id": labEnt, "params": map[string]string{"status": "SHIPPED"}, "idempotency_key": "k1"}
	if c, out := call(t, "POST", run+"/actions/set_status@1", "p1", "t1", act); c != 200 || out["applied"] != true {
		t.Fatalf("apply: %d %v", c, out)
	}
	if c, out := call(t, "POST", run+"/actions/set_status@1", "p1", "t1", act); c != 200 || out["deduplicated"] != true {
		t.Fatalf("retry: %d %v", c, out)
	}
	if c, _ := call(t, "POST", run+"/actions/other@1", "p1", "t1", act); c != 404 {
		t.Fatalf("unknown adapter: %d", c)
	}
	for _, a := range []string{"erp.direct-update@1", "manual.correct-quantity@1"} {
		if c, _ := call(t, "POST", run+"/actions/"+a, "p1", "t1", act); c != 403 {
			t.Fatalf("%s: %d, want 403", a, c)
		}
	}
	// Ordering and stale pins are refused by the host, before the plugin runs.
	if c, out := call(t, "POST", run+"/actions/set_status@1", "p1", "t1", map[string]any{"logical_id": labEnt, "params": map[string]string{"status": "X"}, "idempotency_key": "k3", "after": []string{"k2"}}); c != 409 || !strings.Contains(out["message"].(string), "out-of-order") {
		t.Fatalf("out of order: %d %v", c, out)
	}
	if c, out := call(t, "POST", run+"/actions/set_status@1", "p1", "t1", map[string]any{"logical_id": labEnt, "params": map[string]string{"status": "X"}, "idempotency_key": "k4", "precondition_digest": "sha256:old"}); c != 409 || !strings.Contains(out["message"].(string), "stale precondition") {
		t.Fatalf("stale pin: %d %v", c, out)
	}
	resp, err := http.NewRequest("GET", run+"/state", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Header.Set(sdk.HeaderProject, "p1")
	resp.Header.Set(sdk.HeaderTrial, "t1")
	resp.Header.Set("Authorization", "Bearer "+sdk.Sign(labSecret, "p1", "t1"))
	r, err := http.DefaultClient.Do(resp)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var st struct {
		Entities []map[string]any      `json:"entities"`
		Outbound []plugins.LabOutbound `json:"outbound"`
		Ledger   map[string]int        `json:"ledger"`
	}
	_ = json.NewDecoder(r.Body).Decode(&st)
	if len(st.Entities) != 1 || st.Entities[0]["status"] != "SHIPPED" || st.Ledger["k1"] != 1 || len(st.Ledger) != 1 {
		t.Fatalf("state: %+v", st)
	}
	for _, o := range st.Outbound {
		if !o.Mocked || o.Target != "mock://outbox" {
			t.Fatalf("outbound not mocked: %+v", o)
		}
	}
}

// SF-FR-28 / SF-T-27: plugin-lab@1 works end to end through the lab runner: the handshake
// describes the approved plugin's actions and the authentication scheme, the main, fresh,
// restart, reorder and newer-version runs execute, the out-of-order delivery and the action
// pinned to a superseded version are refused, every planned action is acknowledged and the
// plugin's effect is in the after-state.
func TestPluginLabThroughRunner(t *testing.T) {
	base, m := startPluginLab(t)
	r := &lab.Runner{Profiles_: map[string]string{plugins.LabProfileName: base}, HTTP: &http.Client{}, Secret: labSecret}
	info, err := r.Describe(context.Background(), plugins.LabProfileName)
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if _, ok := info.Adapters["set_status@1"]; !ok || !strings.Contains(info.Adapters["set_status@1"].Description, plugins.ID(m)) || !strings.HasPrefix(info.Fingerprint, "sha256:") {
		t.Fatalf("handshake adapters: %+v", info)
	}
	ent, _ := json.Marshal(entity("APPROVED"))
	a0, _ := json.Marshal(map[string]any{"kind": "replay_event", "adapter": "set_status@1", "logical_id": labEnt, "params": map[string]string{"status": "SHIPPED"}, "idempotency_key": "k1"})
	a1, _ := json.Marshal(map[string]any{"kind": "recompute_view", "adapter": "set_status@1", "logical_id": labEnt, "params": map[string]string{"status": "SHIPPED"}, "idempotency_key": "k2", "depends_on": []int{0}})
	req := service.LabRequest{Project: "p1", Profile: plugins.LabProfileName, RunID: "trl_1", Before: []json.RawMessage{ent}, Actions: []json.RawMessage{a0, a1}}
	res, err := r.Rehearse(context.Background(), req)
	if err != nil {
		t.Fatalf("rehearse: %v", err)
	}
	status := func(views []json.RawMessage) string {
		if len(views) != 1 {
			return "?"
		}
		var e map[string]any
		_ = json.Unmarshal(views[0], &e)
		s, _ := e["status"].(string)
		return s
	}
	if res.Environment.Auth != sdk.AuthScheme || res.Environment.Network != "isolated" {
		t.Fatalf("environment: %+v", res.Environment)
	}
	if status(res.LabBefore) != "APPROVED" || status(res.After) != "SHIPPED" || status(res.IdempotentAfter) != "SHIPPED" || status(res.FreshAfter) != "SHIPPED" || status(res.RestartAfter) != "SHIPPED" {
		t.Fatalf("runs: before %s after %s repeat %s fresh %s restart %s", status(res.LabBefore), status(res.After), status(res.IdempotentAfter), status(res.FreshAfter), status(res.RestartAfter))
	}
	if res.Acknowledged != 2 || len(res.Conflicts) != 0 || len(res.PolicyRejections) != 0 {
		t.Fatalf("main run: acknowledged %d conflicts %v denied %v", res.Acknowledged, res.Conflicts, res.PolicyRejections)
	}
	if res.Ledger["k1"] != 1 || res.Ledger["k2"] != 0 && res.Ledger["k2"] != 1 || res.RestartLedger["k1"] != 1 {
		t.Fatalf("ledgers: %v restart %v", res.Ledger, res.RestartLedger)
	}
	if len(res.ReorderRejections) == 0 || !strings.Contains(strings.Join(res.ReorderRejections, ";"), "out-of-order") {
		t.Fatalf("reverse-order delivery was not refused: %v", res.ReorderRejections)
	}
	if len(res.ConflictRejections) != 2 || status(res.ConflictAfter) != "APPROVED" {
		t.Fatalf("newer version: rejections %v, status after %s", res.ConflictRejections, status(res.ConflictAfter))
	}
	for _, o := range res.Outbound {
		if !o.Mocked {
			t.Fatalf("live outbound: %+v", o)
		}
	}
	// A project the plugin is not enabled for gets no adapter.
	req.Project, req.RunID = "p2", "trl_2"
	if _, err := r.Rehearse(context.Background(), req); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("plugin run for a project it is not enabled for: %v", err)
	}
	// A runner without the lab's secret is refused.
	bad := &lab.Runner{Profiles_: r.Profiles_, HTTP: &http.Client{}, Secret: []byte("not-the-lab-secret-0123456789")}
	req.Project, req.RunID = "p1", "trl_3"
	if _, err := bad.Rehearse(context.Background(), req); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("wrong secret: %v", err)
	}
}
