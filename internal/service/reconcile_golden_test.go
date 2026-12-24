package service_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

// SF-NFR-01 regression guard: the memory work on ingestion, the ledger and reconciliation
// (event bodies on disk, findings streamed) must not change a result. A fixed synthetic
// ERP ↔ warehouse dataset (matched, mismatched, missing, extra and updated lines) is
// imported from files and reconciled; the reconciliation's digests, its summary and the
// findings artifact are pinned to the values recorded before that work.
func TestReconciliationResultsArePinned(t *testing.T) {
	dir := t.TempDir()
	var erp, wms strings.Builder
	line := func(b *strings.Builder, v map[string]any) {
		raw, _ := json.Marshal(v)
		b.Write(raw)
		b.WriteByte('\n')
	}
	for i := 0; i < 2000; i++ {
		order, ln, qty := fmt.Sprintf("SO%06d", i/4), fmt.Sprint(i%4+1), 1+(i*7919)%97
		ts := fmt.Sprintf("2026-12-18T%02d:%02d:%02dZ", 6+(i/3600)%4, (i/60)%60, i%60)
		line(&erp, map[string]any{"event_id": fmt.Sprintf("erp-%d", i), "order_no": order, "line": ln, "qty": fmt.Sprint(qty), "status": "APPROVED", "ts": ts})
		w := func(id string, q int, ts string) {
			line(&wms, map[string]any{"event_id": id, "external_order_id": order, "line_no": ln, "reserved_qty": fmt.Sprint(q), "status": "RESERVED", "causation_id": fmt.Sprintf("erp-%d", i), "ts": ts})
		}
		switch i % 25 {
		case 0: // missing in the warehouse
		case 1:
			w(fmt.Sprintf("wms-%d", i), qty+3, ts) // mismatch
		case 2:
			w(fmt.Sprintf("wms-%d", i), qty+1, ts) // corrected later the same morning
			w(fmt.Sprintf("wms-%db", i), qty, "2026-12-18T11:00:00Z")
		default:
			w(fmt.Sprintf("wms-%d", i), qty, ts)
		}
	}
	for i := 0; i < 30; i++ { // reservations with no ERP line
		line(&wms, map[string]any{"event_id": fmt.Sprintf("wms-x%d", i), "external_order_id": fmt.Sprintf("SX%05d", i), "line_no": "1", "reserved_qty": "2", "status": "RESERVED", "ts": "2026-12-18T07:00:00Z"})
	}
	if err := os.WriteFile(filepath.Join(dir, "erp.jsonl"), []byte(erp.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wms.jsonl"), []byte(wms.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := newSvcAt(t, dir)
	alice, bob := as("alice"), as("bob")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "golden"}))
	if err := svc.AddMember(alice, prj.ID, "bob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	specs := []domain.SourceSpec{
		{SourceID: "erp", Adapter: "jsonl-v1", Location: "erp.jsonl", SchemaVersion: "erp-v1", Scope: domain.SourceScope{EntityType: "order_line"},
			Keys:    map[string][]string{"order_line": {"order_no", "line"}},
			Fields:  map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}, "qty": {Type: "integer"}, "status": {Type: "string"}},
			EventID: domain.EventIDSpec{Field: "event_id"}, Time: domain.TimeSpec{ObservedZone: "UTC", EventTimeField: "ts"}, Completeness: "declared-complete"},
		{SourceID: "warehouse", Adapter: "jsonl-v1", Location: "wms.jsonl", SchemaVersion: "wms-v1", Scope: domain.SourceScope{EntityType: "reservation"},
			Keys:    map[string][]string{"reservation": {"external_order_id", "line_no"}},
			Fields:  map[string]domain.FieldDef{"external_order_id": {Type: "id"}, "line_no": {Type: "id"}, "reserved_qty": {Type: "integer"}, "status": {Type: "string"}},
			EventID: domain.EventIDSpec{Field: "event_id", CausationField: "causation_id"}, Time: domain.TimeSpec{ObservedZone: "UTC", EventTimeField: "ts"}, Completeness: "declared-complete"},
	}
	for _, spec := range specs {
		src := m(svc.CreateSource(alice, prj.ID, spec))
		approveSrc(t, svc, alice, prj.ID, src.ID)
		m(svc.Ingest(alice, prj.ID, src.ID, 0))
	}
	var doc service.RuleDoc
	if err := json.Unmarshal([]byte(`{"name": "golden", "entityTypes": {"order_line": {"key": ["order_no", "line"], "sources": {
		"erp": {"entityType": "order_line", "fieldMap": {"quantity": "qty"}},
		"warehouse": {"entityType": "reservation", "fieldMap": {"order_no": "external_order_id", "line": "line_no", "reserved": "reserved_qty"}}}}},
		"authorities": [{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1, "lifecycle": {"field": "status", "in": ["APPROVED"]}}],
		"invariants": [{"id": "warehouse-reserved-eq-erp-qty", "version": 1, "entityType": "order_line", "status": "approved",
			"statement": {"op": "eq", "args": [{"field": "reserved", "source": "warehouse"}, {"authority": "quantity"}]},
			"lagSeconds": 0, "requires": ["erp", "warehouse"], "severity": "high"}]}`), &doc); err != nil {
		t.Fatal(err)
	}
	rs := m(svc.CreateRuleSet(alice, prj.ID, doc))
	m(svc.ApproveRuleSet(bob, prj.ID, rs.ID))
	job := m(svc.StartReconciliation(alice, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID, Cutoff: "2026-12-18T10:30:00Z"}, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("job: %s %s", job.State, job.Error)
	}
	var jr struct {
		ReconciliationID string `json:"reconciliation_id"`
	}
	_ = json.Unmarshal(job.Result, &jr)
	rec := m(svc.GetReconciliation(alice, prj.ID, jr.ReconciliationID))
	summary, _ := json.Marshal(rec.Summary)
	// The findings artifact without its evidence references: event digests and source key
	// tokens depend on the project's random salt and the import path, the rest does not.
	raw, err := svc.CAS.Get(alice, "sanitized", rec.Parameters["findings_artifact"])
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	lines := 0
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var f map[string]any
		if err := json.Unmarshal([]byte(l), &f); err != nil {
			t.Fatal(err)
		}
		delete(f, "evidence")
		delete(f, "occurrences")
		b, _ := json.Marshal(f)
		h.Write(append(b, '\n'))
		lines++
	}
	got := map[string]any{
		"digest":         rec.Digest,
		"result_digest":  rec.ResultDigest,
		"lineage_digest": rec.LineageDigest,
		"event_count":    rec.EventCount,
		"entity_count":   rec.EntityCount,
		"summary":        string(summary),
		"findings":       lines,
		"findings_core":  hex.EncodeToString(h.Sum(nil)),
	}
	// Recorded with the code before the memory work; never edit these to make a change pass.
	want := map[string]any{
		"digest":         "sha256:2d725367767b28a3764aa2f2715b8e6f1ac2db77d1faa45f46f26b962c297fee",
		"result_digest":  "sha256:f3b0d7ee8f1de5cadfc36e76465346946d3b9386360126dc4e700f0c715b29b7",
		"lineage_digest": "sha256:74a2607041ae098378c18896bb9ca5740c081f83f76d5687d8c28f233625be93",
		"event_count":    4030,
		"entity_count":   2030,
		"findings":       2030,
		"findings_core":  "2c52436278e23e12a6eba40272b9a397142c39cba59427e7d07c0648de291d45",
		"summary": `{"by_category":{"CONFIRMED_MISMATCH":240,"MATCHED":1760,"UNKNOWN_RULE":30},"entities":2030,"evaluations":2030,` +
			`"impact":{"warehouse-reserved-eq-erp-qty@1:ConfirmedMismatch":240,"warehouse-reserved-eq-erp-qty@1:UnknownRule":30},"incomplete_sources":[],"not_applicable":0}`,
	}
	for k, v := range want {
		if fmt.Sprint(got[k]) != fmt.Sprint(v) {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}
