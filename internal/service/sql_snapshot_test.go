package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func sqlSpec(project string) domain.SourceSpec {
	return domain.SourceSpec{SourceID: "erp", Adapter: "postgres-snapshot-v1", SecretRef: "env://" + sources.ProjectSecretEnvPrefix(project) + "ERPDSN", SchemaVersion: "erp-v1",
		Scope: domain.SourceScope{EntityType: "order_line", Tables: []string{"order_lines"}}, Keys: map[string][]string{"order_line": {"order_no", "line"}},
		Fields: map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}, "qty": {Type: "integer"}}}
}

// latestQty returns, per order_no, the qty of the source's newest ledger event (highest seq).
func latestQty(t *testing.T, svc *service.Service, project, source string) map[string]string {
	t.Helper()
	evs, err := svc.Store.ListEvents(context.Background(), project, storage.EventFilter{Sources: []string{source}})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range evs {
		var doc struct {
			Fields map[string]struct {
				V any `json:"v"`
			} `json:"fields"`
		}
		if err := json.Unmarshal(e.Event, &doc); err != nil {
			t.Fatal(err)
		}
		out[fmt.Sprint(doc.Fields["order_no"].V)] = fmt.Sprint(doc.Fields["qty"].V)
	}
	return out
}

// A second SQL snapshot is a new set of
// observations. Changed and unchanged rows must never collide with the rows of the earlier
// snapshot in the ledger (no ledger_conflict, no gap); the changed value becomes the latest
// state, also when the snapshot id did not change and when a value returns to an old one.
func TestSQLReSnapshotIsNewObservationNotConflict(t *testing.T) {
	svc := newSvc(t)
	svc.Env.AllowHosts = []string{"db.test"}
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "sql"}))
	t.Setenv(sources.ProjectSecretEnvPrefix(prj.ID)+"ERPDSN", "postgres://ro:synthetic@db.test:5432/erp")
	src := m(svc.CreateSource(alice, prj.ID, sqlSpec(prj.ID)))
	m(svc.ApproveSource(alice, prj.ID, src.ID))
	s := func(v string) *string { return &v }
	qty, snap := "10", "100:100:"
	defer sources.SetSQLSnapshotForTest(func() ([]map[string]*string, map[string]string) {
		return []map[string]*string{
			{"order_no": s("10482"), "line": s("1"), "qty": s(qty)},
			{"order_no": s("10483"), "line": s("1"), "qty": s("5")},
		}, map[string]string{"pg_snapshot": snap}
	})()
	r1 := m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if r1.Batch.Accepted != 2 || r1.Batch.Conflicts != 0 {
		t.Fatalf("first snapshot: %+v", r1.Batch)
	}
	for i, step := range []struct{ qty, snap string }{{"7", "105:105:"}, {"7", "105:105:"}, {"10", "110:110:"}} {
		qty, snap = step.qty, step.snap
		svc.Now = func() time.Time { return fixed.Add(time.Duration(i+1) * time.Hour) }
		r := m(svc.Ingest(alice, prj.ID, src.ID, 0))
		if r.Batch.Conflicts != 0 || r.Batch.Quarantined != 0 || len(r.Gaps) != 0 {
			t.Fatalf("re-snapshot %d: conflicts=%d quarantined=%d gaps=%d", i+2, r.Batch.Conflicts, r.Batch.Quarantined, len(r.Gaps))
		}
		got := m(svc.GetSource(alice, prj.ID, src.ID))
		if got.State == domain.SrcGapDetected || got.Completeness != "snapshot-boundary" {
			t.Fatalf("re-snapshot %d left the source %s/%s", i+2, got.State, got.Completeness)
		}
		if q := latestQty(t, svc, prj.ID, "erp"); q["10482"] != qty || q["10483"] != "5" {
			t.Fatalf("re-snapshot %d: latest ledger state %v, want 10482=%s", i+2, q, qty)
		}
	}
	for _, g := range m(svc.ListGaps(alice, prj.ID, src.ID)) {
		if !g.Resolved {
			t.Fatalf("re-snapshot opened gap %+v", g)
		}
	}
}
