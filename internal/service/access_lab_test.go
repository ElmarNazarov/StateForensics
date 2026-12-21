package service_test

import (
	"context"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// SF-FR-01 / §3: approvals reference the policy version and hash they were made under; a
// policy change makes earlier plan approvals stale, and an owner can stop exports outright.
func TestPolicyChangeMakesPlanApprovalsStale(t *testing.T) {
	c := setupS1Plan(t)
	apr := m(c.svc.ApprovePlan(c.bob, c.prj, c.plan.ID, service.ApprovalRequest{Decision: "approve", Scope: "export"}))
	v0 := m(c.svc.GetPolicy(c.alice, c.prj))
	if apr.PolicyVersion != 0 || apr.PolicyHash != v0.Hash {
		t.Fatalf("approval does not reference the policy: %+v", apr)
	}
	m(c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}))
	no, yes := false, true
	v1 := m(c.svc.SetPolicy(c.alice, c.prj, service.PolicyUpdate{ExpectedVersion: 0, AllowSelfApproval: &no, ExportAllowed: &yes}))
	if _, err := c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("approval made under the previous policy still counts: %v", err)
	}
	apr = m(c.svc.ApprovePlan(c.bob, c.prj, c.plan.ID, service.ApprovalRequest{Decision: "approve", Scope: "export"}))
	if apr.PolicyVersion != 1 || apr.PolicyHash != v1.Hash {
		t.Fatalf("re-approval under v1: %+v", apr)
	}
	m(c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}))
	m(c.svc.SetPolicy(c.alice, c.prj, service.PolicyUpdate{ExpectedVersion: 1, AllowSelfApproval: &no, ExportAllowed: &no}))
	if _, err := c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}); code(err) != service.CodePolicyDenied {
		t.Fatalf("export with export_allowed=false: %v", err)
	}
}

// SF-T-33 (cross-project part) / SF-T-01: a member of another project cannot rehearse,
// approve, export, verify, investigate or plan with this project's plan or finding ids, cannot
// see or cancel its lab job, and a plan copied into the attacker's project that points at
// this project's finding never rehearses.
func TestCrossProjectLabAttackIsRefused(t *testing.T) {
	c := setupS1Plan(t)
	approve(t, c, "approve", "lab_rehearsal")
	approve(t, c, "approve", "export")
	mallory, mbob := as("mallory"), as("mbob")
	b := m(c.svc.CreateProject(mallory, service.CreateProject{Name: "attacker"}))
	if err := c.svc.AddMember(mallory, b.ID, "mbob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	for _, prj := range []string{b.ID, c.prj} {
		if _, err := c.svc.StartRehearsal(mallory, prj, service.RehearseRequest{PlanID: c.plan.ID}, ""); code(err) != service.CodeNotFound {
			t.Errorf("rehearse %s with the victim's plan: %v", prj, err)
		}
		if _, err := c.svc.ApprovePlan(mbob, prj, c.plan.ID, service.ApprovalRequest{Decision: "approve", Scope: "lab_rehearsal"}); code(err) != service.CodeNotFound {
			t.Errorf("approve %s: %v", prj, err)
		}
		if _, err := c.svc.ExportBundle(mallory, prj, service.ExportRequest{PlanID: c.plan.ID}); code(err) != service.CodeNotFound {
			t.Errorf("export plan %s: %v", prj, err)
		}
		if _, err := c.svc.ExportBundle(mallory, prj, service.ExportRequest{FindingID: c.finding.ID}); code(err) != service.CodeNotFound {
			t.Errorf("export finding %s: %v", prj, err)
		}
		if _, err := c.svc.VerifyCurrentState(mallory, prj, c.plan.ID); code(err) != service.CodeNotFound {
			t.Errorf("verify %s: %v", prj, err)
		}
		if _, err := c.svc.CreatePlan(mallory, prj, c.finding.ID); code(err) != service.CodeNotFound {
			t.Errorf("plan from the victim's finding in %s: %v", prj, err)
		}
		if _, err := c.svc.Investigate(mallory, prj, c.finding.ID, service.InvestigateRequest{}); code(err) != service.CodeNotFound {
			t.Errorf("investigate %s: %v", prj, err)
		}
	}
	// The victim's own rehearsal job is invisible to the attacker.
	job := m(c.svc.StartRehearsal(c.alice, c.prj, service.RehearseRequest{PlanID: c.plan.ID}, ""))
	if _, err := c.svc.GetJob(mallory, job.ID); code(err) != service.CodeNotFound {
		t.Fatalf("attacker reads the victim's lab job: %v", err)
	}
	if _, err := c.svc.CancelJob(mallory, job.ID); code(err) != service.CodeNotFound {
		t.Fatalf("attacker cancels the victim's lab job: %v", err)
	}
	// A copy of the victim's plan planted in the attacker's project still names the victim's
	// finding, which does not exist there: it cannot be approved into a successful rehearsal.
	planted := c.plan
	planted.ProjectID, planted.CreatedBy, planted.ID = b.ID, "mallory", "plan_planted"
	if err := c.svc.Store.Put(context.Background(), storage.KPlan, b.ID, planted.ID, planted); err != nil {
		t.Fatal(err)
	}
	if _, err := c.svc.ApprovePlan(mbob, b.ID, planted.ID, service.ApprovalRequest{Decision: "approve", Scope: "lab_rehearsal"}); err == nil {
		if j, err := c.svc.StartRehearsal(mallory, b.ID, service.RehearseRequest{PlanID: planted.ID}, ""); err == nil && j.State == domain.JobSucceeded {
			t.Fatalf("a planted plan rehearsed the victim's case: %+v", j)
		}
	}
	trials := m(c.svc.ListTrials(mallory, b.ID, planted.ID))
	if len(trials) != 0 {
		t.Fatalf("trials recorded for the planted plan: %d", len(trials))
	}
}
