package service_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
)

// Conformance of real engine output with schemas/evidence/evidence-graph.v1.schema.json
// (SF-FR-19..22, SF-FR-24): the graph, timeline, hypotheses, divergence point and impact the
// engine produces for a synthetic case that exercises every node and edge kind, and for the
// S1 investigation stored by the service.

func evidenceSchema(t *testing.T) *jsonschema.Resolved {
	t.Helper()
	raw, err := os.ReadFile("../../schemas/evidence/evidence-graph.v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("schema: %v", err)
	}
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatalf("resolve schema: %v", err)
	}
	return rs
}

// evidenceDoc is the schema's document: the graph's fields plus timeline and explain results.
func evidenceDoc(t *testing.T, graph json.RawMessage, extra map[string]json.RawMessage) map[string]any {
	t.Helper()
	doc := map[string]any{}
	if err := json.Unmarshal(graph, &doc); err != nil {
		t.Fatalf("graph: %v", err)
	}
	for k, v := range extra {
		var x any
		if err := json.Unmarshal(v, &x); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		doc[k] = x
	}
	return doc
}

func synthEvent(source, id, lid, t string, extra map[string]any) map[string]any {
	e := map[string]any{"event_id": id, "source": source, "partition": "p0", "op": "UPDATE", "entity_type": "order_line", "source_key_ref": "tok-" + id,
		"schema_version": "v1", "event_time": t, "observed_time": t, "clock_uncertainty_ms": 1000, "fields": map[string]any{}, "classification": "synthetic", "digest": "sha256:" + id}
	if lid != "" {
		e["logical_entity_id"] = lid
	}
	for k, v := range extra {
		e[k] = v
	}
	return e
}

func str(v string) map[string]any { return map[string]any{"t": "str", "v": v} }

// richCase covers outbox → consumer, correlation groups and producer refs, trace spans,
// handlers, snapshots/observed state, a declared gap, a clock conflict, a crosswalk identity
// outside its validity, a missing cause and per-source completeness.
func richCase() (map[string]any, map[string]any) {
	const t0 = "2026-12-20T00:00:00Z"
	events := []any{
		synthEvent("erp", "E1", "order_line:1", t0, map[string]any{"offset": "1", "transaction_ref": "t-1", "fields": map[string]any{"status": str("APPROVED")}}),
		synthEvent("erp", "O1", "", t0, map[string]any{"offset": "2", "transaction_ref": "t-1", "entity_type": "outbox"}),
		synthEvent("warehouse", "W1", "order_line:1", "2026-12-20T00:00:05Z", map[string]any{"offset": "7", "causation_ref": "erp:O1", "correlation_ref": "conv-7",
			"trace_ref": "tr-1", "span_ref": "s2", "parent_span_ref": "s1", "fields": map[string]any{"status": str("FAILED"), "handler": str("reserve-batch")}}),
		synthEvent("warehouse", "W2", "order_line:2", "2026-12-20T00:00:06Z", map[string]any{"offset": "8", "causation_ref": "erp:O1"}),
		synthEvent("crm", "C1", "order_line:1", "2026-12-20T00:00:20Z", map[string]any{"offset": "3", "correlation_ref": "conv-7", "trace_ref": "tr-1", "span_ref": "s1"}),
		// Shares only the correlation id with W1 and C1: context, a dependency hypothesis at most.
		synthEvent("logistics", "L1", "order_line:1", "2026-12-20T00:00:40Z", map[string]any{"offset": "1", "correlation_ref": "conv-7"}),
		synthEvent("tms", "T1", "order_line:1", "2026-12-19T23:59:00Z", map[string]any{"offset": "1", "causation_ref": "warehouse:W1"}),
		synthEvent("onec", "X1", "order_line:1", "2026-12-20T00:00:10Z", map[string]any{"op": "SNAPSHOT"}),
		synthEvent("file", "F1", "order_line:1", "2026-12-20T00:00:30Z", map[string]any{"op": "OBSERVE", "causation_ref": "lost-1"}),
	}
	graph := map[string]any{
		"events":  events,
		"gaps":    []any{map[string]any{"source": "warehouse", "partition": "p0", "from": "9", "to": "12", "reason": "offset gap"}},
		"parents": map[string]any{},
		"focus":   []string{"order_line:1"},
		"identity": []any{
			map[string]any{"source": "erp", "event_id": "E1", "logical_id": "order_line:1", "method": "composite"},
			map[string]any{"source": "onec", "event_id": "X1", "logical_id": "order_line:1", "method": "crosswalk", "valid_from": "2026-12-20T00:00:30Z"},
		},
		"crosswalk_revision": 3,
		"completeness":       map[string]any{"erp": map[string]any{"status": "complete"}, "warehouse": map[string]any{"status": "watermark", "watermark": "2026-12-20T00:00:50Z"}},
		"cutoff":             "2026-12-20T01:00:00Z",
	}
	finding := map[string]any{"finding_id": "f-1", "signature": "sig-1", "category": "CONFIRMED_MISMATCH", "status": "confirmed", "logical_id": "order_line:1",
		"entity_type": "order_line", "rule_id": "r", "rule_version": 1, "authority": "erp", "authority_version": 1,
		"expected": map[string]any{"t": "dec", "v": "10"}, "actual": map[string]any{"t": "dec", "v": "8"}, "severity": "high",
		"cutoff": "2026-12-20T01:00:00Z", "comparable_cutoff": "2026-12-20T01:00:00Z", "revision": 1, "reason": "reserved differs", "unknowns": []any{}, "occurrences": []any{},
		"evidence": []any{map[string]any{"source": "erp", "event_id": "E1", "digest": "sha256:E1"}, map[string]any{"source": "warehouse", "event_id": "W1", "digest": "sha256:W1"}}}
	graph["findings"] = []any{finding}
	return graph, finding
}

func TestEngineEvidenceOutputConformsToSchema(t *testing.T) {
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	rs := evidenceSchema(t)
	ctx := context.Background()
	eng := engine.New()
	graphIn, finding := richCase()
	var g struct {
		Graph    json.RawMessage `json:"graph"`
		Timeline json.RawMessage `json:"timeline"`
	}
	if err := eng.Call(ctx, "graph", graphIn, &g); err != nil {
		t.Fatal(err)
	}
	var ex struct {
		Hypotheses json.RawMessage `json:"hypotheses"`
		Impact     json.RawMessage `json:"impact"`
		Divergence json.RawMessage `json:"divergence"`
	}
	sibling := map[string]any{}
	for k, v := range finding {
		sibling[k] = v
	}
	sibling["finding_id"], sibling["logical_id"], sibling["signature"] = "f-2", "order_line:2", "sig-2"
	if err := eng.Call(ctx, "explain", map[string]any{"finding": finding, "graph": graphIn, "all_findings": []any{finding, sibling}, "incomplete_sources": []string{"warehouse"}}, &ex); err != nil {
		t.Fatal(err)
	}
	doc := evidenceDoc(t, g.Graph, map[string]json.RawMessage{"timeline": g.Timeline, "hypotheses": ex.Hypotheses, "impact": ex.Impact, "divergence": ex.Divergence})
	if err := rs.Validate(doc); err != nil {
		t.Fatalf("engine output does not conform to the evidence schema: %v", err)
	}
	// The case must actually exercise the contract (a vacuous document proves nothing).
	seen := map[string]bool{}
	for _, n := range doc["nodes"].([]any) {
		seen["node:"+n.(map[string]any)["kind"].(string)] = true
	}
	for _, e := range doc["edges"].([]any) {
		em := e.(map[string]any)
		seen["edge:"+em["edge_kind"].(string)] = true
		if em["direction"] == nil {
			t.Fatalf("edge without direction: %v", em)
		}
		for _, f := range em["conflict_flags"].([]any) {
			seen["flag:"+f.(string)] = true
		}
		if em["clock"] != nil {
			seen["clock:"+em["clock"].(string)] = true
		}
		if xw, ok := em["crosswalk"].(map[string]any); ok {
			seen["crosswalk:"+xw["validity"].(string)] = true
		}
	}
	for _, want := range []string{"node:event", "node:queue_message", "node:span", "node:handler", "node:correlation", "node:source_record", "node:state", "node:transaction",
		"node:snapshot_gap", "node:missing_event", "node:entity_version", "node:rule_outcome", "edge:outbox", "edge:explicit_causation", "edge:trace_parent", "edge:trace_member",
		"edge:correlation", "edge:dependency_hypothesis", "edge:handled_by", "edge:transaction", "edge:offset_contiguous", "edge:identity", "flag:clock_conflict",
		"flag:crosswalk_invalid", "clock:consistent", "clock:conflict", "crosswalk:outside_validity", "crosswalk:not_applicable"} {
		if !seen[want] {
			t.Errorf("synthetic case does not exercise %s", want)
		}
	}
	if doc["divergence"] == nil || len(doc["coverage"].([]any)) == 0 {
		t.Fatalf("divergence and coverage expected: %v %v", doc["divergence"], doc["coverage"])
	}
	if doc["impact"].(map[string]any)["linked"] == nil {
		t.Fatal("graph-linked impact expected")
	}

	// Negative: the schema rejects drift (an unknown edge kind or an undeclared field).
	bad := evidenceDoc(t, g.Graph, nil)
	bad["edges"] = append(bad["edges"].([]any), map[string]any{"src": "a", "dst": "b", "edge_kind": "time_causation", "confidence": "observed"})
	if err := rs.Validate(bad); err == nil {
		t.Fatal("schema accepted an unknown edge kind")
	}
	bad = evidenceDoc(t, g.Graph, nil)
	bad["nodes"].([]any)[0].(map[string]any)["guess"] = "x"
	if err := rs.Validate(bad); err == nil {
		t.Fatal("schema accepted an undeclared node field")
	}
}

func TestS1InvestigationConformsToSchema(t *testing.T) {
	w := setup(t, s1ERP, `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}`+"\n"+
		`{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}`+"\n")
	rs := evidenceSchema(t)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	w.reconcile(t, "2026-12-19T10:30:00Z")
	fs, _ := must2(w.svc.ListFindings(w.alice, w.project, service.FindingFilter{Category: "CONFIRMED_MISMATCH"}))
	if len(fs) != 1 {
		t.Fatalf("expected one confirmed mismatch, got %+v", fs)
	}
	inv := m(w.svc.Investigate(w.alice, w.project, fs[0].ID, service.InvestigateRequest{}))
	doc := evidenceDoc(t, inv.Graph, map[string]json.RawMessage{"timeline": inv.Timeline, "hypotheses": inv.Hypotheses, "impact": inv.Impact, "divergence": inv.Divergence})
	if err := rs.Validate(doc); err != nil {
		t.Fatalf("stored investigation does not conform to the evidence schema: %v", err)
	}
	// The service passes identity provenance and completeness into the graph.
	if !strings.Contains(string(inv.Graph), `"logical_entity_id via composite"`) {
		t.Fatalf("identity provenance missing from the investigation graph: %s", inv.Graph)
	}
	var cov struct {
		Coverage []struct {
			Source string `json:"source"`
			Status string `json:"status"`
		} `json:"coverage"`
	}
	if err := json.Unmarshal(inv.Graph, &cov); err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{}
	for _, c := range cov.Coverage {
		statuses[c.Source] = c.Status
	}
	if statuses["erp"] == "" || statuses["erp"] == "not_declared" {
		t.Fatalf("source coverage from the run's completeness expected: %+v", cov.Coverage)
	}
	if len(inv.Divergence) == 0 || string(inv.Divergence) == "null" {
		t.Fatal("divergence point expected for a confirmed mismatch")
	}
}
