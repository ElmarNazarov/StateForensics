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
	return setupS1PlanWith(t, "testdata/s1", erpSpec(), wmsSpec())
}

func setupS1PlanWith(t *testing.T, importRoot string, specs ...domain.SourceSpec) s1Case {
	t.Helper()
	svc := newSvcAt(t, importRoot)
	alice, bob := as("alice"), as("bob")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "S1 recovery"}))
	if err := svc.AddMember(alice, prj.ID, "bob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	for _, spec := range specs {
		s := m(svc.CreateSource(alice, prj.ID, spec))
		m(svc.ValidateSource(alice, prj.ID, s.ID))
		m(svc.ApproveSource(alice, prj.ID, s.ID))
		m(svc.Ingest(alice, prj.ID, s.ID, 0))
	}
	raw, _ := os.ReadFile(importRoot + "/rules.json")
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

// runQueued drains queued jobs with a worker and waits for the job to finish.
func runQueued(t *testing.T, c s1Case, job domain.Job) domain.Job {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.svc.Jobs.Run(ctx, "worker-1", 1); close(done) }()
	wctx, wcancel := context.WithTimeout(c.alice, 30*time.Second)
	defer wcancel()
	got, err := c.svc.WaitJob(wctx, job.ID, 50*time.Millisecond)
	cancel()
	<-done
	if err != nil {
		t.Fatalf("wait job: %v", err)
	}
	return got
}

// A rejection recorded after the rehearsal was queued must stop it at run time.
func TestRehearsalRechecksApprovalAtRunTime(t *testing.T) {
	c := setupS1Plan(t)
	approve(t, c, "approve", "lab_rehearsal")
	c.svc.Jobs.Inline = false
	job := m(c.svc.StartRehearsal(c.alice, c.prj, service.RehearseRequest{PlanID: c.plan.ID}, ""))
	m(c.svc.ApprovePlan(c.bob, c.prj, c.plan.ID, service.ApprovalRequest{Decision: "reject", Scope: "lab_rehearsal"}))
	got := runQueued(t, c, job)
	if got.State == domain.JobSucceeded || got.ErrorCode != service.CodeApprovalRequired {
		t.Fatalf("rehearsal after rejection: %s %s %s", got.State, got.ErrorCode, got.Error)
	}
	plan := m(c.svc.GetPlan(c.alice, c.prj, c.plan.ID))
	if plan.State != "REJECTED" || plan.Verdict == domain.VerdictLabVerified {
		t.Fatalf("rejected plan was overwritten: %s %s", plan.State, plan.Verdict)
	}
}

// A plan that expired while its rehearsal was queued must not be rehearsed.
func TestRehearsalRefusesExpiredPlan(t *testing.T) {
	c := setupS1Plan(t)
	now := c.plan.ExpiresAt.Add(-time.Hour)
	c.svc.Now = func() time.Time { return now }
	approve(t, c, "approve", "lab_rehearsal")
	now = c.plan.ExpiresAt.Add(time.Minute)
	if _, err := c.svc.StartRehearsal(c.alice, c.prj, service.RehearseRequest{PlanID: c.plan.ID}, ""); code(err) != service.CodeConflict {
		t.Fatalf("rehearsal of an expired plan: %v", err)
	}
	now = c.plan.ExpiresAt.Add(-time.Minute)
	c.svc.Jobs.Inline = false
	job := m(c.svc.StartRehearsal(c.alice, c.prj, service.RehearseRequest{PlanID: c.plan.ID}, ""))
	now = c.plan.ExpiresAt.Add(time.Minute)
	if got := runQueued(t, c, job); got.State == domain.JobSucceeded {
		t.Fatalf("queued rehearsal ran after the plan expired: %s", got.State)
	}
	if plan := m(c.svc.GetPlan(c.alice, c.prj, c.plan.ID)); plan.Verdict == domain.VerdictLabVerified {
		t.Fatalf("expired plan reached %s", plan.Verdict)
	}
}

// When the current case cannot be loaded, the stale-precondition guard fails closed
//.
func TestRehearsalStaleGuardFailsClosed(t *testing.T) {
	c := setupS1Plan(t)
	approve(t, c, "approve", "lab_rehearsal")
	if err := c.svc.Store.Delete(context.Background(), storage.KReconciliation, c.prj, c.finding.ReconciliationID); err != nil {
		t.Fatal(err)
	}
	job, err := c.svc.StartRehearsal(c.alice, c.prj, service.RehearseRequest{PlanID: c.plan.ID}, "")
	if err == nil && job.State == domain.JobSucceeded {
		t.Fatal("rehearsal ran although the precondition could not be re-checked")
	}
	if err == nil && job.ErrorCode != service.CodeInconclusive {
		t.Fatalf("job error code = %s (%s), want INCONCLUSIVE", job.ErrorCode, job.Error)
	}
	if plan := m(c.svc.GetPlan(c.alice, c.prj, c.plan.ID)); plan.Verdict == domain.VerdictLabVerified || plan.State == "REHEARSED" {
		t.Fatalf("plan rehearsed without a precondition check: %s %s", plan.State, plan.Verdict)
	}
}
