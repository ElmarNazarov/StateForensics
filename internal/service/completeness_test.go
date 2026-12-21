package service_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/service"
)

// Source completeness and reconciliation cutoff (SF-FR-18/§8.3): absence is only inferred
// from a source that is complete for the scope that was actually read.

// A quarantined record must not turn into "expected record missing in complete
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

// An ingest that stops before the connector reports Done is partial.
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

// A failed re-read must not keep the previous "complete" state.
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

// Events after the cutoff are not part of the state at the cutoff.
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

// A row deleted from a re-exported complete snapshot is absent, not stale-present,
// at cutoffs from that snapshot on. At an earlier cutoff the row may still have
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

// A finding that is not a CONFIRMED_MISMATCH can never hold an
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

// A complete snapshot shows its source as of the time it was taken. At a cutoff after that
// time the source is comparable only up to min(cutoff, snapshot time) (SF-FR-04): a change
// observed elsewhere after the snapshot cannot be compared with it, so a difference it shows
// stays pending instead of becoming a confirmed mismatch; at a
// cutoff before the snapshot the source covers the cutoff.
func TestSnapshotComparableUpToMinCutoffAndSnapshotTime(t *testing.T) {
	w := setup(t, s1ERP, "")
	w.ingest(t, w.erp) // ERP snapshot taken at 11:00 (the service clock)
	put(t, w.dir, "wms_reservations.jsonl", `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"3","ts":"2026-12-19T11:30:00Z"}
`)
	w.svc.Now = func() time.Time { return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC) }
	w.ingest(t, w.wms) // warehouse snapshot taken at 12:00

	completeness := func() map[string]any {
		t.Helper()
		rec := m(w.svc.GetReconciliation(w.alice, w.project, w.lastRec))
		c, _ := rec.Completeness["erp"].(map[string]any)
		return c
	}

	got := w.reconcile(t, "2026-12-19T12:30:00Z")
	// The bound is the snapshot's read start: a complete status with as_of (ADR-0004), which the
	// engine applies as min(cutoff, as_of).
	if c := completeness(); c["status"] != "complete" || c["as_of"] != "2026-12-19T11:00:00Z" {
		t.Fatalf("ERP snapshot at 11:00 must bound a 12:30 cutoff at 11:00: %v", c)
	}
	if got["order_line:10483|1"] != "PENDING_WINDOW" {
		t.Fatalf("the short 11:30 reservation is after the ERP snapshot (comparable up to 11:00): want PENDING_WINDOW, got %v %v", got, w.lastCounts)
	}
	if _, ok := got["order_line:10482|1"]; ok {
		t.Fatalf("10482 changed before 11:00 in both sources and must match: %v", got)
	}

	w.reconcile(t, "2026-12-19T10:30:00Z")
	if c := completeness(); c["status"] != "complete" {
		t.Fatalf("a snapshot taken after the cutoff covers it: %v", c)
	}
}
