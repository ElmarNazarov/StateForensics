package plugins_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/plugins"
	"github.com/stateforensics/stateforensics/internal/plugins/plugintest"
)

// The plugin-lab@1 profile executes approved lab-adapter plugins in the sandbox: state changes
// stay in the lab, retries with the same idempotency key are deduplicated and every outbound
// effect targets the mock sink.
func TestLabProfileRunsAdapterPlugin(t *testing.T) {
	h, dir := host(t)
	m := plugintest.Install(t, dir, plugintest.LabID, plugintest.Build(t, plugintest.LabID), nil)
	p := &plugins.LabProfile{Host: h, Resolve: func(_ context.Context, adapter string) (domain.PluginManifest, error) {
		if adapter != "set_status@1" {
			return domain.PluginManifest{}, context.Canceled
		}
		return m, nil
	}}
	base, stop, err := plugins.StartLabProfile(p)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	post := func(path string, body any) (int, map[string]any) {
		b, _ := json.Marshal(body)
		resp, err := http.Post(base+path, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if c, _ := post("/v1/lab/run1/reset", map[string]any{"entities": []any{map[string]any{"logical_id": "o1", "status": "APPROVED"}}}); c != 200 {
		t.Fatalf("reset: %d", c)
	}
	act := map[string]any{"logical_id": "o1", "params": map[string]string{"status": "SHIPPED"}, "idempotency_key": "k1"}
	if c, out := post("/v1/lab/run1/actions/set_status@1", act); c != 200 || out["applied"] != true {
		t.Fatalf("apply: %d %v", c, out)
	}
	if c, out := post("/v1/lab/run1/actions/set_status@1", act); c != 200 || out["deduplicated"] != true {
		t.Fatalf("retry: %d %v", c, out)
	}
	if c, _ := post("/v1/lab/run1/actions/other@1", act); c != 404 {
		t.Fatalf("unknown adapter: %d", c)
	}
	resp, err := http.Get(base + "/v1/lab/run1/state")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st struct {
		Entities []map[string]any      `json:"entities"`
		Outbound []plugins.LabOutbound `json:"outbound"`
		Ledger   map[string]int        `json:"ledger"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&st)
	if len(st.Entities) != 1 || st.Entities[0]["status"] != "SHIPPED" || st.Ledger["k1"] != 1 {
		t.Fatalf("state: %+v", st)
	}
	for _, o := range st.Outbound {
		if !o.Mocked || o.Target != "mock://outbox" {
			t.Fatalf("outbound not mocked: %+v", o)
		}
	}
}
