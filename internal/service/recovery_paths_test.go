package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// pathsPlanEnv is a project (owner alice, reviewer bob, developer dev, auditor aud) holding a
// stored recovery plan created by dev, with no engine-produced case behind it.
type pathsPlanEnv struct {
	s       *Service
	now     *time.Time
	project string
	plan    domain.RecoveryPlan
}

func pathsNewPlanEnv(t *testing.T) *pathsPlanEnv {
	t.Helper()
	s := newBareSvc(t)
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	prj, err := s.CreateProject(pathsAs("alice"), CreateProject{Name: "paths-plans"})
	if err != nil {
		t.Fatal(err)
	}
	for sub, role := range map[string]domain.Role{"bob": domain.RoleReviewer, "dev": domain.RoleDeveloper, "aud": domain.RoleAuditor} {
		if err := s.AddMember(pathsAs("alice"), prj.ID, sub, role); err != nil {
			t.Fatal(err)
		}
	}
	plan := domain.RecoveryPlan{ID: "plan_paths", ProjectID: prj.ID, FindingIDs: []string{"fnd_paths_missing"}, Selected: "c1", State: "PROPOSED",
		Candidates: json.RawMessage(`[{"id":"c1"}]`), PreconditionHash: "pre", ExpiresAt: now.Add(time.Hour), CreatedBy: "dev", CreatedAt: now}
	e := &pathsPlanEnv{s: s, now: &now, project: prj.ID, plan: plan}
	e.put(t, plan)
	return e
}

func (e *pathsPlanEnv) put(t *testing.T, p domain.RecoveryPlan) {
	t.Helper()
	if err := e.s.Store.Put(context.Background(), storage.KPlan, e.project, p.ID, p); err != nil {
		t.Fatal(err)
	}
}

func (e *pathsPlanEnv) get(t *testing.T, id string) domain.RecoveryPlan {
	t.Helper()
	var p domain.RecoveryPlan
	if err := e.s.Store.Get(context.Background(), storage.KPlan, e.project, id, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// withInputs stores a plan-inputs artifact for the plan and returns the updated plan.
func (e *pathsPlanEnv) withInputs(t *testing.T, p domain.RecoveryPlan, in planInputs) domain.RecoveryPlan {
	t.Helper()
	b, _ := json.Marshal(in)
	art, err := e.s.putArtifact(context.Background(), e.project, "plan-inputs.json", "sanitized", b, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	p.ModelResult, _ = json.Marshal(map[string]any{"inputs_artifact": art.Digest, "constraints": map[string]any{"max_entities": 1}})
	e.put(t, p)
	return p
}

// Plans are evidence: reading them needs evidence access; non-members learn nothing.
func TestPathsPlanReadAccess(t *testing.T) {
	e := pathsNewPlanEnv(t)
	if _, err := e.s.GetPlan(pathsAs("mallory"), e.project, e.plan.ID); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member get: %v", err)
	}
	if _, err := e.s.ListPlans(pathsAs("mallory"), e.project); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member list: %v", err)
	}
	p, err := e.s.GetPlan(pathsAs("aud"), e.project, e.plan.ID)
	if err != nil || p.ID != e.plan.ID {
		t.Fatalf("auditor get: %+v %v", p, err)
	}
	ps, err := e.s.ListPlans(pathsAs("aud"), e.project)
	if err != nil || len(ps) != 1 {
		t.Fatalf("auditor list: %d %v", len(ps), err)
	}
}

// Plan approval (SF-FR-31): a separate reviewer, a known decision and scope, an unexpired
// plan; approvals are idempotent and a rejection marks the plan.
func TestPathsApprovePlanRules(t *testing.T) {
	e := pathsNewPlanEnv(t)
	bob := pathsAs("bob")
	bad := []struct {
		name string
		ctx  context.Context
		id   string
		req  ApprovalRequest
		want string
	}{
		{"non-member", pathsAs("mallory"), e.plan.ID, ApprovalRequest{Decision: "approve"}, CodeNotFound},
		{"developer", pathsAs("dev"), e.plan.ID, ApprovalRequest{Decision: "approve"}, CodePolicyDenied},
		{"bad decision", bob, e.plan.ID, ApprovalRequest{Decision: "ok"}, CodeInvalidInput},
		{"bad scope", bob, e.plan.ID, ApprovalRequest{Decision: "approve", Scope: "production"}, CodeInvalidInput},
		{"missing plan", bob, "plan_missing", ApprovalRequest{Decision: "approve"}, CodeNotFound},
	}
	for _, c := range bad {
		if _, err := e.s.ApprovePlan(c.ctx, e.project, c.id, c.req); pathsCode(err) != c.want {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	own := e.plan
	own.ID, own.CreatedBy = "plan_paths_own", "bob"
	e.put(t, own)
	if _, err := e.s.ApprovePlan(bob, e.project, own.ID, ApprovalRequest{Decision: "approve"}); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("author approving: %v", err)
	}
	old := e.plan
	old.ID, old.ExpiresAt = "plan_paths_old", e.now.Add(-time.Minute)
	e.put(t, old)
	if _, err := e.s.ApprovePlan(bob, e.project, old.ID, ApprovalRequest{Decision: "approve"}); pathsCode(err) != CodeConflict {
		t.Fatalf("expired plan: %v", err)
	}
	a, err := e.s.ApprovePlan(bob, e.project, e.plan.ID, ApprovalRequest{Decision: "approve"})
	if err != nil || a.Scope != "lab_rehearsal" || a.Reviewer != "bob" || a.InputHash == "" {
		t.Fatalf("approve: %+v %v", a, err)
	}
	if p := e.get(t, e.plan.ID); p.State != "APPROVED_FOR_LAB" || p.ApprovalID != a.ID {
		t.Fatalf("plan after approval: %+v", p)
	}
	again, err := e.s.ApprovePlan(bob, e.project, e.plan.ID, ApprovalRequest{Decision: "approve"})
	if err != nil || again.ID != a.ID || !again.CreatedAt.Equal(a.CreatedAt) {
		t.Fatalf("idempotent approval: %+v %v", again, err)
	}
	if !e.s.validApproval(context.Background(), e.project, e.get(t, e.plan.ID), "lab_rehearsal") {
		t.Fatal("approval must be valid")
	}
	if e.s.validApproval(context.Background(), e.project, e.get(t, e.plan.ID), "export") {
		t.Fatal("a lab approval does not cover export")
	}
	if _, err := e.s.ApprovePlan(bob, e.project, e.plan.ID, ApprovalRequest{Decision: "reject", Scope: "export", Comment: "no"}); err != nil {
		t.Fatal(err)
	}
	if p := e.get(t, e.plan.ID); p.State != "REJECTED" {
		t.Fatalf("rejected plan state: %s", p.State)
	}
	// Store failures: an unreadable policy and an unwritable approval.
	f := pathsFaults(e.s)
	f.set("get:"+auth.KPolicy, errPathsStore)
	if _, err := e.s.ApprovePlan(bob, e.project, e.plan.ID, ApprovalRequest{Decision: "approve"}); !errors.Is(err, errPathsStore) {
		t.Fatalf("policy failure: %v", err)
	}
	if e.s.validApproval(context.Background(), e.project, e.plan, "lab_rehearsal") {
		t.Fatal("an unreadable policy must fail closed")
	}
	f.set("get:"+auth.KPolicy, nil)
	f.set("put:"+storage.KApproval, errPathsStore)
	if _, err := e.s.ApprovePlan(bob, e.project, e.plan.ID, ApprovalRequest{Decision: "approve", Scope: "export"}); !errors.Is(err, errPathsStore) {
		t.Fatalf("approval write failure: %v", err)
	}
}

// A rehearsal needs a safe candidate, an unexpired, unrejected, fresh plan, a valid approval
// and a lab runner; each refusal names its reason.
func TestPathsStartRehearsalPreconditions(t *testing.T) {
	e := pathsNewPlanEnv(t)
	dev := pathsAs("dev")
	if _, err := e.s.StartRehearsal(pathsAs("mallory"), e.project, RehearseRequest{PlanID: e.plan.ID}, ""); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	if _, err := e.s.StartRehearsal(dev, e.project, RehearseRequest{PlanID: "plan_missing"}, ""); pathsCode(err) != CodeNotFound {
		t.Fatalf("missing plan: %v", err)
	}
	cases := []struct {
		name string
		mut  func(*domain.RecoveryPlan)
		want string
	}{
		{"no safe candidate", func(p *domain.RecoveryPlan) { p.Selected = "" }, CodePolicyDenied},
		{"expired", func(p *domain.RecoveryPlan) { p.ExpiresAt = e.now.Add(-time.Second) }, CodeConflict},
		{"rejected", func(p *domain.RecoveryPlan) { p.State = "REJECTED" }, CodeApprovalRequired},
		{"stale", func(p *domain.RecoveryPlan) { p.State = "STALE" }, CodeConflict},
		{"unapproved", func(*domain.RecoveryPlan) {}, CodeApprovalRequired},
	}
	for _, c := range cases {
		p := e.plan
		c.mut(&p)
		e.put(t, p)
		if _, err := e.s.StartRehearsal(dev, e.project, RehearseRequest{PlanID: p.ID}, ""); pathsCode(err) != c.want {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	e.put(t, e.plan)
	if _, err := e.s.ApprovePlan(pathsAs("bob"), e.project, e.plan.ID, ApprovalRequest{Decision: "approve"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.StartRehearsal(dev, e.project, RehearseRequest{PlanID: e.plan.ID}, ""); pathsCode(err) != CodeUnsupported {
		t.Fatalf("no lab runner: %v", err)
	}
}

// The rehearsal job re-checks the plan and fails closed when its inputs or case are gone.
func TestPathsRunRehearsalFailsClosed(t *testing.T) {
	e := pathsNewPlanEnv(t)
	ctx := context.Background()
	job := &domain.Job{ID: "job_paths_reh", ProjectID: e.project, CreatedBy: "dev"}
	if _, err := e.s.runRehearsal(ctx, job, RehearseRequest{PlanID: "plan_missing"}); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing plan: %v", err)
	}
	if _, err := e.s.runRehearsal(ctx, job, RehearseRequest{PlanID: e.plan.ID}); pathsCode(err) != CodeApprovalRequired {
		t.Fatalf("unapproved: %v", err)
	}
	if _, err := e.s.ApprovePlan(pathsAs("bob"), e.project, e.plan.ID, ApprovalRequest{Decision: "approve"}); err != nil {
		t.Fatal(err)
	}
	// No plan-inputs artifact.
	if _, err := e.s.runRehearsal(ctx, job, RehearseRequest{PlanID: e.plan.ID}); err == nil {
		t.Fatal("rehearsal without plan inputs must fail")
	}
	// Inputs present but the finding behind the plan is gone: the precondition cannot be
	// confirmed, so the run is inconclusive.
	p := e.withInputs(t, e.get(t, e.plan.ID), planInputs{Cutoff: "2026-12-19T10:00:00Z"})
	_, err := e.s.runRehearsal(ctx, job, RehearseRequest{PlanID: p.ID})
	if pathsCode(err) != CodeInconclusive || !strings.Contains(err.Error(), "precondition") {
		t.Fatalf("missing case: %v", err)
	}
}

// Without a free lab slot the caller's deadline ends the wait as inconclusive.
func TestPathsAcquireLabHonoursDeadline(t *testing.T) {
	s := newBareSvc(t)
	var releases []func()
	for i := 0; i < cap(s.labSlots); i++ {
		r, err := s.acquireLab(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.acquireLab(ctx); pathsCode(err) != CodeInconclusive {
		t.Fatalf("full lab: %v", err)
	}
	releases[0]()
	r, err := s.acquireLab(context.Background())
	if err != nil {
		t.Fatalf("freed slot: %v", err)
	}
	r()
	for _, rel := range releases[1:] {
		rel()
	}
}

// ReverifyTrial re-derives a verdict only from stored lab evidence.
func TestPathsReverifyTrialNeedsEvidence(t *testing.T) {
	e := pathsNewPlanEnv(t)
	ctx := context.Background()
	aud := pathsAs("aud")
	if _, err := e.s.ReverifyTrial(pathsAs("mallory"), e.project, "trl_x"); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	if _, err := e.s.ReverifyTrial(aud, e.project, "trl_missing"); pathsCode(err) != CodeNotFound {
		t.Fatalf("missing trial: %v", err)
	}
	put := func(tr domain.LabTrial) {
		if err := e.s.Store.Put(ctx, storage.KTrial, e.project, tr.ID, tr); err != nil {
			t.Fatal(err)
		}
	}
	put(domain.LabTrial{ID: "trl_model", ProjectID: e.project, PlanID: e.plan.ID, Mode: "model"})
	if _, err := e.s.ReverifyTrial(aud, e.project, "trl_model"); pathsCode(err) != CodeUnsupported {
		t.Fatalf("trial without evidence: %v", err)
	}
	put(domain.LabTrial{ID: "trl_gone", ProjectID: e.project, PlanID: e.plan.ID, Mode: "lab", Artifact: "sha256:" + strings.Repeat("0", 64)})
	if _, err := e.s.ReverifyTrial(aud, e.project, "trl_gone"); err == nil {
		t.Fatal("expired evidence must fail")
	}
	notJSON, err := e.s.putArtifact(ctx, e.project, "lab-trial.json", "sanitized", []byte("not json"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	put(domain.LabTrial{ID: "trl_garbled", ProjectID: e.project, PlanID: e.plan.ID, Mode: "lab", Artifact: notJSON.Digest})
	if _, err := e.s.ReverifyTrial(aud, e.project, "trl_garbled"); err == nil {
		t.Fatal("garbled evidence must fail")
	}
}

// The validated-plan manifest (spec section 7) lists the action graph, rollbacks of the
// catalog actions used, the latest finished lab trial's checks as risks, and the missing
// controls; without a lab trial it says the plan is at most MODEL_ONLY.
func TestPathsPlanManifestFromStoredEvidence(t *testing.T) {
	e := pathsNewPlanEnv(t)
	ctx := context.Background()
	aud := pathsAs("aud")
	if _, err := e.s.PlanManifest(pathsAs("mallory"), e.project, e.plan.ID); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	if _, err := e.s.PlanManifest(aud, e.project, "plan_missing"); pathsCode(err) != CodeNotFound {
		t.Fatalf("missing plan: %v", err)
	}
	if _, err := e.s.PlanManifest(aud, e.project, e.plan.ID); err == nil {
		t.Fatal("manifest without plan inputs must fail")
	}
	// The plan's finding and reconciliation pin the versions.
	rec := domain.Reconciliation{ID: "rec_paths", ProjectID: e.project, RuleSetID: "rs_paths", CrosswalkRevision: 2, Cutoff: "2026-12-19T10:00:00Z"}
	fnd := domain.FindingRecord{ID: "fnd_paths_missing", ProjectID: e.project, ReconciliationID: rec.ID, Signature: "sig1", RuleID: "rule-a", RuleVersion: 3}
	if err := e.s.Store.Put(ctx, storage.KReconciliation, e.project, rec.ID, rec); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Store.Put(ctx, storage.KFinding, e.project, fnd.ID, fnd); err != nil {
		t.Fatal(err)
	}
	cat := json.RawMessage(`{"version":4,"actions":[{"kind":"replay_event","adapter":"a@1","rollback":{"kind":"undo"}},{"kind":"other","adapter":"b@1","rollback":null}]}`)
	p := e.withInputs(t, e.plan, planInputs{Catalog: cat, Targets: []map[string]string{{"logical_id": "order_line:1", "rule_id": "rule-a"}},
		Actions: []json.RawMessage{json.RawMessage(`{"kind":"replay_event","adapter":"a@1","logical_id":"order_line:1","idempotency_key":"k1"}`),
			json.RawMessage(`{"kind":"other","adapter":"b@1","logical_id":"order_line:1","depends_on":[0]}`)}})

	m, err := e.s.PlanManifest(aud, e.project, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Versions["catalog_version"] != 4 || m.Versions["ruleset_id"] != "rs_paths" || m.Versions["crosswalk_revision"] != 2 || len(m.FindingSignatures) != 1 {
		t.Fatalf("versions: %+v %v", m.Versions, m.FindingSignatures)
	}
	if len(m.ActionGraph) != 2 || m.ActionGraph[1]["depends_on"].([]int)[0] != 0 || len(m.ActionGraph[0]["depends_on"].([]int)) != 0 {
		t.Fatalf("action graph: %+v", m.ActionGraph)
	}
	var rb []map[string]string
	if err := json.Unmarshal(m.Rollback, &rb); err != nil || len(rb) != 1 || rb[0]["kind"] != "undo" {
		t.Fatalf("rollback: %s %v", m.Rollback, err)
	}
	joined := strings.Join(m.Risks, "\n")
	if !strings.Contains(joined, "at most MODEL_ONLY") || !strings.Contains(joined, "no unaffected control entity") || string(m.EffectDiff) != "[]" {
		t.Fatalf("risks without a lab trial: %v", m.Risks)
	}
	// Lab trials: an unfinished one and a model trial are ignored; the newest finished lab
	// trial supplies checks, effect diff and evidence digest.
	t1, t2 := e.now.Add(time.Minute), e.now.Add(2*time.Minute)
	no := false
	checks, _ := json.Marshal([]map[string]any{{"name": "target_fixed", "passed": true}, {"name": "idempotent", "passed": false, "executed": &no, "detail": "not run"}})
	for _, tr := range []domain.LabTrial{
		{ID: "trl_a", ProjectID: e.project, PlanID: p.ID, Mode: "lab", FinishedAt: &t1, Artifact: "sha256:a", Verdict: "LAB_VERIFIED"},
		{ID: "trl_b", ProjectID: e.project, PlanID: p.ID, Mode: "lab", FinishedAt: &t2, Artifact: "sha256:b", Verdict: "PARTIAL", Checks: checks, EffectDiff: json.RawMessage(`[{"field":"reserved"}]`)},
		{ID: "trl_c", ProjectID: e.project, PlanID: p.ID, Mode: "lab"},
		{ID: "trl_d", ProjectID: e.project, PlanID: p.ID, Mode: "model", FinishedAt: &t2},
	} {
		if err := e.s.Store.Put(ctx, storage.KTrial, e.project, tr.ID, tr); err != nil {
			t.Fatal(err)
		}
	}
	m, err = e.s.PlanManifest(aud, e.project, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Trial["id"] != "trl_b" || m.EvidenceDigests["lab_trial"] != "sha256:b" || !strings.Contains(string(m.EffectDiff), "reserved") {
		t.Fatalf("latest trial: %+v", m.Trial)
	}
	idem, _ := m.Checks["idempotent"].(map[string]any)
	if idem["executed"] != false || idem["passed"] != false {
		t.Fatalf("checks: %+v", m.Checks)
	}
	if !strings.Contains(strings.Join(m.Risks, "\n"), "lab check idempotent did not pass: not run") {
		t.Fatalf("failed checks must be risks: %v", m.Risks)
	}
}

// Verifying the current state needs the plan inputs and a fresh read of each source; without
// ingest permission only snapshots newer than the plan count (SF-FR-32).
func TestPathsVerifyCurrentStatePreconditions(t *testing.T) {
	e := pathsNewPlanEnv(t)
	ctx := context.Background()
	bob := pathsAs("bob")
	if _, err := e.s.VerifyCurrentState(pathsAs("mallory"), e.project, e.plan.ID); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	if _, err := e.s.VerifyCurrentState(pathsAs("aud"), e.project, e.plan.ID); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("auditor: %v", err)
	}
	if _, err := e.s.VerifyCurrentState(bob, e.project, "plan_missing"); pathsCode(err) != CodeNotFound {
		t.Fatalf("missing plan: %v", err)
	}
	if _, err := e.s.VerifyCurrentState(bob, e.project, e.plan.ID); err == nil {
		t.Fatal("verification without plan inputs must fail")
	}
	p := e.withInputs(t, e.plan, planInputs{})
	if _, err := e.s.VerifyCurrentState(bob, e.project, p.ID); pathsCode(err) != CodeNotFound {
		t.Fatalf("finding gone: %v", err)
	}
	fnd := domain.FindingRecord{ID: "fnd_paths_missing", ProjectID: e.project, ReconciliationID: "rec_paths"}
	if err := e.s.Store.Put(ctx, storage.KFinding, e.project, fnd.ID, fnd); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.freshSnapshots(bob, e.project, p); pathsCode(err) != CodeNotFound {
		t.Fatalf("reconciliation gone: %v", err)
	}
	rec := domain.Reconciliation{ID: "rec_paths", ProjectID: e.project, Sources: []string{"erp"}}
	if err := e.s.Store.Put(ctx, storage.KReconciliation, e.project, rec.ID, rec); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.freshSnapshots(bob, e.project, p); pathsCode(err) != CodeInconclusive || !strings.Contains(err.Error(), "no longer registered") {
		t.Fatalf("unregistered source: %v", err)
	}
	src := domain.Source{ID: "src_paths", ProjectID: e.project, Spec: domain.SourceSpec{SourceID: "erp"}, Approved: true}
	if err := e.s.Store.Put(ctx, storage.KSource, e.project, src.ID, src); err != nil {
		t.Fatal(err)
	}
	// The reviewer may not ingest: a snapshot older than the plan is not enough.
	old := domain.IngestBatch{ID: "bat_old", SourceID: src.ID, CreatedAt: e.now.Add(-time.Hour)}
	if err := e.s.Store.Put(ctx, storage.KBatch, e.project, old.ID, old); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.freshSnapshots(bob, e.project, p); pathsCode(err) != CodeInconclusive || !strings.Contains(err.Error(), "no snapshot newer than the plan") {
		t.Fatalf("stale snapshots: %v", err)
	}
	for i, d := range []time.Duration{time.Minute, 2 * time.Minute} {
		b := domain.IngestBatch{ID: []string{"bat_new1", "bat_new2"}[i], SourceID: src.ID, CreatedAt: e.now.Add(d)}
		if err := e.s.Store.Put(ctx, storage.KBatch, e.project, b.ID, b); err != nil {
			t.Fatal(err)
		}
	}
	got, reread, err := e.s.freshSnapshots(bob, e.project, p)
	if err != nil || reread || got["erp"] != "bat_new2" {
		t.Fatalf("newest snapshot after the plan: %v %v %v", got, reread, err)
	}
	f := pathsFaults(e.s)
	f.set("list:"+storage.KBatch, errPathsStore)
	if _, _, err := e.s.freshSnapshots(bob, e.project, p); !errors.Is(err, errPathsStore) {
		t.Fatalf("batch list failure: %v", err)
	}
	// The owner may ingest: re-reading an unreadable source is inconclusive.
	f.set("list:"+storage.KBatch, nil)
	if _, _, err := e.s.freshSnapshots(pathsAs("alice"), e.project, p); pathsCode(err) != CodeInconclusive || !strings.Contains(err.Error(), "cannot re-read") {
		t.Fatalf("re-read failure: %v", err)
	}
}

// The negative control is the smallest rejected plan with unknown idempotency that is not a
// direct mutation, manual correction, authority write or unapproved action; the expected
// value fills a missing qty parameter.
func TestPathsChooseNegativeControl(t *testing.T) {
	act := func(s string) json.RawMessage { return json.RawMessage(s) }
	rejected := []candidate{
		{ID: "none", Reasons: []string{"idempotency unknown"}},
		{ID: "known", Actions: []json.RawMessage{act("{}")}, Reasons: []string{"too many entities"}},
		{ID: "direct", Actions: []json.RawMessage{act("{}")}, Reasons: []string{"idempotency unknown", "direct mutation"}},
		{ID: "authority", Actions: []json.RawMessage{act("{}")}, Reasons: []string{"idempotency unknown", "writes the authoritative source"}},
		{ID: "unapproved", Actions: []json.RawMessage{act("{}")}, Reasons: []string{"idempotency unknown: x", "action not approved"}},
		{ID: "big", Actions: []json.RawMessage{act(`{"kind":"a"}`), act(`{"kind":"b"}`)}, Reasons: []string{"idempotency unknown"}},
		{ID: "small", Actions: []json.RawMessage{act(`{"kind":"redeliver"}`)}, Reasons: []string{"idempotency unknown"}},
	}
	got := chooseNegative(rejected, &struct {
		V any `json:"v"`
	}{V: 10})
	if len(got) != 1 {
		t.Fatalf("negative: %s", got)
	}
	var a map[string]any
	_ = json.Unmarshal(got[0], &a)
	if a["kind"] != "redeliver" || a["params"].(map[string]any)["qty"] != "10" {
		t.Fatalf("negative action: %v", a)
	}
	// An existing qty is kept; without an expected value no qty is invented.
	keep := []candidate{{Actions: []json.RawMessage{act(`{"params":{"qty":"3"}}`)}, Reasons: []string{"idempotency unknown"}}}
	_ = json.Unmarshal(chooseNegative(keep, &struct {
		V any `json:"v"`
	}{V: 10})[0], &a)
	if a["params"].(map[string]any)["qty"] != "3" {
		t.Fatalf("qty overwritten: %v", a)
	}
	_ = json.Unmarshal(chooseNegative(rejected[6:], nil)[0], &a)
	if _, ok := a["params"].(map[string]any)["qty"]; ok {
		t.Fatalf("qty invented: %v", a)
	}
	if chooseNegative(rejected[:5], nil) != nil {
		t.Fatal("no eligible negative control expected")
	}
	if len(nonNilRaw(nil)) != 0 || nonNilRaw(nil) == nil || len(nonNilInts(nil)) != 0 || len(asSlice("x")) != 0 {
		t.Fatal("nil helpers")
	}
}
