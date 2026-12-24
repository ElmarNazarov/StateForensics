package service_test

import (
	"slices"
	"testing"

	"github.com/stateforensics/stateforensics/internal/service"
)

// SF-FR-10: reprocessing selected quarantined records reprocesses exactly those records; the
// other open records of the source stay quarantined.
func TestGuardReprocessOnlySelectedRecords(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "wms_reservations.jsonl",
		"{\"event_id\":\"W-1\",\"external_order_id\":\"10482\",\"line_no\":\"1\",\"reserved_qty\":\"8\",\"ts\":\"2026-12-19T10:00:05Z\",\"undeclared\":\"x\"}\n"+
			"{\"event_id\":\"W-2\",\"external_order_id\":\"10483\",\"line_no\":\"1\",\"reserved_qty\":\"5\",\"ts\":\"2026-12-19T10:00:06Z\",\"undeclared\":\"y\"}\n"+
			"{\"event_id\":\"W-3\",\"external_order_id\":\"10484\",\"line_no\":\"1\",\"reserved_qty\":\"2\",\"ts\":\"2026-12-19T10:00:07Z\",\"undeclared\":\"z\"}\n")
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "guard-reprocess-selected"}))
	wms := m(svc.CreateSource(alice, prj.ID, wmsSpec()))
	approveSrc(t, svc, alice, prj.ID, wms.ID)
	m(svc.Ingest(alice, prj.ID, wms.ID, 0))
	qs := m(svc.ListQuarantine(alice, prj.ID, wms.ID))
	if len(qs) != 3 {
		t.Fatalf("quarantine: %+v", qs)
	}
	ids := []string{qs[0].ID, qs[1].ID, qs[2].ID}
	slices.Sort(ids)
	// The smallest id is selected, so records after it in store order are not selected.
	res := m(svc.ReprocessQuarantine(alice, prj.ID, wms.ID, service.ReprocessRequest{IDs: ids[:1]}))
	if res.Reprocessed != 1 {
		t.Fatalf("reprocessed %d records, want only the selected one: %+v", res.Reprocessed, res)
	}
	for _, q := range m(svc.ListQuarantine(alice, prj.ID, wms.ID)) {
		if slices.Contains(ids[1:], q.ID) && q.Status == "reprocessed" {
			t.Fatalf("record %s was not selected but is reprocessed: %+v", q.ID, q)
		}
	}
}
