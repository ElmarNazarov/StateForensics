package service

import (
	"context"
	"encoding/json"
	"testing"
)

// bundle replay passes the case inputs recorded in
// replay.json (unknown_at_cutoff, unresolved, orphaned) to reconcile, so it reaches the
// pipeline's category; a bundle without them replays as before.
func TestReplayPassesCaseInputsToReconcile(t *testing.T) {
	for _, tc := range []struct {
		replay string
		want   bool
	}{
		{`{"logical_id":"x","rule_id":"r","cutoff":"2026-12-19T10:00:00Z","unknown_at_cutoff":{"x":{"entity_type":"t","sources":["wms"]}},"unresolved":{"t":["wms"]},"orphaned":{}}`, true},
		{`{"logical_id":"x","rule_id":"r","cutoff":"2026-12-19T10:00:00Z"}`, false},
	} {
		var got map[string]any
		call := func(ctx context.Context, op string, req, out any) error {
			var b []byte
			switch op {
			case "bundle_verify":
				b, _ = json.Marshal(map[string]any{"signer": "pk", "manifest": map[string]string{"case_id": "c"}, "files": map[string]string{"replay.json": tc.replay}})
			case "reconcile":
				raw, _ := json.Marshal(req)
				_ = json.Unmarshal(raw, &got)
				b = []byte(`{"findings":[]}`)
			default:
				b = []byte(`{}`)
			}
			return json.Unmarshal(b, out)
		}
		if _, err := ReplayBundle(context.Background(), call, []byte("zip"), []string{"pk"}); err != nil {
			t.Fatal(err)
		}
		_, hasU := got["unknown_at_cutoff"]
		_, hasR := got["unresolved"]
		if hasU != tc.want || hasR != tc.want {
			t.Fatalf("replay %s: reconcile request %v", tc.replay, got)
		}
	}
}
