package service_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/service"
)

// Source completeness and reconciliation cutoff (SF-FR-18/§8.3): absence is only inferred
// from a source that is complete for the scope that was actually read.

// a quarantined record must not turn into "expected record missing in complete
// source"; the source is not complete for the scope it rejected.
func TestQuarantineLowersCompleteness(t *testing.T) {
	wms := `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z","drift_column":"x"}
`
	w := setup(t, s1ERP, wms)
	w.ingest(t, w.erp)
	r := w.ingest(t, w.wms)
	if r.Batch.Quarantined != 1 {
		t.Fatalf("expected the drifted row to be quarantined: %+v", r.Batch)
	}
	if r.Completeness == "declared-complete" {
		t.Fatalf("a batch with quarantined records must not be complete, got %q", r.Completeness)
	}
	got := w.reconcile(t, "2026-12-19T10:30:00Z")
	if got["order_line:10483|1"] == "CONFIRMED_MISMATCH" {
		t.Fatalf("quarantined WMS row became a confirmed mismatch: %v", got)
	}
	if got["order_line:10483|1"] != "SOURCE_GAP" {
		t.Fatalf("want SOURCE_GAP for the entity whose record was quarantined, got %v", got)
	}
}

// an ingest that stops before the connector reports Done is partial.
func TestPartlyReadSourceIsNotComplete(t *testing.T) {
	var b strings.Builder
	b.WriteString("order_no,line,qty,status,updated_at\n")
	for i := 0; i < 5003; i++ {
		b.WriteString(strconv.Itoa(20000+i) + ",1,1,APPROVED,2026-12-19T10:00:00Z\n")
	}
	w := setup(t, b.String(), "")
	r, err := w.svc.Ingest(w.alice, w.project, w.erp.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Completeness != "partial" || w.source(t, w.erp).Completeness != "partial" {
		t.Fatalf("max_pages stop before Done must be partial: batch=%q source=%q", r.Completeness, w.source(t, w.erp).Completeness)
	}
	r = w.ingest(t, w.erp)
	if r.Completeness != "declared-complete" || w.source(t, w.erp).Completeness != "declared-complete" {
		t.Fatalf("finishing the read restores completeness: batch=%q source=%q", r.Completeness, w.source(t, w.erp).Completeness)
	}
}

// a failed re-read must not keep the previous "complete" state.
func TestFailedIngestClearsCompleteness(t *testing.T) {
	w := setup(t, s1ERP, "")
	w.ingest(t, w.erp)
	if c := w.source(t, w.erp).Completeness; c != "declared-complete" {
		t.Fatalf("precondition: %q", c)
	}
	if err := os.Remove(filepath.Join(w.dir, "erp_order_lines.csv")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Ingest(w.alice, w.project, w.erp.ID, 0); err == nil {
		t.Fatal("ingest of a missing file must fail")
	}
	if c := w.source(t, w.erp).Completeness; c != "unknown" {
		t.Fatalf("failed re-read must leave completeness unknown, got %q", c)
	}
}

// events after the cutoff are not part of the state at the cutoff.
func TestCutoffExcludesLaterEvents(t *testing.T) {
	wms := `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-9","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:45:00Z"}
`
	w := setup(t, s1ERP, wms)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	got := w.reconcile(t, "2026-12-19T10:30:00Z")
	if got["order_line:10482|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("at 10:30 the warehouse still reserved 8 of 10: want CONFIRMED_MISMATCH, got %v", got)
	}
}

// a row deleted from a re-exported complete snapshot is absent, not stale-present,
// at cutoffs from that snapshot on. at an earlier cutoff the row may still have
// existed (it was deleted at an unknown time before the re-export), so its state there is
// unknown (SOURCE_GAP), never absent and never a confirmed mismatch.
func TestSnapshotAbsenceIsModelled(t *testing.T) {
	wms := `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:00:05Z"}
`
	w := setup(t, s1ERP, wms)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	got := w.reconcile(t, "2026-12-19T10:30:00Z")
	if got["order_line:10483|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("precondition: 10483 has no reservation: %v", got)
	}
	// ERP re-export without line 10483 (deleted upstream), taken at 11:00 (the service clock).
	put(t, w.dir, "erp_order_lines.csv", "order_no,line,qty,status,updated_at\n10482,1,10,APPROVED,2026-12-19T10:00:00Z\n")
	w.ingest(t, w.erp)
	got = w.reconcile(t, "2026-12-19T10:30:00Z")
	if c := got["order_line:10483|1"]; c != "SOURCE_GAP" {
		t.Fatalf("at 10:30 the deleted line's state is unknown (deleted before 11:00): want SOURCE_GAP, got %v", got)
	}
	got = w.reconcile(t, "2026-12-19T11:30:00Z")
	if c, ok := got["order_line:10483|1"]; ok && c != "MATCHED" {
		t.Fatalf("deleted ERP line must not be evaluated as present: %v", got)
	}
	// Re-ingesting the unchanged export (all duplicates) keeps the same membership.
	w.ingest(t, w.erp)
	got = w.reconcile(t, "2026-12-19T11:30:00Z")
	if c, ok := got["order_line:10483|1"]; ok && c != "MATCHED" {
		t.Fatalf("idempotent re-ingest resurrected a deleted line: %v", got)
	}
	if w.lastCounts["MATCHED"] != 1 || len(got) != 0 {
		t.Fatalf("only the present line must be evaluated (and match): %v %v", w.lastCounts, got)
	}
}

// a finding that is not a CONFIRMED_MISMATCH can never hold an
// export approval (approvals live on recovery plans, which only confirmed mismatches get).
// Its export is refused as UNSUPPORTED with a message naming that limitation, not as an
// APPROVAL_REQUIRED that asks for an approval nobody can create.
func TestFindingExportOfNonConfirmedFindingIsUnsupported(t *testing.T) {
	wms := `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z","drift_column":"x"}
`
	w := setup(t, s1ERP, wms)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	w.reconcile(t, "2026-12-19T10:30:00Z")
	fs, _ := must2(w.svc.ListFindings(w.alice, w.project, service.FindingFilter{Category: "SOURCE_GAP"}))
	if len(fs) == 0 {
		t.Fatal("no SOURCE_GAP finding")
	}
	_, err := w.svc.ExportBundle(w.alice, w.project, service.ExportRequest{FindingID: fs[0].ID})
	if code(err) != service.CodeUnsupported || !strings.Contains(err.Error(), "CONFIRMED_MISMATCH") {
		t.Fatalf("export of a SOURCE_GAP finding: %v", err)
	}
}
