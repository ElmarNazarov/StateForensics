package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// A newer record of an entity that is quarantined (here for an undeclared column) leaves that
// entity's state in the source unknown. The older record agrees with the ERP, but the result
// must be SOURCE_GAP, not MATCHED. The quarantine gap of the entity type keeps the other
// entities of the type from a holding verdict too (completeness is decided before the
// comparison), and a run with a knowledge time before the quarantine does not see it.
func TestQuarantinedNewerRecordIsNeverMatched(t *testing.T) {
	first := `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`
	w := setup(t, s1ERP, first)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	put(t, w.dir, "wms_reservations.jsonl", first+`{"event_id":"W-3","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:20Z","replay_of":"W-1"}
`)
	w.svc.Now = at(time.Hour)
	if r := w.ingest(t, w.wms); r.Batch.Quarantined != 1 {
		t.Fatalf("expected one quarantined record: %+v", r.Batch)
	}
	var qs []domain.QuarantineRecord
	if _, err := w.svc.Store.List(context.Background(), storage.KQuarantine, w.project, storage.ListQuery{Limit: 10}, &qs); err != nil {
		t.Fatal(err)
	}
	if len(qs) != 1 || len(qs[0].Identity) == 0 {
		t.Fatalf("the quarantined record must keep the identity of its entity: %+v", qs)
	}
	got := w.reconcile(t, "2026-12-19T10:30:00Z")
	if got["order_line:10482|1"] != "SOURCE_GAP" {
		t.Fatalf("an entity with a quarantined newer record must be SOURCE_GAP: %v %v", got, w.lastCounts)
	}
	if got["order_line:10483|1"] != "SOURCE_GAP" || w.lastCounts["MATCHED"] != 0 {
		t.Fatalf("agreeing values under a type-wide quarantine gap are not MATCHED: %v %v", got, w.lastCounts)
	}
	// Known before the quarantining read: both entities were MATCHED then.
	if before := w.reconcileKnown(t, "2026-12-19T10:30:00Z", rfc(30*time.Minute)); (before["order_line:10482|1"] != "" && before["order_line:10482|1"] != "MATCHED") || w.lastCounts["MATCHED"] != 2 {
		t.Fatalf("a quarantine recorded after the knowledge time must not be used: %v %v", before, w.lastCounts)
	}
}
