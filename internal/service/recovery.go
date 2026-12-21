package service

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

const liveWarning = "StateForensics never executes recovery in production. Verdicts describe the lab/model only; re-run verify-current-state and follow your change process before any manual action."

type LabRequest struct {
	Profile  string            `json:"profile"`
	RunID    string            `json:"run_id"`
	Before   []json.RawMessage `json:"before"`
	Actions  []json.RawMessage `json:"actions"`
	Negative []json.RawMessage `json:"negative"`
	Seed     int64             `json:"seed"`
}

type LabOutbound struct {
	Channel string `json:"channel"`
	Target  string `json:"target"`
	Mocked  bool   `json:"mocked"`
}

type LabResult struct {
	Profile          string            `json:"profile"`
	After            []json.RawMessage `json:"after"`
	IdempotentAfter  []json.RawMessage `json:"idempotent_after"`
	FreshAfter       []json.RawMessage `json:"fresh_after"`
	NegativeAfter    []json.RawMessage `json:"negative_after"`
	Ledger           map[string]int    `json:"ledger"`
	Outbound         []LabOutbound     `json:"outbound"`
	Observations     []string          `json:"observations"`
	Effects          []string          `json:"effects"`
	PolicyRejections []string          `json:"policy_rejections"`
}

// planInputs are frozen at plan time and stored in CAS so rehearsal/replay use the same case.
type planInputs struct {
	Rules        map[string]any      `json:"rules"`
	Catalog      json.RawMessage     `json:"catalog"`
	Cutoff       string              `json:"cutoff"`
	Completeness map[string]any      `json:"completeness"`
	Before       []json.RawMessage   `json:"before"`
	Targets      []map[string]string `json:"targets"`
	Actions      []json.RawMessage   `json:"actions"`
	Negative     []json.RawMessage   `json:"negative"`
	Findings     []json.RawMessage   `json:"findings"`
	Hypotheses   json.RawMessage     `json:"hypotheses"`
}

type candidate struct {
	ID       string            `json:"id"`
	Actions  []json.RawMessage `json:"actions"`
	Blocked  bool              `json:"blocked"`
	Reasons  []string          `json:"reasons"`
	Profiles []string          `json:"lab_profiles"`
}

// CreatePlan synthesizes ranked typed-action candidates for confirmed findings and runs the
// reference model. The best a model can yield is MODEL_ONLY (SF-FR-27..30).
func (s *Service) CreatePlan(ctx context.Context, project, findingID string) (domain.RecoveryPlan, error) {
	p, err := s.authorize(ctx, project, auth.PlanCreate)
	if err != nil {
		return domain.RecoveryPlan{}, err
	}
	c, err := s.loadCase(ctx, project, findingID, "")
	if err != nil {
		return domain.RecoveryPlan{}, err
	}
	if c.Finding.Category != "CONFIRMED_MISMATCH" {
		return domain.RecoveryPlan{}, errf(CodeInconclusive, 409, "recovery plans require a CONFIRMED_MISMATCH (finding is %s)", c.Finding.Category)
	}
	if len(c.Doc.Catalog) == 0 {
		return domain.RecoveryPlan{}, errf(CodeUnsupported, 400, "the rule set has no approved recovery action catalog")
	}
	inv, err := s.LatestInvestigation(ctx, project, findingID)
	if err != nil {
		if inv, err = s.Investigate(ctx, project, findingID, InvestigateRequest{}); err != nil {
			return domain.RecoveryPlan{}, err
		}
	}
	pre := hashJSON(c.Views)
	caseDigest := hashJSON([]any{c.Finding.Finding, inv.Graph, pre})
	var res struct {
		Candidates []candidate `json:"candidates"`
		Rejected   []candidate `json:"rejected"`
		Selected   *string     `json:"selected"`
		Digest     string      `json:"digest"`
		Note       string      `json:"note"`
	}
	if err := s.Engine.Call(ctx, "plan", map[string]any{"case_digest": caseDigest, "findings": []json.RawMessage{c.Finding.Finding}, "hypotheses": inv.Hypotheses,
		"catalog": c.Doc.Catalog, "precondition_hash": pre}, &res); err != nil {
		return domain.RecoveryPlan{}, err
	}
	var f finding
	_ = json.Unmarshal(c.Finding.Finding, &f)
	var fexp struct {
		Expected *struct {
			V any `json:"v"`
		} `json:"expected"`
	}
	_ = json.Unmarshal(c.Finding.Finding, &fexp)
	targets := []map[string]string{{"logical_id": f.LogicalID, "rule_id": f.RuleID}}
	in := planInputs{Rules: c.Doc.engineRules(), Catalog: c.Doc.Catalog, Cutoff: c.Rec.Cutoff, Completeness: c.Completeness, Before: c.Views, Targets: targets,
		Findings: []json.RawMessage{c.Finding.Finding}, Hypotheses: inv.Hypotheses}
	plan := domain.RecoveryPlan{ID: domain.NewID("plan"), ProjectID: project, FindingIDs: []string{findingID}, CaseDigest: caseDigest, PreconditionHash: pre,
		State: "PROPOSED", Verdict: domain.VerdictUnknown, ExpiresAt: s.Now().Add(s.Cfg.ApprovalTTL), CreatedBy: p.Subject, CreatedAt: s.Now(), LiveWarning: liveWarning}
	plan.Candidates, _ = json.Marshal(res.Candidates)
	plan.Rejected, _ = json.Marshal(res.Rejected)
	if res.Selected == nil || len(res.Candidates) == 0 {
		plan.Verdict = domain.VerdictPolicyDenied
		plan.State = "NO_SAFE_CANDIDATE"
	} else {
		plan.Selected = *res.Selected
		for _, cand := range res.Candidates {
			if cand.ID == plan.Selected {
				in.Actions = cand.Actions
			}
		}
		// Negative control: an approved-but-unsafe alternative (e.g. naive redelivery) must fail.
		for _, rj := range res.Rejected {
			if len(rj.Actions) == 0 {
				continue
			}
			var a map[string]any
			_ = json.Unmarshal(rj.Actions[0], &a)
			if adapter, _ := a["adapter"].(string); adapter != "" && !containsStr(rj.Reasons, "direct mutation") {
				params, _ := a["params"].(map[string]any)
				if params == nil {
					params = map[string]any{}
				}
				if _, ok := params["qty"]; !ok && fexp.Expected != nil {
					params["qty"] = fmt.Sprint(fexp.Expected.V)
				}
				a["params"] = params
				b, _ := json.Marshal(a)
				in.Negative = []json.RawMessage{b}
				break
			}
		}
		var sim struct {
			Verify struct {
				Verdict string          `json:"verdict"`
				Checks  json.RawMessage `json:"checks"`
				Note    string          `json:"note"`
			} `json:"verify"`
			AfterDigest string          `json:"after_digest"`
			Rejected    json.RawMessage `json:"rejected"`
		}
		simReq := map[string]any{"before": c.Views, "actions": in.Actions, "catalog": c.Doc.Catalog, "rules": in.Rules, "cutoff": in.Cutoff, "completeness": in.Completeness,
			"targets": targets, "precondition_hash": pre}
		if len(in.Negative) > 0 {
			simReq["negative_control"] = in.Negative
		}
		if err := s.Engine.Call(ctx, "simulate", simReq, &sim); err != nil {
			return domain.RecoveryPlan{}, err
		}
		plan.Verdict = sim.Verify.Verdict
		plan.ModelResult, _ = json.Marshal(sim)
		mt := domain.LabTrial{ID: domain.NewID("trl"), ProjectID: project, PlanID: plan.ID, CandidateID: plan.Selected, Profile: "reference-model", Mode: "model", Verdict: sim.Verify.Verdict,
			Checks: sim.Verify.Checks, StartedAt: s.Now(), Note: "reference state model; not a lab run"}
		now := s.Now()
		mt.FinishedAt = &now
		_ = s.Store.Create(ctx, storage.KTrial, project, mt.ID, mt)
	}
	inB, _ := json.Marshal(in)
	art, err := s.putArtifact(ctx, project, "plan-inputs.json", "sanitized", inB, s.retention(ctx, project))
	if err != nil {
		return plan, err
	}
	var mr map[string]any
	_ = json.Unmarshal(plan.ModelResult, &mr)
	if mr == nil {
		mr = map[string]any{}
	}
	mr["inputs_artifact"] = art.Digest
	plan.ModelResult, _ = json.Marshal(mr)
	if err := s.Store.Create(ctx, storage.KPlan, project, plan.ID, plan); err != nil {
		return plan, err
	}
	s.audit(ctx, project, "plan.create", plan.ID, map[string]any{"finding": findingID, "verdict": plan.Verdict, "selected": plan.Selected, "case_digest": caseDigest})
	return plan, nil
}

func containsStr(xs []string, sub string) bool {
	for _, x := range xs {
		if len(x) >= len(sub) && (x == sub || indexOf(x, sub) >= 0) {
			return true
		}
	}
	return false
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func (s *Service) planInputs(ctx context.Context, plan domain.RecoveryPlan) (planInputs, error) {
	var mr struct {
		Inputs string `json:"inputs_artifact"`
	}
	_ = json.Unmarshal(plan.ModelResult, &mr)
	var in planInputs
	b, err := s.CAS.Get(ctx, "sanitized", mr.Inputs)
	if err != nil {
		return in, err
	}
	return in, json.Unmarshal(b, &in)
}

func (s *Service) GetPlan(ctx context.Context, project, id string) (domain.RecoveryPlan, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return domain.RecoveryPlan{}, err
	}
	var p domain.RecoveryPlan
	return p, s.Store.Get(ctx, storage.KPlan, project, id, &p)
}

func (s *Service) ListPlans(ctx context.Context, project string) ([]domain.RecoveryPlan, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return nil, err
	}
	out := []domain.RecoveryPlan{}
	return out, listAll(ctx, s.Store, storage.KPlan, project, nil, &out)
}

type ApprovalRequest struct {
	Decision string `json:"decision"` // approve | reject
	Scope    string `json:"scope"`    // lab_rehearsal | export
	Comment  string `json:"comment"`
}

// ApprovePlan records an external reviewer's decision bound to the plan's input hash. The
// creator cannot approve their own plan (unless local self-approval mode); approvals expire.
func (s *Service) ApprovePlan(ctx context.Context, project, planID string, req ApprovalRequest) (domain.Approval, error) {
	p, err := s.authorize(ctx, project, auth.PlanApprove)
	if err != nil {
		return domain.Approval{}, err
	}
	if req.Decision != "approve" && req.Decision != "reject" {
		return domain.Approval{}, Invalid("decision must be approve or reject")
	}
	if req.Scope == "" {
		req.Scope = "lab_rehearsal"
	}
	if req.Scope != "lab_rehearsal" && req.Scope != "export" {
		return domain.Approval{}, Invalid("scope must be lab_rehearsal or export")
	}
	var plan domain.RecoveryPlan
	if err := s.Store.Get(ctx, storage.KPlan, project, planID, &plan); err != nil {
		return domain.Approval{}, err
	}
	self := plan.CreatedBy == p.Subject
	selfOK, pol, err := s.selfApproval(ctx, project)
	if err != nil {
		return domain.Approval{}, err
	}
	if self && !selfOK {
		return domain.Approval{}, Denied("the plan author cannot approve it; a separate reviewer is required")
	}
	if s.Now().After(plan.ExpiresAt) {
		return domain.Approval{}, Conflict("plan expired; create a new plan")
	}
	inputHash := hashJSON([]any{plan.Candidates, plan.PreconditionHash, plan.Selected})
	id := "apr-" + hashJSON([]string{planID, p.Subject, req.Scope, inputHash})[7:27]
	var existing domain.Approval
	if s.Store.Get(ctx, storage.KApproval, project, id, &existing) == nil && existing.Decision == req.Decision && existing.PolicyHash == pol.Hash {
		return existing, nil // idempotent
	}
	a := domain.Approval{ID: id, ProjectID: project, SubjectKind: "plan", SubjectID: planID, InputHash: inputHash, Reviewer: p.Subject, Decision: req.Decision, Scope: req.Scope,
		Comment: req.Comment, ExpiresAt: s.Now().Add(s.Cfg.ApprovalTTL), CreatedAt: s.Now(), PolicyVersion: pol.Version, PolicyHash: pol.Hash}
	if err := s.Store.Put(ctx, storage.KApproval, project, a.ID, a); err != nil {
		return a, err
	}
	_ = s.Store.Update(ctx, storage.KPlan, project, planID, &plan, func() error {
		if req.Decision == "approve" && req.Scope == "lab_rehearsal" {
			plan.State, plan.ApprovedBy, plan.ApprovalID = "APPROVED_FOR_LAB", p.Subject, a.ID
		} else if req.Decision == "reject" {
			plan.State = "REJECTED"
		}
		return nil
	})
	s.audit(ctx, project, "plan.approval", planID, map[string]any{"decision": req.Decision, "scope": req.Scope, "self_approved": self, "input_hash": inputHash,
		"policy_version": pol.Version, "policy_hash": pol.Hash})
	return a, nil
}

// validApproval reports whether the plan holds an unexpired, non-rejected approval of the
// scope, bound to the plan's input hash and made under the project policy now in force (an
// approval made under an earlier policy is stale; legacy approvals without a policy hash
// count only while the project still runs the default policy). Rejections always block.
func (s *Service) validApproval(ctx context.Context, project string, plan domain.RecoveryPlan, scope string) bool {
	var apps []domain.Approval
	_ = listAll(ctx, s.Store, storage.KApproval, project, map[string]any{"subject_id": plan.ID}, &apps)
	inputHash := hashJSON([]any{plan.Candidates, plan.PreconditionHash, plan.Selected})
	pol, err := s.policy(ctx, project)
	if err != nil {
		return false
	}
	ok := false
	for _, a := range apps {
		if a.Scope != scope || a.InputHash != inputHash || s.Now().After(a.ExpiresAt) {
			continue
		}
		if a.Decision == "reject" {
			return false // a rejection blocks whatever policy it was made under (fail closed)
		}
		if a.PolicyHash != pol.Hash && (a.PolicyHash != "" || pol.Version != 0) {
			continue
		}
		ok = true
	}
	return ok
}

type RehearseRequest struct {
	PlanID  string `json:"plan_id"`
	Profile string `json:"profile,omitempty"`
	Seed    int64  `json:"seed,omitempty"`
}

// StartRehearsal enqueues a lab rehearsal (effectful only inside the isolated lab).
func (s *Service) StartRehearsal(ctx context.Context, project string, req RehearseRequest, idemKey string) (domain.Job, error) {
	if _, err := s.authorize(ctx, project, auth.LabRehearse); err != nil {
		return domain.Job{}, err
	}
	var plan domain.RecoveryPlan
	if err := s.Store.Get(ctx, storage.KPlan, project, req.PlanID, &plan); err != nil {
		return domain.Job{}, err
	}
	if err := s.rehearsable(ctx, project, plan); err != nil {
		return domain.Job{}, err
	}
	if req.Profile == "" {
		req.Profile = s.Cfg.LabProfile
	}
	if s.Lab == nil {
		return domain.Job{}, errf(CodeUnsupported, 400, "no lab runner configured")
	}
	return s.Jobs.Submit(ctx, project, "rehearse", req, idemKey)
}

// rehearsable checks everything a lab rehearsal needs, both when it is queued and again
// when the job runs: a reviewer may reject, or the plan or approval may expire, meanwhile.
func (s *Service) rehearsable(ctx context.Context, project string, plan domain.RecoveryPlan) error {
	if plan.Selected == "" {
		return errf(CodePolicyDenied, 403, "plan has no safe candidate")
	}
	if s.Now().After(plan.ExpiresAt) {
		return Conflict("plan expired; create a new plan")
	}
	switch plan.State {
	case "REJECTED":
		return &Error{Code: CodeApprovalRequired, Status: 403, Message: "the plan was rejected by a reviewer"}
	case "STALE":
		return Conflict("precondition changed since the plan was created; re-plan")
	}
	if !s.validApproval(ctx, project, plan, "lab_rehearsal") {
		return &Error{Code: CodeApprovalRequired, Status: 403, Message: "lab rehearsal requires a valid reviewer approval of this plan"}
	}
	return nil
}

func (s *Service) runRehearsal(ctx context.Context, job *domain.Job, req RehearseRequest) (any, error) {
	project := job.ProjectID
	var plan domain.RecoveryPlan
	if err := s.Store.Get(ctx, storage.KPlan, project, req.PlanID, &plan); err != nil {
		return nil, err
	}
	if err := s.rehearsable(ctx, project, plan); err != nil {
		return nil, err
	}
	in, err := s.planInputs(ctx, plan)
	if err != nil {
		return nil, err
	}
	// Stale-precondition guard: the case must still look like it did at plan time. It fails
	// closed: a case that cannot be rebuilt cannot be confirmed unchanged.
	sctx := s.systemCtx(ctx, job)
	c, err := s.loadCase(sctx, project, plan.FindingIDs[0], "")
	if err != nil {
		return nil, errf(CodeInconclusive, 409, "cannot confirm the plan precondition: %s", AsError(err).Message)
	}
	if hashJSON(c.Views) != plan.PreconditionHash {
		_ = s.Store.Update(ctx, storage.KPlan, project, plan.ID, &plan, func() error { plan.State = "STALE"; return nil })
		return nil, Conflict("precondition changed since the plan was created; re-plan")
	}
	trial := domain.LabTrial{ID: domain.NewID("trl"), ProjectID: project, PlanID: plan.ID, CandidateID: plan.Selected, Profile: req.Profile, Mode: "lab", Seed: req.Seed, JobID: job.ID, StartedAt: s.Now()}
	s.Jobs.Event(ctx, job, "lab", "rehearsing on "+req.Profile)
	lr, err := s.Lab.Rehearse(ctx, LabRequest{Profile: req.Profile, RunID: trial.ID, Before: in.Before, Actions: in.Actions, Negative: in.Negative, Seed: req.Seed})
	if err != nil {
		trial.Verdict, trial.Note = domain.VerdictUnknown, "lab error: "+err.Error()
		now := s.Now()
		trial.FinishedAt = &now
		_ = s.Store.Create(ctx, storage.KTrial, project, trial.ID, trial)
		return nil, err
	}
	vreq := map[string]any{"mode": "lab", "rules": in.Rules, "cutoff": in.Cutoff, "completeness": in.Completeness, "before": in.Before, "after": lr.After,
		"idempotent_after": lr.IdempotentAfter, "fresh_after": lr.FreshAfter, "targets": in.Targets, "ledger": nonNilMap(lr.Ledger), "outbound": nonNilOut(lr.Outbound),
		"lab_profile": lr.Profile, "policy_rejections": nonNilStr(lr.PolicyRejections)}
	if len(lr.NegativeAfter) > 0 {
		vreq["negative_after"] = lr.NegativeAfter
	}
	var v struct {
		Verdict string          `json:"verdict"`
		Checks  json.RawMessage `json:"checks"`
		Note    string          `json:"note"`
	}
	if err := s.Engine.Call(ctx, "verify", vreq, &v); err != nil {
		return nil, err
	}
	now := s.Now()
	trial.Verdict, trial.Checks, trial.FinishedAt, trial.Note = v.Verdict, v.Checks, &now, v.Note
	trial.Observations, _ = json.Marshal(lr.Observations)
	trial.Effects, _ = json.Marshal(map[string]any{"ledger": lr.Ledger, "outbound": lr.Outbound, "effects": lr.Effects})
	if err := s.Store.Create(ctx, storage.KTrial, project, trial.ID, trial); err != nil {
		return nil, err
	}
	// Re-check before recording the verdict on the plan: a rejection or expiry during the
	// lab run keeps the trial on record but must not be overwritten by REHEARSED.
	var cur domain.RecoveryPlan
	if err := s.Store.Get(ctx, storage.KPlan, project, plan.ID, &cur); err != nil {
		return nil, err
	}
	if err := s.rehearsable(ctx, project, cur); err != nil {
		return nil, err
	}
	err = s.Store.Update(ctx, storage.KPlan, project, plan.ID, &plan, func() error {
		if plan.State == "REJECTED" || plan.State == "STALE" {
			return &Error{Code: CodeApprovalRequired, Status: 403, Message: "the plan was rejected or became stale during the rehearsal"}
		}
		plan.Verdict = v.Verdict
		plan.State = "REHEARSED"
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.audit(ctx, project, "plan.rehearse", plan.ID, map[string]any{"trial": trial.ID, "verdict": v.Verdict, "profile": req.Profile})
	return map[string]any{"trial_id": trial.ID, "verdict": v.Verdict, "plan_id": plan.ID}, nil
}

// freshSnapshots makes sure the verification reads the sources' current state. With ingest
// permission it pulls a fresh read-only snapshot of every source of the plan's case;
// otherwise it requires that each source was already snapshotted after the plan was created.
// It returns source → batch used, and whether a re-read happened.
func (s *Service) freshSnapshots(ctx context.Context, project string, plan domain.RecoveryPlan) (map[string]string, bool, error) {
	var f domain.FindingRecord
	if err := s.Store.Get(ctx, storage.KFinding, project, plan.FindingIDs[0], &f); err != nil {
		return nil, false, err
	}
	var rec domain.Reconciliation
	if err := s.Store.Get(ctx, storage.KReconciliation, project, f.ReconciliationID, &rec); err != nil {
		return nil, false, err
	}
	_, ingestErr := s.authorize(ctx, project, auth.SourceIngest)
	out := map[string]string{}
	for _, name := range rec.Sources {
		src, err := s.sourceByName(ctx, project, name)
		if err != nil {
			return nil, false, errf(CodeInconclusive, 409, "source %s of the plan is no longer registered: %s", name, AsError(err).Message)
		}
		if ingestErr == nil {
			r, err := s.ingest(ctx, project, src.ID, 0)
			if err != nil {
				return nil, false, errf(CodeInconclusive, 409, "cannot re-read source %s: %s", name, AsError(err).Message)
			}
			out[name] = r.Batch.ID
			continue
		}
		var bs []domain.IngestBatch
		if err := listAll(ctx, s.Store, storage.KBatch, project, map[string]any{"source_id": src.ID}, &bs); err != nil {
			return nil, false, err
		}
		var latest *domain.IngestBatch
		for i := range bs {
			if bs[i].CreatedAt.After(plan.CreatedAt) && (latest == nil || bs[i].CreatedAt.After(latest.CreatedAt)) {
				latest = &bs[i]
			}
		}
		if latest == nil {
			return nil, false, errf(CodeInconclusive, 409, "source %s has no snapshot newer than the plan; pull fresh snapshots first (requires ingest permission)", name)
		}
		out[name] = latest.ID
	}
	return out, ingestErr == nil, nil
}

func nonNilMap(m map[string]int) map[string]int {
	if m == nil {
		return map[string]int{}
	}
	return m
}
func nonNilOut(o []LabOutbound) []LabOutbound {
	if o == nil {
		return []LabOutbound{}
	}
	return o
}
func nonNilStr(o []string) []string {
	if o == nil {
		return []string{}
	}
	return o
}

func (s *Service) ListTrials(ctx context.Context, project, planID string) ([]domain.LabTrial, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return nil, err
	}
	// A plan id of another project (or none) is not found, never an empty list (SF-T-01).
	var plan domain.RecoveryPlan
	if err := s.Store.Get(ctx, storage.KPlan, project, planID, &plan); err != nil {
		return nil, err
	}
	out := []domain.LabTrial{}
	return out, listAll(ctx, s.Store, storage.KTrial, project, map[string]any{"plan_id": planID}, &out)
}

// VerifyCurrentState re-reads the plan's approved sources (read-only snapshot pull), then
// re-reconciles the plan's targets against that fresh state and reports whether the mismatch
// still exists, was resolved, or cannot be determined (SF-FR-32). A caller without ingest
// permission gets an answer only when every source was snapshotted after the plan.
func (s *Service) VerifyCurrentState(ctx context.Context, project, planID string) (domain.VerificationResult, error) {
	if _, err := s.authorize(ctx, project, auth.VerifyCurrent); err != nil {
		return domain.VerificationResult{}, err
	}
	var plan domain.RecoveryPlan
	if err := s.Store.Get(ctx, storage.KPlan, project, planID, &plan); err != nil {
		return domain.VerificationResult{}, err
	}
	in, err := s.planInputs(ctx, plan)
	if err != nil {
		return domain.VerificationResult{}, err
	}
	batches, reread, err := s.freshSnapshots(ctx, project, plan)
	if err != nil {
		return domain.VerificationResult{}, err
	}
	cutoff := s.Now().Format(time.RFC3339)
	c, err := s.loadCase(ctx, project, plan.FindingIDs[0], cutoff)
	if err != nil {
		return domain.VerificationResult{}, err
	}
	var out struct {
		Findings []finding `json:"findings"`
	}
	// The same inputs as the pipeline: records unknown at the cutoff, unresolved or orphaned
	// make a result SOURCE_GAP or AMBIGUOUS_IDENTITY, never "expected record missing".
	if err := s.Engine.Call(ctx, "reconcile", reconcileRequest(in.Rules, cutoff, c.Views, c.Completeness, c.CaseInputs), &out); err != nil {
		return domain.VerificationResult{}, err
	}
	status := "UNKNOWN"
	details := []map[string]string{}
	for _, t := range in.Targets {
		st := "NOT_EVALUATED"
		for _, f := range out.Findings {
			if f.LogicalID == t["logical_id"] && f.RuleID == t["rule_id"] {
				st = f.Category
			}
		}
		details = append(details, map[string]string{"logical_id": t["logical_id"], "rule_id": t["rule_id"], "category": st})
		switch {
		case st == "MATCHED" && (status == "UNKNOWN" || status == "RESOLVED"):
			status = "RESOLVED"
		case st == "CONFIRMED_MISMATCH":
			status = "STILL_MISMATCHED"
		case status != "STILL_MISMATCHED":
			status = "INCONCLUSIVE"
		}
	}
	d, _ := json.Marshal(details)
	note := "read-only re-read of the plan's approved sources, then re-reconciliation; no source was modified"
	if !reread {
		note = "re-reconciliation against snapshots taken after the plan (caller may not ingest); no source was modified"
	}
	vr := domain.VerificationResult{ID: domain.NewID("ver"), ProjectID: project, PlanID: planID, Status: status, Details: d, SnapshotDigest: hashJSON(c.Views),
		SourceBatches: batches, CreatedAt: s.Now(), Note: note}
	if err := s.Store.Create(ctx, storage.KVerification, project, vr.ID, vr); err != nil {
		return vr, err
	}
	s.audit(ctx, project, "plan.verify_current_state", planID, map[string]string{"status": status})
	return vr, nil
}
