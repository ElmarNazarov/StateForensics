package service_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

type s1Case struct {
	svc        *service.Service
	alice, bob context.Context
	prj        string
	finding    domain.FindingRecord
	plan       domain.RecoveryPlan
}

// setupS1Plan runs the reference scenario up to a MODEL_ONLY plan (no approvals yet).
func setupS1Plan(t *testing.T) s1Case {
	t.Helper()
	svc := newSvc(t)
	alice, bob := as("alice"), as("bob")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "S1 recovery"}))
	if err := svc.AddMember(alice, prj.ID, "bob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []domain.SourceSpec{erpSpec(), wmsSpec()} {
		s := m(svc.CreateSource(alice, prj.ID, spec))
		m(svc.ValidateSource(alice, prj.ID, s.ID))
		m(svc.ApproveSource(alice, prj.ID, s.ID))
		m(svc.Ingest(alice, prj.ID, s.ID, 0))
	}
	raw, _ := os.ReadFile("testdata/s1/rules.json")
	var doc service.RuleDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	rs := m(svc.CreateRuleSet(alice, prj.ID, doc))
	m(svc.ApproveRuleSet(bob, prj.ID, rs.ID))
	job := m(svc.StartReconciliation(alice, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID, Cutoff: "2026-12-19T10:30:00Z"}, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("reconcile: %s %s", job.State, job.Error)
	}
	fs, _ := must2(svc.ListFindings(alice, prj.ID, service.FindingFilter{Category: "CONFIRMED_MISMATCH"}))
	if len(fs) != 1 {
		t.Fatalf("findings: %+v", fs)
	}
	plan := m(svc.CreatePlan(alice, prj.ID, fs[0].ID))
	return s1Case{svc: svc, alice: alice, bob: bob, prj: prj.ID, finding: fs[0], plan: plan}
}

func approve(t *testing.T, c s1Case, decision, scope string) {
	t.Helper()
	m(c.svc.ApprovePlan(c.bob, c.prj, c.plan.ID, service.ApprovalRequest{Decision: decision, Scope: scope}))
}

// Export always needs a non-rejected export-scope approval: a lab approval is not export
// authority, a finding export is not exempt, and an export reject blocks. An expired plan cannot be exported.
func TestExportRequiresExportApproval(t *testing.T) {
	c := setupS1Plan(t)
	if _, err := c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{FindingID: c.finding.ID}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("finding export without approval: %v", err)
	}
	approve(t, c, "approve", "lab_rehearsal")
	if _, err := c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("plan export with only a lab approval: %v", err)
	}
	approve(t, c, "approve", "export")
	m(c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}))
	m(c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{FindingID: c.finding.ID}))

	// An explicit export rejection by another reviewer blocks, despite the lab approval.
	if err := c.svc.AddMember(c.alice, c.prj, "carol", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	m(c.svc.ApprovePlan(as("carol"), c.prj, c.plan.ID, service.ApprovalRequest{Decision: "reject", Scope: "export"}))
	if _, err := c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("plan export after an export rejection: %v", err)
	}
	if _, err := c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{FindingID: c.finding.ID}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("finding export after an export rejection: %v", err)
	}
}

func TestExportRefusesExpiredPlan(t *testing.T) {
	c := setupS1Plan(t)
	// Approved shortly before the plan expires: the approval itself is still valid after.
	now := c.plan.ExpiresAt.Add(-time.Hour)
	c.svc.Now = func() time.Time { return now }
	approve(t, c, "approve", "export")
	now = c.plan.ExpiresAt.Add(time.Minute)
	if _, err := c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}); code(err) != service.CodeConflict {
		t.Fatalf("export of an expired plan: %v", err)
	}
}
