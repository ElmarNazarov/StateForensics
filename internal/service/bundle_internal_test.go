package service

import (
	"context"
	"encoding/json"
	"testing"
)

// A short restricted value is matched as a token, but not against
// ledger positions and generated identifiers (offsets, partitions, generated event ids such as
// snap:<read>:<n>, partition/offset deliveries in the graph) or timestamps. It is still found
// in data positions: a field value or an identifier derived from data (a logical id).
func TestLeakIgnoresStructuralTokens(t *testing.T) {
	tok := &tokenizer{salt: "s", restricted: map[string]map[string]bool{"erp": {"pin": true}}, clear: map[string]bool{}}
	ev := json.RawMessage(`{"event_id":"snap:0000000001-abc:12","source":"erp","partition":"snapshot:0000000001-abc","offset":"12","observed_time":"2026-12-19T10:00:00Z",` +
		`"event_time":"2026-12-19T10:00:00Z","logical_entity_id":"order_line:10482|1","fields":{"pin":{"t":"str","v":"12"},"qty":{"t":"int","v":7}}}`)
	evs := tok.events([]json.RawMessage{ev})
	clean := []map[string]string{
		{"path": "events.jsonl", "content": jsonl(evs)},
		{"path": "graph.json", "content": `{"nodes":[{"id":"ev:erp:snap:0000000001-abc:12","label":"erp UPDATE snap:0000000001-abc:12","deliveries":["snapshot:0000000001-abc/12"]}],"created_at":"2026-12-12T12:12:12Z"}`},
		{"path": "replay.json", "content": `{"cutoff":"2026-12-12T00:00:00Z","logical_id":"order_line:10482|1"}`},
	}
	if leak := tok.leak(clean); leak != "" {
		t.Fatalf("structural token matched as a leak in %s", leak)
	}
	for _, bad := range []map[string]string{
		{"path": "views.jsonl", "content": `{"logical_id":"order_line:12|1"}`},
		{"path": "finding.json", "content": `{"expected":{"t":"str","v":"12"}}`},
		{"path": "hypotheses.json", "content": `[{"text":"pin 12 differs"}]`},
		{"path": "notes.txt", "content": "offset 12"},
	} {
		if leak := tok.leak(append(clean, bad)); leak != bad["path"] {
			t.Fatalf("restricted value in %s not detected (got %q)", bad["path"], leak)
		}
	}
	// A declared event id is data: when it carries the restricted value it is not skipped.
	tok2 := &tokenizer{salt: "s", restricted: map[string]map[string]bool{"erp": {"pin": true}}, clear: map[string]bool{}}
	ev2 := json.RawMessage(`{"event_id":"E-12","source":"erp","partition":"p0","offset":"3","fields":{"pin":{"t":"str","v":"12"}}}`)
	if leak := tok2.leak([]map[string]string{{"path": "events.jsonl", "content": jsonl(tok2.events([]json.RawMessage{ev2}))}}); leak != "events.jsonl" {
		t.Fatalf("restricted value inside a declared event id not detected (got %q)", leak)
	}
}

// Bundle replay passes the case inputs recorded in
// replay.json (unknown_at_cutoff, unresolved, orphaned) to reconcile, so it reaches the
// pipeline's category; a bundle without them still replays, without those inputs.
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
