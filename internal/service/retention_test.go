package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// TestRetentionPurgeNeverCreatesConfirmedMismatch: retention must not remove the ledger
// events that define a source's current state. A declared-complete export ingested once and
// never changed keeps its events past the retention period, so reconciliation neither
// confirms a "missing in complete source" finding nor degrades to SOURCE_GAP, and the hourly
// purge opens no gap (§8.3, SF-NFR-06).
func TestRetentionPurgeNeverCreatesConfirmedMismatch(t *testing.T) {
	svc := newSvc(t)
	alice, bob := as("alice"), as("bob")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "retention"}))
	if err := svc.AddMember(alice, prj.ID, "bob", "reviewer"); err != nil {
		t.Fatal(err)
	}
	erp := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	wms := m(svc.CreateSource(alice, prj.ID, wmsSpec()))
	for _, id := range []string{erp.ID, wms.ID} {
		m(svc.ValidateSource(alice, prj.ID, id))
		approveSrc(t, svc, alice, prj.ID, id)
	}
	// Day 0: the warehouse export (declared-complete) is ingested; its rows never change later.
	m(svc.Ingest(alice, prj.ID, wms.ID, 0))
	// Day 20: the ERP snapshot is ingested.
	svc.Now = func() time.Time { return fixed.Add(20 * 24 * time.Hour) }
	m(svc.Ingest(alice, prj.ID, erp.ID, 0))
	raw, _ := os.ReadFile("testdata/s1/rules.json")
	var doc service.RuleDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	rs := m(svc.CreateRuleSet(alice, prj.ID, doc))
	m(svc.ApproveRuleSet(bob, prj.ID, rs.ID))
	reconcile := func(key string) map[string]int {
		job := m(svc.StartReconciliation(alice, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID}, key))
		if job.State != "SUCCEEDED" {
			t.Fatalf("reconcile: %s %s", job.State, job.Error)
		}
		var res struct {
			ByCategory map[string]int `json:"by_category"`
		}
		if err := json.Unmarshal(job.Result, &res); err != nil {
			t.Fatal(err)
		}
		return res.ByCategory
	}
	before := reconcile("before-purge")

	// Day 31 and later hourly runs: the warehouse events are past the 30-day retention but
	// are still the current state of their rows, so none of them is purged.
	for h := 0; h < 3; h++ {
		svc.Now = func() time.Time { return fixed.Add(31*24*time.Hour + time.Duration(h)*time.Hour) }
		if n := svc.PurgeExpired(as("system"))["events"]; n != 0 {
			t.Fatalf("purge removed %d events that are the latest state of their entity", n)
		}
	}
	for _, src := range []domain.Source{erp, wms} {
		for _, g := range m(svc.ListGaps(alice, prj.ID, src.ID)) {
			if !g.Resolved {
				t.Fatalf("retention opened gap %+v", g)
			}
		}
	}
	after := reconcile("after-purge")
	if after["CONFIRMED_MISMATCH"] != before["CONFIRMED_MISMATCH"] || after["SOURCE_GAP"] != before["SOURCE_GAP"] {
		t.Fatalf("retention changed the outcome: before %v, after %v", before, after)
	}
	fs, _ := must2(svc.ListFindings(alice, prj.ID, service.FindingFilter{Category: "CONFIRMED_MISMATCH"}))
	for _, f := range fs {
		if f.LogicalID != "order_line:10482|1" {
			t.Fatalf("purged ledger data must not yield CONFIRMED_MISMATCH, got %+v", f)
		}
	}
}

// TestRetentionPurgesOnlySupersededHistory: retention removes events that a newer event of
// the same entity superseded, opens no gap for them, and a reconciliation whose cutoff lies
// in the purged history reports the source as not complete instead of confirming anything.
func TestRetentionPurgesOnlySupersededHistory(t *testing.T) {
	w := setup(t, s1ERP, `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	// Day 10: a new export corrects 10482 (new event W-3); 10483 is unchanged (W-2 again).
	w.svc.Now = func() time.Time { return fixed.Add(10 * 24 * time.Hour) }
	put(t, w.dir, "wms_reservations.jsonl", `{"event_id":"W-3","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-29T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.wms)
	// Day 31: W-1 (superseded by W-3) expires; W-2, W-3 and the ERP rows are current state.
	w.svc.Now = func() time.Time { return fixed.Add(31 * 24 * time.Hour) }
	if n := w.svc.PurgeExpired(as("system"))["events"]; n != 1 {
		t.Fatalf("purge removed %d events, want only the superseded W-1", n)
	}
	for _, g := range m(w.svc.ListGaps(w.alice, w.project, w.wms.ID)) {
		if !g.Resolved {
			t.Fatalf("purging superseded history opened gap %+v", g)
		}
	}
	if got := w.reconcile(t, ""); w.lastCounts["CONFIRMED_MISMATCH"] != 0 || w.lastCounts["SOURCE_GAP"] != 0 {
		t.Fatalf("current-state reconcile after purge: %v %v", w.lastCounts, got)
	}
	// A cutoff inside the purged history (day 5: W-1 was the state then) cannot be judged.
	got := w.reconcile(t, fixed.Add(5*24*time.Hour).Format(time.RFC3339))
	if w.lastCounts["CONFIRMED_MISMATCH"] != 0 {
		t.Fatalf("historical cutoff after purge confirmed a mismatch: %v %v", w.lastCounts, got)
	}
	if got["order_line:10482|1"] != "SOURCE_GAP" {
		t.Fatalf("historical cutoff after purge: 10482 is %q, want SOURCE_GAP (%v)", got["order_line:10482|1"], w.lastCounts)
	}
}

// TestSharedCASObjectSurvivesOtherProjects: CAS objects are content-addressed across all
// projects, so expiring or deleting one project's artifact must not remove bytes another
// project (here under legal hold) still references.
func TestSharedCASObjectSurvivesOtherProjects(t *testing.T) {
	svc := newSvc(t)
	alice := as("alice")
	ctx := context.Background()
	a := m(svc.CreateProject(alice, service.CreateProject{Name: "a"}))
	b := m(svc.CreateProject(alice, service.CreateProject{Name: "b"}))
	var pb domain.Project
	if err := svc.Store.Update(ctx, storage.KProject, b.ID, b.ID, &pb, func() error { pb.Retention.LegalHold = true; return nil }); err != nil {
		t.Fatal(err)
	}
	blob := []byte(`{"findings":[]}`)
	put := func(project, id string, exp time.Time) string {
		d, err := svc.CAS.Put(ctx, "sanitized", blob)
		if err != nil {
			t.Fatal(err)
		}
		art := domain.Artifact{ID: id, ProjectID: project, Digest: d, Classification: "sanitized", Kind: "findings", CreatedAt: fixed, ExpiresAt: exp}
		if err := svc.Store.Create(ctx, storage.KArtifact, project, id, art); err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := put(a.ID, "art-a", fixed.Add(-time.Hour)) // expired
	put(b.ID, "art-b", fixed.Add(-time.Hour))      // expired too, but the project is on hold
	svc.PurgeExpired(ctx)
	if _, err := svc.CAS.Get(ctx, "sanitized", d); err != nil {
		t.Fatalf("purge of project A removed bytes held by project B: %v", err)
	}
	put(a.ID, "art-a2", fixed.Add(time.Hour))
	if err := svc.DeleteProject(alice, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CAS.Get(ctx, "sanitized", d); err != nil {
		t.Fatalf("deleting project A removed bytes held by project B: %v", err)
	}
	// Once nobody references the object, retention may reclaim it.
	if err := svc.Store.Update(ctx, storage.KProject, b.ID, b.ID, &pb, func() error { pb.Retention.LegalHold = false; return nil }); err != nil {
		t.Fatal(err)
	}
	svc.PurgeExpired(ctx)
	if _, err := svc.CAS.Get(ctx, "sanitized", d); err == nil {
		t.Fatal("unreferenced expired object must be deleted")
	}
}

// A gap with the retention reason (recorded when retention purged current-state events) can be
// resolved only after a fresh complete read of the source taken after the gap was opened;
// resolving it earlier would let absence of the purged entities be confirmed.
func TestLegacyRetentionGapNeedsFreshCompleteRead(t *testing.T) {
	w := setup(t, s1ERP, `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.wms)
	w.svc.Now = func() time.Time { return fixed.Add(31 * 24 * time.Hour) }
	g := domain.Gap{ID: "gap_legacy_retention", SourceID: w.wms.ID, Source: "warehouse", Reason: "retention purged ledger events observed before the cutoff", DetectedAt: w.svc.Now()}
	if err := w.svc.Store.Create(context.Background(), storage.KGap, w.project, g.ID, g); err != nil {
		t.Fatal(err)
	}
	// Re-ingesting the unchanged file resumes at its checkpoint: no fresh complete read.
	w.svc.Now = func() time.Time { return fixed.Add(31*24*time.Hour + time.Hour) }
	w.ingest(t, w.wms)
	if _, err := w.svc.ResolveGap(w.alice, w.project, g.ID, "re-ingested"); code(err) != service.CodeConflict {
		t.Fatalf("retention gap resolved without a fresh complete read: %v", err)
	}
	// A new export is read in full from its start: the gap may now be resolved.
	put(t, w.dir, "wms_reservations.jsonl", `{"event_id":"W-2","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2027-01-19T10:00:05Z"}
`)
	w.ingest(t, w.wms)
	if _, err := w.svc.ResolveGap(w.alice, w.project, g.ID, "fresh export"); err != nil {
		t.Fatalf("resolve after a fresh complete read: %v", err)
	}
}

// history_purged_until is the time from which the
// kept history is complete again (the earliest kept event of each purged entity), not the
// newest kept event. A cutoff between two kept events stays judgeable; only a cutoff before
// the first kept event of a purged entity is SOURCE_GAP.
func TestRetentionHorizonIsFirstKeptEventNotNewest(t *testing.T) {
	w := setup(t, s1ERP, `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	// Day 10 and day 20: 10482 is corrected (W-3), then updated again to the same value (W-4).
	w.svc.Now = func() time.Time { return fixed.Add(10 * 24 * time.Hour) }
	put(t, w.dir, "wms_reservations.jsonl", `{"event_id":"W-3","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-29T10:00:05+00:00"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.wms)
	w.svc.Now = func() time.Time { return fixed.Add(20 * 24 * time.Hour) }
	put(t, w.dir, "wms_reservations.jsonl", `{"event_id":"W-4","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2027-01-08T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.wms)
	// Day 31: only W-1 is older than the retention cut and superseded.
	w.svc.Now = func() time.Time { return fixed.Add(31 * 24 * time.Hour) }
	if n := w.svc.PurgeExpired(as("system"))["events"]; n != 1 {
		t.Fatalf("purge removed %d events, want only the superseded W-1", n)
	}
	if got := w.source(t, w.wms).HistoryPurgedUntil; got != "2026-12-29T10:00:05Z" {
		t.Fatalf("history_purged_until = %q, want the event time of W-3 (first kept event), not W-4", got)
	}
	// Day 15 lies between W-3 and W-4: W-3 is the state there and it is still in the ledger.
	got := w.reconcile(t, fixed.Add(15*24*time.Hour).Format(time.RFC3339))
	if got["order_line:10482|1"] == "SOURCE_GAP" || w.lastCounts["SOURCE_GAP"] != 0 || w.lastCounts["CONFIRMED_MISMATCH"] != 0 {
		t.Fatalf("cutoff after the purged range became a gap: %v %v", w.lastCounts, got)
	}
	// Day 5: W-1 was the state then and is gone.
	got = w.reconcile(t, fixed.Add(5*24*time.Hour).Format(time.RFC3339))
	if got["order_line:10482|1"] != "SOURCE_GAP" || w.lastCounts["CONFIRMED_MISMATCH"] != 0 {
		t.Fatalf("cutoff inside the purged range: %v %v", w.lastCounts, got)
	}
}

// With per-read SQL snapshot partitions a changed row gets a new observation per read (an
// unchanged row is not appended again: sql snapshot dedup), so a changed entity has superseded
// history. The horizon must be the first kept read, not the newest read: otherwise every
// cutoff before the last pull would be SOURCE_GAP.
func TestRetentionHorizonWithRepeatedSQLSnapshots(t *testing.T) {
	svc := newSvc(t)
	svc.Env.AllowHosts = []string{"db.test"}
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "sql-retention"}))
	t.Setenv(sources.ProjectSecretEnvPrefix(prj.ID)+"ERPDSN", "postgres://ro:synthetic@db.test:5432/erp")
	src := m(svc.CreateSource(alice, prj.ID, sqlSpec(prj.ID)))
	approveSrc(t, svc, alice, prj.ID, src.ID)
	s := func(v string) *string { return &v }
	qty := "10"
	defer sources.SetSQLSnapshotForTest(func() ([]map[string]*string, map[string]string) {
		return []map[string]*string{{"order_no": s("10482"), "line": s("1"), "qty": s(qty)}, {"order_no": s("10483"), "line": s("1"), "qty": s("5")}},
			map[string]string{"pg_snapshot": "100:100:"}
	})()
	for _, day := range []int{0, 10, 20} {
		if day == 10 {
			qty = "7" // 10482 changes in the day-10 read; 10483 never changes
		}
		svc.Now = func() time.Time { return fixed.Add(time.Duration(day) * 24 * time.Hour) }
		m(svc.Ingest(alice, prj.ID, src.ID, 0))
	}
	svc.Now = func() time.Time { return fixed.Add(31 * 24 * time.Hour) }
	if n := svc.PurgeExpired(as("system"))["events"]; n != 1 {
		t.Fatalf("purge removed %d events, want the superseded day-0 row of 10482", n)
	}
	got := m(svc.GetSource(alice, prj.ID, src.ID)).HistoryPurgedUntil
	want := fixed.Add(10 * 24 * time.Hour)
	if tg, err := time.Parse(time.RFC3339Nano, got); err != nil || !tg.Equal(want) {
		t.Fatalf("history_purged_until = %q, want the day-10 read (%s), the first kept observation", got, want.Format(time.RFC3339))
	}
}

// A streaming source has no complete snapshot
// membership, so such a retention gap is resolvable after a Debezium re-snapshot read
// entirely after the gap: from the first snapshot record to the "last" one, without offset
// gaps or quarantined records. Ordinary stream reads, or a snapshot that began before the
// gap, do not bring purged entities back and are refused.
func TestLegacyRetentionGapOnStreamNeedsResnapshotAfterGap(t *testing.T) {
	dir := t.TempDir()
	w := &world{svc: newSvcAt(t, dir), alice: as("alice"), dir: dir}
	prj := m(w.svc.CreateProject(w.alice, service.CreateProject{Name: "cdc"}))
	spec := domain.SourceSpec{SourceID: "erp-cdc", Adapter: "debezium-postgres-v1", Location: "cdc.jsonl", SchemaVersion: "v1",
		Scope: domain.SourceScope{EntityType: "order"}, Keys: map[string][]string{"order": {"id"}}, Fields: map[string]domain.FieldDef{"id": {Type: "id"}, "status": {Type: "string"}}}
	src := m(w.svc.CreateSource(w.alice, prj.ID, spec))
	approveSrc(t, w.svc, w.alice, prj.ID, src.ID)
	var lines []string
	add := func(op, id, status, snapshot string) {
		lines = append(lines, fmt.Sprintf(`{"topic":"erp.orders","partition":0,"offset":%d,"value":{"payload":{"op":%q,"after":{"id":%q,"status":%q},"source":{"snapshot":%q,"lsn":%d}}}}`,
			len(lines), op, id, status, snapshot, 10+len(lines)))
		put(t, dir, "cdc.jsonl", strings.Join(lines, "\n")+"\n")
	}
	ingestAt := func(d time.Duration) {
		w.svc.Now = func() time.Time { return fixed.Add(d) }
		if _, err := w.svc.Ingest(w.alice, prj.ID, src.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	add("r", "O-1", "NEW", "true")
	add("r", "O-2", "NEW", "last")
	ingestAt(0)
	// A re-snapshot starts before the gap is recorded ...
	add("r", "O-1", "NEW", "first")
	ingestAt(30 * 24 * time.Hour)
	detected := fixed.Add(31 * 24 * time.Hour)
	g := domain.Gap{ID: "gap_legacy_cdc", SourceID: src.ID, Source: "erp-cdc", Reason: "retention purged ledger events observed before the cutoff", DetectedAt: detected}
	if err := w.svc.Store.Create(context.Background(), storage.KGap, prj.ID, g.ID, g); err != nil {
		t.Fatal(err)
	}
	resolve := func() error { _, err := w.svc.ResolveGap(w.alice, prj.ID, g.ID, "re-read"); return err }
	// ... and ends after it: it does not cover the rows read before the gap was opened.
	add("r", "O-2", "NEW", "last")
	ingestAt(31*24*time.Hour + time.Hour)
	if err := resolve(); code(err) != service.CodeConflict {
		t.Fatalf("gap resolved by a snapshot that began before it: %v", err)
	}
	// An ordinary change event after the gap is not a re-read either.
	add("u", "O-1", "PAID", "false")
	ingestAt(31*24*time.Hour + 2*time.Hour)
	if err := resolve(); code(err) != service.CodeConflict {
		t.Fatalf("gap resolved by a plain stream read: %v", err)
	}
	// A full re-snapshot read after the gap: the gap may be resolved.
	add("r", "O-1", "PAID", "first")
	ingestAt(31*24*time.Hour + 3*time.Hour)
	add("r", "O-2", "NEW", "last")
	ingestAt(31*24*time.Hour + 4*time.Hour)
	if err := resolve(); err != nil {
		t.Fatalf("resolve after a Debezium re-snapshot read after the gap: %v", err)
	}
}

// SQL snapshot reads grow the ledger until retention removes superseded reads. When a
// run's ledger exceeds the event budget, the reconciliation fails (nothing is concluded from a
// partial ledger) and the error names the sources by event count and the remedies.
func TestEventBudgetErrorNamesSourcesAndRemedy(t *testing.T) {
	w := setup(t, s1ERP, `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	w.svc.Cfg.MaxEvents = 2
	job := m(w.svc.StartReconciliation(w.alice, w.project, service.ReconcileRequest{RuleSetID: w.rules}, ""))
	if job.State == domain.JobSucceeded {
		t.Fatal("reconciliation over the event budget succeeded")
	}
	for _, want := range []string{"event budget 2 exceeded", "erp=2", "sanitized_days", "SQL snapshot"} {
		if !strings.Contains(job.Error, want) {
			t.Fatalf("budget error %q lacks %q", job.Error, want)
		}
	}
}
