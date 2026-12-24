package service_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

// copyS1 copies the S1 inputs into a fresh import root the test may change.
func copyS1(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range []string{"erp_order_lines.csv", "wms_reservations.jsonl", "rules.json"} {
		b, err := os.ReadFile("testdata/s1/" + f)
		if err != nil {
			t.Fatal(err)
		}
		put(t, root, f, string(b))
	}
	return root
}

// rehearseErr runs a rehearsal inline and returns the error code it ended with ("" when it
// succeeded).
func rehearseErr(t *testing.T, c s1Case) string {
	t.Helper()
	job, err := c.svc.StartRehearsal(c.alice, c.prj, service.RehearseRequest{PlanID: c.plan.ID}, "")
	if err != nil {
		return code(err)
	}
	if job.State == domain.JobSucceeded {
		return ""
	}
	return job.ErrorCode
}

// assertStale checks that a rehearsal is refused as STALE, that no lab trial ran and that a
// second attempt is refused up front.
func assertStale(t *testing.T, c s1Case) {
	t.Helper()
	if got := rehearseErr(t, c); got != service.CodeConflict {
		t.Fatalf("rehearsal after the evidence changed ended with %q, want CONFLICT (STALE)", got)
	}
	plan := m(c.svc.GetPlan(c.alice, c.prj, c.plan.ID))
	if plan.State != "STALE" || plan.Verdict == domain.VerdictLabVerified {
		t.Fatalf("plan state %s verdict %s, want STALE", plan.State, plan.Verdict)
	}
	for _, tr := range m(c.svc.ListTrials(c.alice, c.prj, c.plan.ID)) {
		if tr.Mode == "lab" {
			t.Fatalf("a lab trial ran on a stale plan: %+v", tr)
		}
	}
	if _, err := c.svc.StartRehearsal(c.alice, c.prj, service.RehearseRequest{PlanID: c.plan.ID}, ""); code(err) != service.CodeConflict {
		t.Fatalf("a STALE plan was queued again: %v", err)
	}
}

// SF-FR-25 / SF-FR-26 / SF-FR-28, SF-T-24: a newer snapshot of a source ingested after
// planning changes the evidence the plan rests on; the rehearsal is refused and the plan
// becomes STALE (docs/guides/recovery-lab.md), although the reconciliation's frozen case
// is unchanged.
func TestRehearsalBecomesStaleAfterNewerSnapshot(t *testing.T) {
	root := copyS1(t)
	c := setupS1PlanWith(t, root, erpSpec(), wmsSpec())
	approve(t, c, "approve", "lab_rehearsal")
	// The warehouse now reports a different reservation for the target line.
	put(t, root, "wms_reservations.jsonl", `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-3","external_order_id":"10484","line_no":"1","reserved_qty":"0","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-4","external_order_id":"10482","line_no":"1","reserved_qty":"9","ts":"2026-12-19T10:50:00Z"}
`)
	c.svc.Now = func() time.Time { return fixed.Add(time.Minute) }
	wms := sourceID(t, c, "warehouse")
	m(c.svc.Ingest(c.alice, c.prj, wms, 0))
	assertStale(t, c)
}

// SF-FR-28, SF-T-24: an approved source spec revision after planning makes the plan STALE.
func TestRehearsalBecomesStaleAfterSourceRevision(t *testing.T) {
	c := setupS1PlanWith(t, copyS1(t), erpSpec(), wmsSpec())
	approve(t, c, "approve", "lab_rehearsal")
	next := wmsSpec()
	next.SchemaVersion = "wms-v2"
	next.Fields["priority"] = domain.FieldDef{Type: "string"}
	wms := sourceID(t, c, "warehouse")
	rev := m(c.svc.ProposeSourceRevision(c.alice, c.prj, wms, service.ProposeRevision{Spec: next, Reason: "priority column added"}))
	m(c.svc.ApproveSourceRevision(as(sourceApprover), c.prj, wms, rev.ID))
	assertStale(t, c)
}

// SF-FR-28, SF-T-24: a newer reconciliation that changed the finding (the source was
// repaired, the finding superseded) makes the plan STALE.
func TestRehearsalBecomesStaleAfterNewerReconciliation(t *testing.T) {
	root := copyS1(t)
	c := setupS1PlanWith(t, root, erpSpec(), wmsSpec())
	approve(t, c, "approve", "lab_rehearsal")
	put(t, root, "wms_reservations.jsonl", `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-3","external_order_id":"10484","line_no":"1","reserved_qty":"0","ts":"2026-12-19T10:00:05Z"}
`)
	c.svc.Now = func() time.Time { return fixed.Add(time.Minute) }
	m(c.svc.Ingest(c.alice, c.prj, sourceID(t, c, "warehouse"), 0))
	rec := m(c.svc.GetReconciliation(c.alice, c.prj, c.finding.ReconciliationID))
	job := m(c.svc.StartReconciliation(c.alice, c.prj, service.ReconcileRequest{RuleSetID: rec.RuleSetID, Cutoff: fixed.Add(time.Minute).Format(time.RFC3339)}, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("reconcile: %s %s", job.State, job.Error)
	}
	assertStale(t, c)
}

// Re-reading unchanged sources is not new evidence: the pin ignores ingest metadata, so
// the rehearsal still runs and verifies.
func TestRehearsalNotStaleAfterUnchangedReread(t *testing.T) {
	c := setupS1PlanWith(t, copyS1(t), erpSpec(), wmsSpec())
	approve(t, c, "approve", "lab_rehearsal")
	c.svc.Now = func() time.Time { return fixed.Add(time.Minute) }
	for _, name := range []string{"erp", "warehouse"} {
		m(c.svc.Ingest(c.alice, c.prj, sourceID(t, c, name), 0))
	}
	if got := rehearseErr(t, c); got != "" {
		t.Fatalf("rehearsal after an unchanged re-read: %s", got)
	}
	if p := m(c.svc.GetPlan(c.alice, c.prj, c.plan.ID)); p.State != "REHEARSED" || p.Verdict != domain.VerdictLabVerified {
		t.Fatalf("plan after an unchanged re-read: %s %s", p.State, p.Verdict)
	}
}

// SF-FR-28: plan inputs purged by retention before the lab run make the rehearsal
// INCONCLUSIVE (409, not an internal error): no lab trial runs and the plan is not
// rehearsed.
func TestRehearsalWithPurgedPlanInputsIsInconclusive(t *testing.T) {
	c := setupS1Plan(t)
	approve(t, c, "approve", "lab_rehearsal")
	var mr struct {
		Inputs string `json:"inputs_artifact"`
	}
	if err := json.Unmarshal(c.plan.ModelResult, &mr); err != nil || mr.Inputs == "" {
		t.Fatalf("plan inputs artifact: %v %s", err, c.plan.ModelResult)
	}
	if err := c.svc.CAS.Delete(context.Background(), "sanitized", mr.Inputs); err != nil {
		t.Fatal(err)
	}
	if got := rehearseErr(t, c); got != service.CodeInconclusive {
		t.Fatalf("rehearsal with purged plan inputs ended with %q, want INCONCLUSIVE", got)
	}
	if p := m(c.svc.GetPlan(c.alice, c.prj, c.plan.ID)); p.State == "REHEARSED" || p.Verdict == domain.VerdictLabVerified {
		t.Fatalf("plan %s %s after purged inputs", p.State, p.Verdict)
	}
	for _, tr := range m(c.svc.ListTrials(c.alice, c.prj, c.plan.ID)) {
		if tr.Mode == "lab" {
			t.Fatalf("a lab trial ran without plan inputs: %+v", tr)
		}
	}
}

func sourceID(t *testing.T, c s1Case, name string) string {
	t.Helper()
	for _, s := range m(c.svc.ListSources(c.alice, c.prj)) {
		if s.Spec.SourceID == name {
			return s.ID
		}
	}
	t.Fatalf("no source %s", name)
	return ""
}

// refusingLab runs the real lab, then reports the plan's first action as refused (409) and
// unacknowledged while keeping the lab's after-state. It stands for a lab whose state
// reached the target although an action of the plan never ran.
type refusingLab struct{ service.LabRunner }

func (l refusingLab) Rehearse(ctx context.Context, req service.LabRequest) (service.LabResult, error) {
	res, err := l.LabRunner.Rehearse(ctx, req)
	if err != nil {
		return res, err
	}
	res.Conflicts = append(res.Conflicts, "action 0: refused: nothing to compensate")
	res.Acknowledged = 0
	return res, nil
}

// SF-FR-29 / SF-FR-30 / SF-T-28: LAB_VERIFIED is impossible when a planned action was refused
// or not acknowledged in the main run; the refusal reaches the oracle and the trial evidence.
func TestRehearsalWithRefusedActionIsNotLabVerified(t *testing.T) {
	c := setupS1Plan(t)
	c.svc.Lab = refusingLab{c.svc.Lab}
	approve(t, c, "approve", "lab_rehearsal")
	if got := rehearseErr(t, c); got != "" {
		t.Fatalf("rehearsal: %s", got)
	}
	tr := labTrialOf(t, c)
	if tr.Verdict == domain.VerdictLabVerified {
		t.Fatalf("LAB_VERIFIED with a refused action: %s", tr.Checks)
	}
	ch := checksOf(t, tr.Checks)["all_actions_acknowledged"]
	if ch.Executed == nil || !*ch.Executed || ch.Passed || !strings.Contains(ch.Detail, "nothing to compensate") {
		t.Fatalf("acknowledgement check: %+v", ch)
	}
	if !checksOf(t, tr.Checks)["target_invariants_pass"].Passed {
		t.Fatalf("the target should match; only the refusal may block the verdict: %s", tr.Checks)
	}
	// The stored evidence re-derives the same verdict offline.
	rv := m(c.svc.ReverifyTrial(c.alice, c.prj, tr.ID))
	if rv["verdict_reproduced"] != true {
		t.Fatalf("reverify: %v", rv)
	}
}
