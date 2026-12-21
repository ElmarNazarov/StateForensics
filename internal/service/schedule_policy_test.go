package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

// SF-FR-01 / S10: a schedule its creator approved under a policy that allowed self-approval
// records that policy, and stops running (skipped, alerted, no budget spent) once the project
// policy forbids self-approval.
func TestSelfApprovedScheduleSkippedAfterPolicyForbidsSelfApproval(t *testing.T) {
	w := setup(t, s1ERP, s10WMS)
	w.svc.Cfg.AllowSelfApproval = true
	now := fixed
	w.svc.Now = func() time.Time { return now }
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	sc := m(w.svc.CreateSchedule(w.alice, w.project, service.ScheduleRequest{RuleSetID: w.rules, IntervalSeconds: 60, BudgetRuns: 5}))
	sc = m(w.svc.ApproveSchedule(w.alice, w.project, sc.ID))
	pol := m(w.svc.GetPolicy(w.alice, w.project))
	if sc.ApprovedBy != "alice" || sc.PolicyVersion != 0 || sc.PolicyHash != pol.Hash {
		t.Fatalf("self-approved schedule does not reference the policy: %+v", sc)
	}
	no, yes := false, true
	m(w.svc.SetPolicy(w.alice, w.project, service.PolicyUpdate{ExpectedVersion: 0, AllowSelfApproval: &no, ExportAllowed: &yes}))
	now = now.Add(2 * time.Minute)
	if n := w.svc.TickSchedules(context.Background()); n != 0 {
		t.Fatalf("self-approved schedule ran after the policy forbade self-approval: %d", n)
	}
	alerts, _ := m2a(w.svc.ListAlerts(w.alice, w.project, service.AlertFilter{}))
	if len(alerts) != 1 || alerts[0].Status != domain.AlertSkipped || alerts[0].Reason != "self_approval_withdrawn" {
		t.Fatalf("skip alert: %+v", alerts)
	}
	if scs := m(w.svc.ListSchedules(w.alice, w.project)); len(scs) != 1 || scs[0].RunsUsed != 0 {
		t.Fatalf("a skipped slot must not spend budget: %+v", scs)
	}
	// Approval by a second member under the new policy lets it run again.
	m(w.svc.ApproveSchedule(w.bob, w.project, sc.ID))
	now = now.Add(2 * time.Minute)
	if n := w.svc.TickSchedules(context.Background()); n != 1 {
		t.Fatalf("schedule approved by a second member did not run: %d", n)
	}
}
