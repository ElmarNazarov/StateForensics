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
	return setupS1PlanAt(t, importRoot, "2026-12-19T10:30:00Z", specs...)
}

// setupS1PlanAt is setupS1PlanWith with the reconciliation cutoff given.
func setupS1PlanAt(t *testing.T, importRoot, cutoff string, specs ...domain.SourceSpec) s1Case {
	t.Helper()
	svc := newSvcAt(t, importRoot)
	alice, bob := as("alice"), as("bob")
	// The sources are read at the cutoff when it is later than the service clock: a snapshot
	// shows its source only up to the time it was taken (min(cutoff, snapshot time)).
	if at, err := time.Parse(time.RFC3339, cutoff); err == nil && at.After(fixed) {
		svc.Now = func() time.Time { return at }
		defer func() { svc.Now = func() time.Time { return fixed } }()
	}
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "S1 recovery"}))
	if err := svc.AddMember(alice, prj.ID, "bob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, spec := range specs {
		s := m(svc.CreateSource(alice, prj.ID, spec))
		m(svc.ValidateSource(alice, prj.ID, s.ID))
		approveSrc(t, svc, alice, prj.ID, s.ID)
		m(svc.Ingest(alice, prj.ID, s.ID, 0))
		ids = append(ids, s.ID)
	}
	// A complete read covers cutoffs only up to its start (ADR-0004): for a cutoff after the
	// first reads, the sources are read again after the cutoff before reconciling.
	if ct, err := time.Parse(time.RFC3339, cutoff); err == nil && !ct.Before(svc.Now()) {
		start := svc.Now
		svc.Now = func() time.Time { return ct.Add(time.Minute) }
		defer func() { svc.Now = start }()
		for _, id := range ids {
			m(svc.Ingest(alice, prj.ID, id, 0))
		}
	}
	raw, _ := os.ReadFile(importRoot + "/rules.json")
	var doc service.RuleDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	rs := m(svc.CreateRuleSet(alice, prj.ID, doc))
	m(svc.ApproveRuleSet(bob, prj.ID, rs.ID))
	job := m(svc.StartReconciliation(alice, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID, Cutoff: cutoff}, ""))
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
// authority, a finding export is not exempt, and an export reject blocks. An
// expired plan cannot be exported.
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

// When the current case cannot be loaded, the stale-precondition guard fails closed.
func TestRehearsalStaleGuardFailsClosed(t *testing.T) {
	c := setupS1Plan(t)
	approve(t, c, "approve", "lab_rehearsal")
	if err := c.svc.Store.Delete(context.Background(), storage.KReconciliation, c.prj, c.finding.ReconciliationID); err != nil {
		t.Fatal(err)
	}
	job, err := c.svc.StartRehearsal(c.alice, c.prj, service.RehearseRequest{PlanID: c.plan.ID}, "")
	got := code(err)
	if err == nil {
		if job.State == domain.JobSucceeded {
			t.Fatal("rehearsal ran although the precondition could not be re-checked")
		}
		got = job.ErrorCode
	}
	if got != service.CodeInconclusive {
		t.Fatalf("rehearsal without a re-checkable precondition ended with %q, want INCONCLUSIVE", got)
	}
	plan := m(c.svc.GetPlan(c.alice, c.prj, c.plan.ID))
	if plan.Verdict == domain.VerdictLabVerified || plan.State == "REHEARSED" || plan.State == "STALE" {
		t.Fatalf("plan state %s verdict %s: an unconfirmable precondition is INCONCLUSIVE, neither rehearsed nor STALE", plan.State, plan.Verdict)
	}
	for _, tr := range m(c.svc.ListTrials(c.alice, c.prj, c.plan.ID)) {
		if tr.Mode == "lab" {
			t.Fatalf("a lab trial ran without a precondition check: %+v", tr)
		}
	}
	// The STALE path itself is covered by recovery_stale_test.go (newer snapshot, source
	// revision, newer reconciliation).
}

// SF-T-30: after a human repairs the source, verify-current-state re-reads the
// plan's approved sources (read-only) and reports VERIFIED_CURRENT_STATE (formerly
// RESOLVED); it records which snapshot
// batches it used. Without ingest permission it does not answer from a pre-plan ledger.
func TestVerifyCurrentStateRereadsSources(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"erp_order_lines.csv", "wms_reservations.jsonl", "rules.json"} {
		b, err := os.ReadFile("testdata/s1/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(root+"/"+f, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := setupS1PlanWith(t, root, erpSpec(), wmsSpec())
	now := fixed.Add(time.Minute)
	c.svc.Now = func() time.Time { return now }

	// The reviewer may verify but not ingest: the ledger predates the plan → inconclusive.
	if _, err := c.svc.VerifyCurrentState(c.bob, c.prj, c.plan.ID); code(err) != service.CodeInconclusive {
		t.Fatalf("verify from a pre-plan ledger without ingest permission: %v", err)
	}
	vr := m(c.svc.VerifyCurrentState(c.alice, c.prj, c.plan.ID))
	if vr.Status != service.StatusUnknown || vr.Reason != "STILL_MISMATCHED" || len(vr.SourceBatches) != 2 {
		t.Fatalf("before repair: %s/%s %v %s", vr.Status, vr.Reason, vr.SourceBatches, vr.Details)
	}
	// A human fixes the warehouse reservation outside StateForensics.
	fix := `{"event_id":"W-4","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:40:00Z"}` + "\n"
	fh, err := os.OpenFile(root+"/wms_reservations.jsonl", os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fh.WriteString(fix)
	_ = fh.Close()
	now = now.Add(time.Minute)
	vr = m(c.svc.VerifyCurrentState(c.alice, c.prj, c.plan.ID))
	if vr.Status != service.StatusVerifiedCurrent {
		t.Fatalf("after repair: %s/%s %s %s", vr.Status, vr.Reason, vr.Details, vr.Unaffected)
	}
	// SF-FR-32: the target's field values at plan time and now are recorded; no operator
	// action is inferred.
	var changes []struct {
		Before struct {
			Category string `json:"category"`
		} `json:"before"`
		After struct {
			Category string `json:"category"`
		} `json:"after"`
		FieldChanges []struct {
			Source string          `json:"source"`
			Field  string          `json:"field"`
			Before json.RawMessage `json:"before"`
			After  json.RawMessage `json:"after"`
		} `json:"field_changes"`
	}
	if err := json.Unmarshal(vr.Changes, &changes); err != nil || len(changes) != 1 {
		t.Fatalf("changes: %v %s", err, vr.Changes)
	}
	if changes[0].Before.Category != "CONFIRMED_MISMATCH" || changes[0].After.Category != "MATCHED" {
		t.Fatalf("target before/after: %s", vr.Changes)
	}
	sawReserved := false
	for _, fc := range changes[0].FieldChanges {
		if fc.Source == "warehouse" && fc.Field == "reserved" && string(fc.Before) != string(fc.After) {
			sawReserved = true
		}
	}
	if !sawReserved || !strings.Contains(vr.Note, "no inference is made about who changed a source") {
		t.Fatalf("field before/after or note missing: %s %q", vr.Changes, vr.Note)
	}
	// Now that fresh snapshots exist, the reviewer gets an answer from them.
	if vr := m(c.svc.VerifyCurrentState(c.bob, c.prj, c.plan.ID)); vr.Status != service.StatusVerifiedCurrent {
		t.Fatalf("reviewer after a fresh read: %s", vr.Status)
	}
}

// Verify-current-state re-reconciles the case views
// with the pipeline's other inputs. A warehouse record whose only event lies after the
// verification time has no observation at that cutoff: its state is unknown (SOURCE_GAP),
// never "expected record missing" (a false STILL_MISMATCHED).
func TestVerifyCurrentStateTreatsRecordObservedOnlyLaterAsUnknown(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"erp_order_lines.csv", "rules.json"} {
		b, err := os.ReadFile("testdata/s1/" + f)
		if err != nil {
			t.Fatal(err)
		}
		put(t, root, f, string(b))
	}
	put(t, root, "wms_reservations.jsonl", `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T12:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`)
	// The finding is confirmed at a cutoff after the warehouse event.
	c := setupS1PlanAt(t, root, "2026-12-19T13:00:00Z", erpSpec(), wmsSpec())
	// Verification at 11:01: the warehouse record of 10482 is observed only after that time.
	c.svc.Now = func() time.Time { return fixed.Add(time.Minute) }
	vr := m(c.svc.VerifyCurrentState(c.alice, c.prj, c.plan.ID))
	var details []map[string]string
	if err := json.Unmarshal(vr.Details, &details); err != nil {
		t.Fatal(err)
	}
	// With knowledge time (ADR-0004) nothing read after 11:01 is known: the record is unknown
	// (SOURCE_GAP, or NOT_EVALUATED when no read of its source is known yet), never missing.
	if vr.Reason == "STILL_MISMATCHED" || vr.Status != service.StatusUnknown || vr.Reason != "INCONCLUSIVE" || len(details) != 1 || (details[0]["category"] != "SOURCE_GAP" && details[0]["category"] != "NOT_EVALUATED") {
		t.Fatalf("verify with a record observed only after the cutoff: %s %s", vr.Status, vr.Details)
	}
}
