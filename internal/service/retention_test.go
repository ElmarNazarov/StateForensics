package service_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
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
