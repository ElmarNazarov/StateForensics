package service_test

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/service"
)

// TestRetentionPurgeNeverCreatesConfirmedMismatch: once retention removes ledger events of a
// declared-complete source, its absence must surface as SOURCE_GAP, never as a confirmed
// "missing in complete source" finding (§8.3, SF-NFR-06).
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
		m(svc.ApproveSource(alice, prj.ID, id))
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

	// Day 31: the 30-day retention expires the warehouse events only; the rows still exist.
	svc.Now = func() time.Time { return fixed.Add(31 * 24 * time.Hour) }
	if n := svc.PurgeExpired(as("system"))["events"]; n == 0 {
		t.Fatal("expected the purge to remove expired ledger events")
	}

	gaps := m(svc.ListGaps(alice, prj.ID, wms.ID))
	open := 0
	for _, g := range gaps {
		if !g.Resolved {
			open++
		}
	}
	if open == 0 {
		t.Fatal("purging ledger events of a source must record an unresolved gap")
	}
	// A second purge run must not pile up a gap per run.
	svc.PurgeExpired(as("system"))
	if again := m(svc.ListGaps(alice, prj.ID, wms.ID)); len(again) != len(gaps) {
		t.Fatalf("repeated purge must reuse the open retention gap: %d -> %d", len(gaps), len(again))
	}

	job := m(svc.StartReconciliation(alice, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID}, "after-purge"))
	if job.State != "SUCCEEDED" {
		t.Fatalf("reconcile: %s %s", job.State, job.Error)
	}
	fs, _ := must2(svc.ListFindings(alice, prj.ID, service.FindingFilter{Category: "CONFIRMED_MISMATCH"}))
	if len(fs) != 0 {
		t.Fatalf("purged ledger data must not yield CONFIRMED_MISMATCH, got %+v", fs)
	}
}
