package service_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// §9 surface (SF-FR-34): entity views, reconciliation resume and review, rule components and
// plan cancel.

const surfaceWMS = `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"9","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`

func surfaceWorld(t *testing.T) *world {
	t.Helper()
	w := setup(t, s1ERP, surfaceWMS)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	for _, m := range []struct {
		subject string
		role    domain.Role
	}{{"dev", domain.RoleDeveloper}, {"aud", domain.RoleAuditor}, {"ops", domain.RoleOperator}} {
		if err := w.svc.AddMember(w.alice, w.project, m.subject, m.role); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// Entity views show what every source of a completed run says about one entity, with the
// evidence each state was projected from, rebuilt from the run's frozen inputs.
func TestEntityViewsAcrossSourcesWithProvenance(t *testing.T) {
	w := surfaceWorld(t)
	w.reconcile(t, "2026-12-19T10:30:00Z")
	v, err := w.svc.GetEntityViews(as("aud"), w.project, "order_line:10482|1", "")
	if err != nil {
		t.Fatal(err)
	}
	if v.ReconciliationID != w.lastRec || v.EntityType != "order_line" || v.RuleSetID != w.rules || v.RuleHash == "" || v.EventsDigest == "" {
		t.Fatalf("provenance: %+v", v)
	}
	if len(v.Views) != 2 || v.Views[0].Source != "erp" || v.Views[1].Source != "warehouse" {
		t.Fatalf("views: %+v", v.Views)
	}
	for _, sv := range v.Views {
		if !sv.Present || sv.Completeness == nil {
			t.Fatalf("%s: present=%v completeness=%v", sv.Source, sv.Present, sv.Completeness)
		}
		var ev []map[string]any
		if err := json.Unmarshal(sv.Evidence, &ev); err != nil || len(ev) == 0 || ev[0]["digest"] == "" || ev[0]["event_id"] == "" {
			t.Fatalf("%s evidence: %s", sv.Source, sv.Evidence)
		}
	}
	if !strings.Contains(string(v.Views[0].Fields), "10") || !strings.Contains(string(v.Views[1].Fields), "9") {
		t.Fatalf("field values: erp %s warehouse %s", v.Views[0].Fields, v.Views[1].Fields)
	}
	// An explicit run gives the same views.
	again := m(w.svc.GetEntityViews(as("aud"), w.project, "order_line:10482|1", w.lastRec))
	if string(again.Views[1].Evidence) != string(v.Views[1].Evidence) {
		t.Fatal("explicit reconciliation differs from the default")
	}
	if _, err := w.svc.GetEntityViews(as("aud"), w.project, "order_line:99999|9", ""); code(err) != service.CodeNotFound {
		t.Fatalf("unknown entity: %v", err)
	}
	if _, err := w.svc.GetEntityViews(as("aud"), w.project, "no-type", ""); code(err) != service.CodeInvalidInput {
		t.Fatalf("logical id without type: %v", err)
	}
	if _, err := w.svc.GetEntityViews(as("aud"), w.project, "reservation:1|1", ""); code(err) != service.CodeNotFound {
		t.Fatalf("entity type no rule set declares: %v", err)
	}
	// The operator manages ingestion but is not an evidence reader; outsiders see nothing.
	if _, err := w.svc.GetEntityViews(as("ops"), w.project, "order_line:10482|1", ""); code(err) != service.CodePolicyDenied {
		t.Fatalf("operator: %v", err)
	}
	if _, err := w.svc.GetEntityViews(as("mallory"), w.project, "order_line:10482|1", ""); err == nil {
		t.Fatal("non-member must not read entity views")
	}
}

// Views exist only for completed runs (an explicit failed run is a conflict, no run is 404).
func TestEntityViewsNeedACompletedRun(t *testing.T) {
	w := surfaceWorld(t)
	failed := domain.Reconciliation{ID: "rec_failed", ProjectID: w.project, State: domain.RecFailed, RuleSetID: w.rules, Cutoff: "2026-12-19T10:30:00Z", CreatedBy: "alice", CreatedAt: fixed}
	if err := w.svc.Store.Create(context.Background(), storage.KReconciliation, w.project, failed.ID, failed); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.GetEntityViews(w.alice, w.project, "order_line:10482|1", failed.ID); code(err) != service.CodeConflict {
		t.Fatalf("failed run: %v", err)
	}
	if _, err := w.svc.GetEntityViews(w.alice, w.project, "order_line:10482|1", ""); code(err) != service.CodeNotFound {
		t.Fatalf("no completed run: %v", err)
	}
}

// A failed or cancelled run resumes as a new job with the same rule set, cutoff and knowledge
// time; completed runs and runs already resumed are not resumed again.
func TestResumeReconciliation(t *testing.T) {
	w := surfaceWorld(t)
	knownAt := "2026-12-19T10:59:00Z"
	failed := domain.Reconciliation{ID: "rec_failed", ProjectID: w.project, State: domain.RecFailed, RuleSetID: w.rules, Cutoff: "2026-12-19T10:30:00Z", KnownAt: knownAt,
		CreatedBy: "alice", CreatedAt: fixed, Parameters: map[string]string{"note": "x", "findings_artifact": "sha256:old"}}
	if err := w.svc.Store.Create(context.Background(), storage.KReconciliation, w.project, failed.ID, failed); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.ResumeReconciliation(as("aud"), w.project, failed.ID, ""); code(err) != service.CodePolicyDenied {
		t.Fatalf("auditor resume: %v", err)
	}
	job := m(w.svc.ResumeReconciliation(as("ops"), w.project, failed.ID, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("resumed job: %s %s", job.State, job.Error)
	}
	var res struct {
		ID string `json:"reconciliation_id"`
	}
	_ = json.Unmarshal(job.Result, &res)
	next := m(w.svc.GetReconciliation(w.alice, w.project, res.ID))
	if next.ResumedFrom != failed.ID || next.Cutoff != failed.Cutoff || next.KnownAt != knownAt || next.RuleSetID != w.rules || next.State != domain.RecCompleted {
		t.Fatalf("resumed run: %+v", next)
	}
	if next.Parameters["note"] != "x" || next.Parameters["findings_artifact"] == "sha256:old" {
		t.Fatalf("parameters: %v", next.Parameters)
	}
	if _, err := w.svc.ResumeReconciliation(as("ops"), w.project, failed.ID, ""); code(err) != service.CodeConflict {
		t.Fatalf("second resume of a run already resumed: %v", err)
	}
	if _, err := w.svc.ResumeReconciliation(as("ops"), w.project, next.ID, ""); code(err) != service.CodeConflict {
		t.Fatalf("resume of a completed run: %v", err)
	}
	if _, err := w.svc.ResumeReconciliation(as("ops"), w.project, "rec_none", ""); code(err) != service.CodeNotFound {
		t.Fatalf("resume of an unknown run: %v", err)
	}
	// Only resume sets resumed_from.
	if _, err := w.svc.StartReconciliation(w.alice, w.project, service.ReconcileRequest{RuleSetID: w.rules, ResumedFrom: failed.ID}, ""); code(err) != service.CodeInvalidInput {
		t.Fatalf("client-set resumed_from: %v", err)
	}
	audit := m(w.svc.Audit(w.alice, w.project, 0, 1000))
	found := false
	for _, e := range audit {
		found = found || (e.Action == "reconcile.resume" && e.Object == failed.ID)
	}
	if !found {
		t.Fatal("resume not audited")
	}
}

// A completed run is signed off by a reviewer other than whoever ran it; the review is final.
func TestReviewReconciliationFourEyes(t *testing.T) {
	w := surfaceWorld(t)
	w.reconcile(t, "2026-12-19T10:30:00Z")
	rec := w.lastRec
	if _, err := w.svc.ReviewReconciliation(w.alice, w.project, rec, service.ReconciliationReview{Decision: "accept"}); code(err) != service.CodePolicyDenied {
		t.Fatalf("self review: %v", err)
	}
	if _, err := w.svc.ReviewReconciliation(as("dev"), w.project, rec, service.ReconciliationReview{Decision: "accept"}); code(err) != service.CodePolicyDenied {
		t.Fatalf("developer review: %v", err)
	}
	if _, err := w.svc.ReviewReconciliation(w.bob, w.project, rec, service.ReconciliationReview{Decision: "maybe"}); code(err) != service.CodeInvalidInput {
		t.Fatalf("bad decision: %v", err)
	}
	got := m(w.svc.ReviewReconciliation(w.bob, w.project, rec, service.ReconciliationReview{Decision: "accept", Comment: "coverage complete"}))
	if got.Review != "accepted" || got.ReviewedBy != "bob" || got.ReviewedAt == nil || got.ReviewComment != "coverage complete" {
		t.Fatalf("review: %+v", got)
	}
	if again := m(w.svc.ReviewReconciliation(w.bob, w.project, rec, service.ReconciliationReview{Decision: "accept"})); again.Review != "accepted" {
		t.Fatal("same decision must be idempotent")
	}
	if _, err := w.svc.ReviewReconciliation(w.bob, w.project, rec, service.ReconciliationReview{Decision: "reject"}); code(err) != service.CodeConflict {
		t.Fatalf("changing a final review: %v", err)
	}
	failed := domain.Reconciliation{ID: "rec_failed", ProjectID: w.project, State: domain.RecFailed, RuleSetID: w.rules, CreatedBy: "alice", CreatedAt: fixed}
	_ = w.svc.Store.Create(context.Background(), storage.KReconciliation, w.project, failed.ID, failed)
	if _, err := w.svc.ReviewReconciliation(w.bob, w.project, failed.ID, service.ReconciliationReview{Decision: "accept"}); code(err) != service.CodeConflict {
		t.Fatalf("review of a failed run: %v", err)
	}
}

// Mappings, authorities and invariants are first-class resources stored as rule-set
// versions: a component change is a new engine-validated draft that a different reviewer
// approves.
func TestRuleComponentsAreVersionedAndReviewed(t *testing.T) {
	w := surfaceWorld(t)
	for _, c := range []string{"mappings", "authorities", "invariants"} {
		list := m(w.svc.ListRuleComponents(as("ops"), w.project, c, ""))
		if len(list) != 1 || list[0].Component != c || list[0].Version != 1 || list[0].Status != "approved" || list[0].Hash == "" || string(list[0].Spec) == "null" {
			t.Fatalf("%s: %+v", c, list)
		}
	}
	base := m(w.svc.GetRuleComponent(w.alice, w.project, "invariants", w.rules))
	var invs []map[string]any
	if err := json.Unmarshal(base.Spec, &invs); err != nil {
		t.Fatal(err)
	}
	invs[0]["lagSeconds"] = 300
	spec, _ := json.Marshal(invs)
	if _, err := w.svc.ProposeRuleComponent(w.bob, w.project, "invariants", service.RuleComponentRequest{RuleSet: base.RuleSet, Spec: spec}); code(err) != service.CodePolicyDenied {
		t.Fatalf("reviewer cannot author rules: %v", err)
	}
	v2 := m(w.svc.ProposeRuleComponent(as("dev"), w.project, "invariants", service.RuleComponentRequest{RuleSet: base.RuleSet, Spec: spec, BaseVersion: 1}))
	if v2.Version != 2 || v2.Status != "draft" || v2.Hash == base.Hash || v2.ID == base.ID {
		t.Fatalf("proposed: %+v", v2)
	}
	// Other components are carried over unchanged.
	if a1, a2 := m(w.svc.GetRuleComponent(w.alice, w.project, "mappings", w.rules)), m(w.svc.GetRuleComponent(w.alice, w.project, "mappings", v2.ID)); a1.Hash != a2.Hash {
		t.Fatal("mappings changed by an invariants proposal")
	}
	if _, err := w.svc.ProposeRuleComponent(as("dev"), w.project, "invariants", service.RuleComponentRequest{RuleSet: base.RuleSet, Spec: spec, BaseVersion: 1}); code(err) != service.CodeConflict {
		t.Fatalf("stale base version: %v", err)
	}
	if _, err := w.svc.ProposeRuleComponent(as("dev"), w.project, "invariants", service.RuleComponentRequest{RuleSet: "nope", Spec: spec}); code(err) != service.CodeNotFound {
		t.Fatalf("unknown rule set: %v", err)
	}
	if _, err := w.svc.ProposeRuleComponent(as("dev"), w.project, "invariants", service.RuleComponentRequest{RuleSet: base.RuleSet, Spec: json.RawMessage("null")}); code(err) != service.CodeInvalidInput {
		t.Fatalf("null spec: %v", err)
	}
	if _, err := w.svc.ProposeRuleComponent(as("dev"), w.project, "macros", service.RuleComponentRequest{RuleSet: base.RuleSet, Spec: spec}); code(err) != service.CodeInvalidInput {
		t.Fatalf("unknown component: %v", err)
	}
	// An invalid component is stored as an invalid version and refused.
	bad := json.RawMessage(`[{"id":"x","version":1,"entityType":"order_line","statement":{"op":"eq","args":[{"field":"nope","source":"nowhere"}]}}]`)
	if _, err := w.svc.ProposeRuleComponent(as("dev"), w.project, "invariants", service.RuleComponentRequest{RuleSet: base.RuleSet, Spec: bad}); code(err) != service.CodeInvalidInput {
		t.Fatalf("invalid invariants: %v", err)
	}
	// Four-eyes approval.
	if _, err := w.svc.ApproveRuleComponent(as("dev"), w.project, "invariants", v2.ID); code(err) != service.CodePolicyDenied {
		t.Fatalf("author approval: %v", err)
	}
	ok := m(w.svc.ApproveRuleComponent(w.bob, w.project, "invariants", v2.ID))
	if ok.Status != "approved" || ok.ApprovedBy != "bob" {
		t.Fatalf("approved: %+v", ok)
	}
	if list := m(w.svc.ListRuleComponents(w.alice, w.project, "invariants", base.RuleSet)); len(list) < 2 {
		t.Fatalf("versions by name: %d", len(list))
	}
	if list := m(w.svc.ListRuleComponents(w.alice, w.project, "invariants", "other")); len(list) != 0 {
		t.Fatalf("filter by name: %d", len(list))
	}
	if _, err := w.svc.ListRuleComponents(as("mallory"), w.project, "invariants", ""); err == nil {
		t.Fatal("non-member listed rule components")
	}
}

// A plan is withdrawn by its author side or a reviewer; it can then neither be approved nor
// rehearsed, and its queued rehearsals are cancelled.
func TestCancelPlan(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "cancel"}))
	for s, r := range map[string]domain.Role{"dev": domain.RoleDeveloper, "rev": domain.RoleReviewer, "aud": domain.RoleAuditor, "ops": domain.RoleOperator} {
		if err := svc.AddMember(alice, prj.ID, s, r); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	plan := domain.RecoveryPlan{ID: "plan_1", ProjectID: prj.ID, FindingIDs: []string{"f1"}, Selected: "c1", State: "PROPOSED", CreatedBy: "dev", CreatedAt: fixed, ExpiresAt: fixed.Add(24 * time.Hour)}
	if err := svc.Store.Create(ctx, storage.KPlan, prj.ID, plan.ID, plan); err != nil {
		t.Fatal(err)
	}
	in, _ := json.Marshal(service.RehearseRequest{PlanID: plan.ID})
	other, _ := json.Marshal(service.RehearseRequest{PlanID: "plan_2"})
	for id, input := range map[string][]byte{"job_r1": in, "job_r2": other} {
		j := domain.Job{ID: id, ProjectID: prj.ID, Kind: "rehearse", State: domain.JobQueued, Input: input, CreatedBy: "dev", CreatedAt: fixed}
		if err := svc.Store.Create(ctx, storage.KJob, storage.GlobalProject, id, j); err != nil {
			t.Fatal(err)
		}
	}
	for _, who := range []string{"aud", "ops"} {
		if _, err := svc.CancelPlan(as(who), prj.ID, plan.ID, service.PlanCancelRequest{}); code(err) != service.CodePolicyDenied {
			t.Fatalf("%s cancel: %v", who, err)
		}
	}
	got := m(svc.CancelPlan(as("rev"), prj.ID, plan.ID, service.PlanCancelRequest{Reason: "superseded by a newer finding"}))
	if got.State != service.PlanCancelled || got.CancelledBy != "rev" || got.CancelledAt == nil || got.CancelReason == "" {
		t.Fatalf("cancelled: %+v", got)
	}
	if again := m(svc.CancelPlan(as("dev"), prj.ID, plan.ID, service.PlanCancelRequest{})); again.CancelledBy != "rev" {
		t.Fatal("cancel must be idempotent")
	}
	var j1, j2 domain.Job
	_ = svc.Store.Get(ctx, storage.KJob, storage.GlobalProject, "job_r1", &j1)
	_ = svc.Store.Get(ctx, storage.KJob, storage.GlobalProject, "job_r2", &j2)
	if j1.State != domain.JobCancelled || j2.State != domain.JobQueued {
		t.Fatalf("rehearsal jobs: plan's %s, other plan's %s", j1.State, j2.State)
	}
	if _, err := svc.ApprovePlan(as("rev"), prj.ID, plan.ID, service.ApprovalRequest{Decision: "approve"}); code(err) != service.CodeConflict {
		t.Fatalf("approving a cancelled plan: %v", err)
	}
	if _, err := svc.StartRehearsal(as("dev"), prj.ID, service.RehearseRequest{PlanID: plan.ID}, ""); code(err) != service.CodeConflict {
		t.Fatalf("rehearsing a cancelled plan: %v", err)
	}
	if _, err := svc.CancelPlan(as("dev"), prj.ID, "plan_none", service.PlanCancelRequest{}); code(err) != service.CodeNotFound {
		t.Fatalf("unknown plan: %v", err)
	}
	if _, err := svc.CancelPlan(as("dev"), prj.ID, plan.ID, service.PlanCancelRequest{Reason: strings.Repeat("x", 2001)}); code(err) != service.CodeInvalidInput {
		t.Fatalf("long reason: %v", err)
	}
}
