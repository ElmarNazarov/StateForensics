package service_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

const s10WMS = `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`

// Scenario S10: an approved, budgeted schedule runs reconciliation as its scoped service
// principal over already-ingested data and produces a sanitized, pull-based alert: counts per
// category, rule ids and versions, coverage, and no business keys or values. Revoking a source
// suspends the schedule (alerted); the budget caps runs; nothing is sent outbound.
func TestS10ScheduledReconciliationProducesSanitizedAlert(t *testing.T) {
	w := setup(t, s1ERP, s10WMS)
	now := fixed
	w.svc.Now = func() time.Time { return now }
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)

	if _, err := w.svc.CreateSchedule(w.alice, w.project, service.ScheduleRequest{RuleSetID: w.rules, IntervalSeconds: 3600, BudgetRuns: 2, AlertWebhook: "https://hooks.example.test/x"}); code(err) != service.CodeUnsupported {
		t.Fatalf("outbound alert delivery must be refused: %v", err)
	}
	sc := m(w.svc.CreateSchedule(w.alice, w.project, service.ScheduleRequest{RuleSetID: w.rules, IntervalSeconds: 3600, BudgetRuns: 2}))
	if _, err := w.svc.ApproveSchedule(w.alice, w.project, sc.ID); code(err) != service.CodePolicyDenied {
		t.Fatalf("creator must not approve: %v", err)
	}
	sc = m(w.svc.ApproveSchedule(w.bob, w.project, sc.ID))
	if !strings.HasPrefix(sc.Signature, "hmac-sha256:") || sc.RunAs != "svc:schedule:"+sc.ID || sc.RuleHash == "" {
		t.Fatalf("approved schedule: %+v", sc)
	}
	// Not due yet.
	if n := w.svc.TickSchedules(context.Background()); n != 0 {
		t.Fatalf("ran before it was due: %d", n)
	}
	now = now.Add(time.Hour + time.Minute)
	if n := w.svc.TickSchedules(context.Background()); n != 1 {
		t.Fatalf("due schedule ran %d times", n)
	}
	alerts, next := m2a(w.svc.ListAlerts(w.alice, w.project, service.AlertFilter{}))
	if len(alerts) != 1 || next != "" {
		t.Fatalf("alerts: %+v", alerts)
	}
	a := alerts[0]
	if a.Status != domain.AlertCompleted || a.ScheduleID != sc.ID || a.JobID == "" || a.ReconciliationID == "" || a.Seq != 1 {
		t.Fatalf("alert: %+v", a)
	}
	if a.ByCategory["CONFIRMED_MISMATCH"] != 1 || a.Severity != domain.SeverityCritical {
		t.Fatalf("10482 reserved 8 of 10 must yield a critical alert: %+v", a)
	}
	if len(a.Rules) != 1 || a.Rules[0].ID != "warehouse-reserved-eq-erp-qty" || a.Rules[0].Version != 1 || a.Rules[0].Findings < 1 {
		t.Fatalf("rules: %+v", a.Rules)
	}
	if a.Coverage.SourcesTotal != 2 {
		t.Fatalf("coverage: %+v", a.Coverage)
	}
	raw, _ := json.Marshal(a)
	for _, secret := range []string{"10482", "10483", "order_line:", "reserved_qty", "APPROVED"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("alert leaks business data %q: %s", secret, raw)
		}
	}
	// The run executed as the scoped schedule principal.
	job := m(w.svc.GetJob(w.alice, a.JobID))
	if job.CreatedBy != "svc:schedule:"+sc.ID {
		t.Fatalf("run identity: %s", job.CreatedBy)
	}
	// A run cannot be attributed to a schedule by a user.
	if _, err := w.svc.StartReconciliation(w.alice, w.project, service.ReconcileRequest{RuleSetID: w.rules, ScheduleID: sc.ID}, ""); code(err) != service.CodeInvalidInput {
		t.Fatalf("user-attributed schedule run: %v", err)
	}

	// Revoking a source the rule set reads suspends the schedule and alerts.
	m(w.svc.RevokeSource(w.alice, w.project, w.wms.ID))
	now = now.Add(2 * time.Hour)
	if n := w.svc.TickSchedules(context.Background()); n != 0 {
		t.Fatalf("suspended schedule ran: %d", n)
	}
	alerts, _ = m2a(w.svc.ListAlerts(w.alice, w.project, service.AlertFilter{}))
	if len(alerts) != 2 || alerts[1].Status != domain.AlertSuspended || alerts[1].Reason != "source_revoked" || alerts[1].Severity != domain.SeverityWarning {
		t.Fatalf("suspension alert: %+v", alerts)
	}
	// Cursor pagination and filters.
	page, nxt := m2a(w.svc.ListAlerts(w.alice, w.project, service.AlertFilter{Limit: 1}))
	if len(page) != 1 || nxt == "" {
		t.Fatalf("page 1: %d %q", len(page), nxt)
	}
	page2, _ := m2a(w.svc.ListAlerts(w.alice, w.project, service.AlertFilter{After: nxt, Limit: 1}))
	if len(page2) != 1 || page2[0].Seq != 2 {
		t.Fatalf("page 2: %+v", page2)
	}
	crit, _ := m2a(w.svc.ListAlerts(w.alice, w.project, service.AlertFilter{Severity: domain.SeverityCritical}))
	if len(crit) != 1 {
		t.Fatalf("severity filter: %d", len(crit))
	}
	if _, _, err := w.svc.ListAlerts(w.alice, w.project, service.AlertFilter{After: "../x"}); code(err) != service.CodeInvalidInput {
		t.Fatalf("bad cursor: %v", err)
	}
	if _, _, err := w.svc.ListAlerts(as("mallory"), w.project, service.AlertFilter{}); err == nil {
		t.Fatal("non-member read alerts")
	}
	counters, err := w.svc.AlertCounters(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, c := range counters {
		if c.Project == w.project {
			got[c.Severity] = c.Count
		}
	}
	if got[domain.SeverityCritical] != 1 || got[domain.SeverityWarning] != 1 {
		t.Fatalf("counters: %+v", counters)
	}
}

// Skipped slots alert too, without spending budget, and the budget caps total runs.
func TestS10ScheduleBudgetAndSkippedSlotAlerts(t *testing.T) {
	w := setup(t, s1ERP, s10WMS)
	now := fixed
	w.svc.Now = func() time.Time { return now }
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	sc := m(w.svc.CreateSchedule(w.alice, w.project, service.ScheduleRequest{RuleSetID: w.rules, IntervalSeconds: 60, BudgetRuns: 1}))
	m(w.svc.ApproveSchedule(w.bob, w.project, sc.ID))
	// The approver loses the right to approve schedules: the slot is skipped and alerted.
	if err := w.svc.RemoveMember(w.alice, w.project, "bob"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if n := w.svc.TickSchedules(context.Background()); n != 0 {
		t.Fatalf("ran without approver authority: %d", n)
	}
	alerts, _ := m2a(w.svc.ListAlerts(w.alice, w.project, service.AlertFilter{}))
	if len(alerts) != 1 || alerts[0].Status != domain.AlertSkipped || alerts[0].Reason != "approver_lacks_schedule_approve" {
		t.Fatalf("skip alert: %+v", alerts)
	}
	if err := w.svc.AddMember(w.alice, w.project, "bob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		now = now.Add(2 * time.Minute)
		w.svc.TickSchedules(context.Background())
	}
	scs := m(w.svc.ListSchedules(w.alice, w.project))
	if len(scs) != 1 || scs[0].RunsUsed != 1 {
		t.Fatalf("budget of 1 run: %+v", scs)
	}
}

func m2a(v []domain.ScheduleAlert, next string, err error) ([]domain.ScheduleAlert, string) {
	if err != nil {
		panic(err)
	}
	return v, next
}
