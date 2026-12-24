package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

const liveWarning = "StateForensics never executes recovery in production. Verdicts describe the lab/model only; re-run verify-current-state and follow your change process before any manual action."

// LabRequest is a lab rehearsal in synthetic lab identifiers. RunID is the trial id: the lab
// authenticates every call for (Project, RunID).
type LabRequest struct {
	Project  string            `json:"project"`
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

// LabEnvironment fingerprints the lab a trial or experiment ran in.
type LabEnvironment struct {
	Profile        string `json:"profile"`
	FixtureVersion string `json:"fixture_version"`
	Fingerprint    string `json:"fingerprint"`
	Network        string `json:"network"`
	Auth           string `json:"auth"`
	Host           string `json:"host"`
}

type LabAdapterInfo struct {
	Kind            string `json:"kind"`
	Idempotency     string `json:"idempotency"`
	Description     string `json:"description"`
	NegativeControl bool   `json:"negative_control,omitempty"`
}

type LabFaultInfo struct {
	Description string   `json:"description"`
	Hypotheses  []string `json:"hypotheses"`
}

// LabProfileInfo is a lab profile's handshake description.
type LabProfileInfo struct {
	Profile         string                    `json:"profile"`
	FixtureVersion  string                    `json:"fixture_version"`
	EntityType      string                    `json:"entity_type"`
	AuthoritySource string                    `json:"authority_source"`
	Fingerprint     string                    `json:"fingerprint"`
	Adapters        map[string]LabAdapterInfo `json:"adapters"`
	Faults          map[string]LabFaultInfo   `json:"faults"`
}

// LabResult carries every lab run of a rehearsal: the baseline read back after provisioning,
// main/idempotent/fresh runs, the negative control (with its ledger and refusals), and the
// restart, out-of-order and newer-version runs.
type LabResult struct {
	Profile            string            `json:"profile"`
	Environment        LabEnvironment    `json:"environment"`
	LabBefore          []json.RawMessage `json:"lab_before"`
	After              []json.RawMessage `json:"after"`
	IdempotentAfter    []json.RawMessage `json:"idempotent_after"`
	FreshAfter         []json.RawMessage `json:"fresh_after"`
	NegativeAfter      []json.RawMessage `json:"negative_after"`
	NegativeLedger     map[string]int    `json:"negative_ledger"`
	NegativeRejections []string          `json:"negative_rejections"`
	RestartAfter       []json.RawMessage `json:"restart_after"`
	RestartLedger      map[string]int    `json:"restart_ledger"`
	ReorderAfter       []json.RawMessage `json:"reorder_after"`
	ReorderRejections  []string          `json:"reorder_rejections"`
	ConflictBase       []json.RawMessage `json:"conflict_base"`
	ConflictAfter      []json.RawMessage `json:"conflict_after"`
	ConflictRejections []string          `json:"conflict_rejections"`
	Ledger             map[string]int    `json:"ledger"`
	Outbound           []LabOutbound     `json:"outbound"`
	Observations       []string          `json:"observations"`
	Effects            []string          `json:"effects"`
	PolicyRejections   []string          `json:"policy_rejections"`
	// Conflicts are the main run's refusals (409) of plan actions; Acknowledged counts the
	// plan actions the lab accepted (2xx) in the main run.
	Conflicts    []string `json:"conflicts"`
	Acknowledged int      `json:"acknowledged"`
}

// LabExperimentRequest provisions Entities with Target in its pre-fault state and delivers
// the upstream event with Fault injected and, separately, without it.
type LabExperimentRequest struct {
	Project  string            `json:"project"`
	Profile  string            `json:"profile"`
	RunID    string            `json:"run_id"`
	Entities []json.RawMessage `json:"entities"`
	Target   string            `json:"target"`
	Fault    string            `json:"fault"`
	Params   map[string]string `json:"params"`
}

type LabExperimentResult struct {
	Environment       LabEnvironment    `json:"environment"`
	InjectedPre       []json.RawMessage `json:"injected_pre"`
	ControlPre        []json.RawMessage `json:"control_pre"`
	InjectedAfter     []json.RawMessage `json:"injected_after"`
	ControlAfter      []json.RawMessage `json:"control_after"`
	FaultAcknowledged bool              `json:"fault_acknowledged"`
	ControlFaultFree  bool              `json:"control_fault_free"`
	Outbound          []LabOutbound     `json:"outbound"`
	Observations      []string          `json:"observations"`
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
	// Controls are unaffected MATCHED entities captured with the case (same rule and entity
	// type); a plan must leave them unchanged.
	Controls   []json.RawMessage `json:"controls"`
	ControlIDs []string          `json:"control_ids"`
}

// controlCount is the number of unaffected control entities captured per plan.
const controlCount = 3

type candidate struct {
	ID       string            `json:"id"`
	Actions  []json.RawMessage `json:"actions"`
	Blocked  bool              `json:"blocked"`
	Reasons  []string          `json:"reasons"`
	Profiles []string          `json:"lab_profiles"`
}

// CreatePlan synthesizes ranked typed-action candidates for confirmed findings and runs the
// reference model. The best a model can yield is MODEL_ONLY (SF-FR-27..30). The approved
// catalog is validated first; unaffected control entities are captured with the case.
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
	var cv struct {
		Valid  bool     `json:"valid"`
		Errors []string `json:"errors"`
	}
	if err := s.Engine.Call(ctx, "validate_catalog", map[string]any{"catalog": c.Doc.Catalog}, &cv); err != nil {
		return domain.RecoveryPlan{}, err
	}
	if !cv.Valid {
		return domain.RecoveryPlan{}, Invalid("the rule set's recovery action catalog is invalid: %s", strings.Join(cv.Errors, "; "))
	}
	inv, err := s.LatestInvestigation(ctx, project, findingID)
	if err != nil {
		if inv, err = s.Investigate(ctx, project, findingID, InvestigateRequest{}); err != nil {
			return domain.RecoveryPlan{}, err
		}
	}
	pre := hashJSON(c.Views)
	evidence, err := s.evidencePin(ctx, project, findingID)
	if err != nil {
		return domain.RecoveryPlan{}, err
	}
	caseDigest := hashJSON([]any{c.Finding.Finding, inv.Graph, pre})
	var res struct {
		Candidates      []candidate     `json:"candidates"`
		Rejected        []candidate     `json:"rejected"`
		ManualProposals json.RawMessage `json:"manual_proposals"`
		Selected        *string         `json:"selected"`
		Digest          string          `json:"digest"`
		Note            string          `json:"note"`
		Constraints     json.RawMessage `json:"constraints"`
	}
	if err := s.Engine.Call(ctx, "plan", map[string]any{"case_digest": caseDigest, "findings": []json.RawMessage{c.Finding.Finding}, "hypotheses": inv.Hypotheses,
		"catalog": c.Doc.Catalog, "precondition_hash": pre, "before": c.Views}, &res); err != nil {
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
	plan := domain.RecoveryPlan{ID: domain.NewID("plan"), ProjectID: project, FindingIDs: []string{findingID}, CaseDigest: caseDigest, PreconditionHash: pre, EvidenceHash: evidence,
		State: "PROPOSED", Verdict: domain.VerdictUnknown, ExpiresAt: s.Now().Add(s.Cfg.ApprovalTTL), CreatedBy: p.Subject, CreatedAt: s.Now(), LiveWarning: liveWarning}
	if in.Controls, in.ControlIDs, err = s.controlViews(ctx, project, plan.ID, c, controlCount); err != nil {
		return domain.RecoveryPlan{}, err
	}
	plan.Candidates, _ = json.Marshal(res.Candidates)
	plan.Rejected, _ = json.Marshal(res.Rejected)
	if len(res.ManualProposals) > 0 && string(res.ManualProposals) != "[]" && string(res.ManualProposals) != "null" {
		plan.ManualProposals = res.ManualProposals
	}
	if res.Selected == nil || len(res.Candidates) == 0 {
		plan.Verdict = domain.VerdictPolicyDenied
		plan.State = "NO_SAFE_CANDIDATE"
		if plan.ManualProposals != nil {
			// Only a manual correction proposal remains: a reviewer decides; nothing executes.
			plan.Verdict = domain.VerdictNeedsReview
		}
	} else {
		plan.Selected = *res.Selected
		for _, cand := range res.Candidates {
			if cand.ID == plan.Selected {
				in.Actions = cand.Actions
			}
		}
		in.Negative = chooseNegative(res.Rejected, fexp.Expected)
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
			"targets": targets, "precondition_hash": pre, "controls": nonNilRaw(in.Controls)}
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
	mr["constraints"] = res.Constraints
	mr["synthesis_note"] = res.Note
	plan.ModelResult, _ = json.Marshal(mr)
	if err := s.Store.Create(ctx, storage.KPlan, project, plan.ID, plan); err != nil {
		return plan, err
	}
	s.audit(ctx, project, "plan.create", plan.ID, map[string]any{"finding": findingID, "verdict": plan.Verdict, "selected": plan.Selected, "case_digest": caseDigest, "controls": len(in.ControlIDs)})
	return plan, nil
}

// chooseNegative picks the negative control: a known-unsafe approved alternative the
// synthesis rejected for unknown idempotency (e.g. naive redelivery), never a direct
// mutation, manual correction or authority write, and the smallest such plan.
func chooseNegative(rejected []candidate, expected *struct {
	V any `json:"v"`
}) []json.RawMessage {
	var best *candidate
	for i := range rejected {
		rj := &rejected[i]
		if len(rj.Actions) == 0 || !containsStr(rj.Reasons, "idempotency unknown") {
			continue
		}
		if containsStr(rj.Reasons, "direct mutation") || containsStr(rj.Reasons, "manual_correction") || containsStr(rj.Reasons, "authoritative source") ||
			containsStr(rj.Reasons, "not in the approved catalog") || containsStr(rj.Reasons, "not approved") {
			continue
		}
		if best == nil || len(rj.Actions) < len(best.Actions) {
			best = rj
		}
	}
	if best == nil {
		return nil
	}
	out := []json.RawMessage{}
	for _, raw := range best.Actions {
		var a map[string]any
		_ = json.Unmarshal(raw, &a)
		params, _ := a["params"].(map[string]any)
		if params == nil {
			params = map[string]any{}
		}
		if _, ok := params["qty"]; !ok && expected != nil {
			params["qty"] = fmt.Sprint(expected.V)
		}
		a["params"] = params
		b, _ := json.Marshal(a)
		out = append(out, b)
	}
	return out
}

func nonNilRaw(v []json.RawMessage) []json.RawMessage {
	if v == nil {
		return []json.RawMessage{}
	}
	return v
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

// evidencePin fingerprints the evidence a plan for findingID rests on, as it stands now. It
// rebuilds the case from the current inputs (ledger, snapshot membership, crosswalk, at the
// current time, as verify-current-state does) and keeps only what the evidence says about
// the case entities: identity, parent, and per source presence and field values. Ingest
// metadata (batch ids, read times) is left out, so re-reading an unchanged source keeps the
// pin. It adds the spec hash and revision of every source of the case, the unresolved gaps
// of those sources and the finding's category, revision and superseded flag (a newer
// reconciliation that changed the finding changes the pin).
func (s *Service) evidencePin(ctx context.Context, project, findingID string) (string, error) {
	var f domain.FindingRecord
	if err := s.Store.Get(ctx, storage.KFinding, project, findingID, &f); err != nil {
		return "", err
	}
	c, err := s.loadCase(ctx, project, findingID, s.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return "", err
	}
	type srcState struct {
		Present bool                       `json:"present"`
		Fields  map[string]json.RawMessage `json:"fields"`
	}
	type view struct {
		LogicalID  string              `json:"logical_id"`
		EntityType string              `json:"entity_type"`
		Identity   json.RawMessage     `json:"identity"`
		Parent     json.RawMessage     `json:"parent"`
		Sources    map[string]srcState `json:"sources"`
	}
	views := make([]view, 0, len(c.Views))
	for _, raw := range c.Views {
		var v view
		if err := json.Unmarshal(raw, &v); err != nil {
			return "", err
		}
		views = append(views, v)
	}
	sort.Slice(views, func(i, j int) bool { return views[i].LogicalID < views[j].LogicalID })
	inCase := map[string]bool{}
	specs := map[string]string{}
	for _, name := range c.Rec.Sources {
		inCase[name] = true
		src, err := s.sourceByName(ctx, project, name)
		if err != nil {
			return "", err
		}
		specs[name] = fmt.Sprintf("%s#%d", src.SpecHash, src.SpecRevision)
	}
	gaps := []map[string]string{}
	for _, g := range c.Gaps {
		if inCase[g["source"]] {
			gaps = append(gaps, g)
		}
	}
	sort.Slice(gaps, func(i, j int) bool { return fmt.Sprint(gaps[i]) < fmt.Sprint(gaps[j]) })
	return hashJSON(map[string]any{"views": views, "sources": specs, "gaps": gaps,
		"finding": map[string]any{"category": f.Category, "revision": f.Revision, "superseded": f.Superseded}}), nil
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
	if plan.State == PlanCancelled {
		return domain.Approval{}, Conflict("the plan was cancelled; create a new plan")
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
	case PlanCancelled:
		return Conflict("the plan was cancelled; create a new plan")
	}
	if !s.validApproval(ctx, project, plan, "lab_rehearsal") {
		return &Error{Code: CodeApprovalRequired, Status: 403, Message: "lab rehearsal requires a valid reviewer approval of this plan"}
	}
	return nil
}

// acquireLab takes one of the MaxLabs concurrent lab slots (§8.5: 2 labs).
func (s *Service) acquireLab(ctx context.Context) (func(), error) {
	select {
	case s.labSlots <- struct{}{}:
		return func() { <-s.labSlots }, nil
	case <-ctx.Done():
		return nil, errf(CodeInconclusive, 409, "no lab slot became free: %v", ctx.Err())
	}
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
	stale := func(why string) (any, error) {
		_ = s.Store.Update(ctx, storage.KPlan, project, plan.ID, &plan, func() error { plan.State = "STALE"; return nil })
		s.audit(ctx, project, "plan.stale", plan.ID, map[string]any{"reason": why})
		return nil, Conflict("precondition changed since the plan was created (%s); re-plan", why)
	}
	if hashJSON(c.Views) != plan.PreconditionHash {
		return stale("the case as its reconciliation saw it changed")
	}
	// The current evidence must still be what the plan was made on: a newer snapshot or
	// event, a crosswalk review, a source spec revision, a new gap or a newer reconciliation
	// that changed the finding all make the plan STALE (docs/guides/recovery-lab.md).
	if plan.EvidenceHash == "" {
		return stale("the plan predates evidence pinning")
	}
	nowPin, err := s.evidencePin(sctx, project, plan.FindingIDs[0])
	if err != nil {
		return nil, errf(CodeInconclusive, 409, "cannot confirm the plan precondition against the current evidence: %s", AsError(err).Message)
	}
	if nowPin != plan.EvidenceHash {
		return stale("the current evidence differs from the evidence at plan time")
	}
	trial := domain.LabTrial{ID: domain.NewID("trl"), ProjectID: project, PlanID: plan.ID, CandidateID: plan.Selected, Profile: req.Profile, Mode: "lab", Seed: req.Seed, JobID: job.ID, StartedAt: s.Now()}
	fail := func(note string, err error) (any, error) {
		trial.Verdict, trial.Note = domain.VerdictUnknown, note
		now := s.Now()
		trial.FinishedAt = &now
		_ = s.Store.Create(ctx, storage.KTrial, project, trial.ID, trial)
		return nil, err
	}
	// The lab gets synthetic tokenized state only (fail closed on any leak or outcome change).
	lp, err := s.labPayloadFor(ctx, project, plan.ID, c, in)
	if err != nil {
		return fail("lab data refused: "+AsError(err).Message, err)
	}
	trial.LabTargets = map[string]string{}
	for _, t := range lp.Targets {
		trial.LabTargets[t["logical_id"]] = lp.Real[t["logical_id"]]
	}
	lctx, cancel := context.WithTimeout(ctx, s.Cfg.LabTimeout)
	defer cancel()
	release, err := s.acquireLab(lctx)
	if err != nil {
		return fail("lab error: "+err.Error(), err)
	}
	s.Jobs.Event(ctx, job, "lab", "rehearsing on "+req.Profile)
	lr, err := s.Lab.Rehearse(lctx, LabRequest{Project: project, Profile: req.Profile, RunID: trial.ID, Before: lp.Views, Actions: lp.Actions, Negative: lp.Negative, Seed: req.Seed})
	release()
	if err != nil {
		return fail("lab error: "+err.Error(), err)
	}
	vreq := map[string]any{"mode": "lab", "rules": in.Rules, "cutoff": in.Cutoff, "completeness": in.Completeness, "before": lp.Views, "lab_before": lr.LabBefore, "after": lr.After,
		"idempotent_after": lr.IdempotentAfter, "fresh_after": lr.FreshAfter, "targets": lp.Targets, "controls": nonNilStr(lp.Controls), "ledger": nonNilMap(lr.Ledger),
		"outbound": nonNilOut(lr.Outbound), "lab_profile": lr.Profile, "policy_rejections": nonNilStr(lr.PolicyRejections),
		"negative_rejections": nonNilStr(lr.NegativeRejections), "reorder_rejections": nonNilStr(lr.ReorderRejections), "conflict_rejections": nonNilStr(lr.ConflictRejections),
		// The acknowledgement ledger: the planned count comes from the plan, never from the lab.
		"main_rejections": nonNilStr(lr.Conflicts), "actions_planned": len(lp.Actions), "actions_acknowledged": lr.Acknowledged}
	for k, v := range map[string][]json.RawMessage{"negative_after": lr.NegativeAfter, "restart_after": lr.RestartAfter, "reorder_after": lr.ReorderAfter, "conflict_base": lr.ConflictBase, "conflict_after": lr.ConflictAfter} {
		if v != nil {
			vreq[k] = v
		}
	}
	if lr.NegativeAfter != nil {
		vreq["negative_ledger"] = nonNilMap(lr.NegativeLedger)
	}
	if lr.RestartAfter != nil {
		vreq["restart_ledger"] = nonNilMap(lr.RestartLedger)
	}
	if lr.LabBefore == nil {
		delete(vreq, "lab_before")
	}
	var v struct {
		Verdict      string          `json:"verdict"`
		Checks       json.RawMessage `json:"checks"`
		Note         string          `json:"note"`
		EffectDiff   json.RawMessage `json:"effect_diff"`
		StateDigests json.RawMessage `json:"state_digests"`
	}
	if err := s.Engine.Call(ctx, "verify", vreq, &v); err != nil {
		return nil, err
	}
	now := s.Now()
	trial.Verdict, trial.Checks, trial.FinishedAt, trial.Note = v.Verdict, v.Checks, &now, v.Note
	trial.EffectDiff, trial.StateDigests = v.EffectDiff, v.StateDigests
	trial.Environment, _ = json.Marshal(lr.Environment)
	trial.Observations, _ = json.Marshal(lr.Observations)
	trial.Effects, _ = json.Marshal(map[string]any{"ledger": lr.Ledger, "outbound": lr.Outbound, "effects": lr.Effects, "conflicts": lr.Conflicts})
	// The trial evidence (oracle input with every lab state, environment) is stored in CAS
	// as sanitized: it holds only synthetic lab state.
	evidence, _ := json.Marshal(map[string]any{"schema": "lab-trial-evidence/v1", "trial_id": trial.ID, "plan_id": plan.ID, "verify_input": vreq, "verdict": v.Verdict,
		"environment": lr.Environment, "observations": lr.Observations})
	art, err := s.putArtifact(ctx, project, "lab-trial.json", "sanitized", evidence, s.retention(ctx, project))
	if err != nil {
		return nil, err
	}
	trial.Artifact = art.Digest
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
		if plan.State == PlanCancelled {
			return Conflict("the plan was cancelled during the rehearsal")
		}
		plan.Verdict = v.Verdict
		plan.State = "REHEARSED"
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.audit(ctx, project, "plan.rehearse", plan.ID, map[string]any{"trial": trial.ID, "verdict": v.Verdict, "profile": req.Profile, "fingerprint": lr.Environment.Fingerprint})
	return map[string]any{"trial_id": trial.ID, "verdict": v.Verdict, "plan_id": plan.ID}, nil
}

// ReverifyTrial re-derives a lab trial's verdict offline from its stored evidence artifact
// (no lab call), so a reviewer or a bundle can check the verdict follows from the evidence.
func (s *Service) ReverifyTrial(ctx context.Context, project, trialID string) (map[string]any, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return nil, err
	}
	var t domain.LabTrial
	if err := s.Store.Get(ctx, storage.KTrial, project, trialID, &t); err != nil {
		return nil, err
	}
	if t.Artifact == "" {
		return nil, errf(CodeUnsupported, 400, "trial %s has no stored lab evidence", trialID)
	}
	b, err := s.CAS.Get(ctx, "sanitized", t.Artifact)
	if err != nil {
		return nil, err
	}
	var ev struct {
		VerifyInput json.RawMessage `json:"verify_input"`
	}
	if err := json.Unmarshal(b, &ev); err != nil {
		return nil, err
	}
	var v struct {
		Verdict string `json:"verdict"`
	}
	if err := s.Engine.Call(ctx, "verify", ev.VerifyInput, &v); err != nil {
		return nil, err
	}
	return map[string]any{"trial_id": t.ID, "verdict": t.Verdict, "reproduced_verdict": v.Verdict, "verdict_reproduced": v.Verdict == t.Verdict, "artifact": t.Artifact}, nil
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

// Post-human validation statuses (spec §7). The former vocabulary maps as follows:
// RESOLVED → VERIFIED_CURRENT_STATE (PARTIAL with reason UNAFFECTED_REGRESSION when another
// invariant of the case regressed); STILL_MISMATCHED → UNKNOWN, or PARTIAL when some targets
// pass, with reason STILL_MISMATCHED; INCONCLUSIVE → UNKNOWN (or PARTIAL) with reason
// INCONCLUSIVE; UNKNOWN → UNKNOWN with reason NOT_EVALUATED.
const (
	StatusVerifiedCurrent = "VERIFIED_CURRENT_STATE"
	StatusPartial         = "PARTIAL"
	StatusUnknown         = "UNKNOWN"
)

type verifyFinding struct {
	LogicalID string          `json:"logical_id"`
	RuleID    string          `json:"rule_id"`
	Category  string          `json:"category"`
	Expected  json.RawMessage `json:"expected"`
	Actual    json.RawMessage `json:"actual"`
}

func findingIndex(fs []verifyFinding) map[string]verifyFinding {
	m := map[string]verifyFinding{}
	for _, f := range fs {
		m[f.LogicalID+"|"+f.RuleID] = f
	}
	return m
}

// viewFields returns source → field → value of one entity in views.
func viewFields(views []json.RawMessage, lid string) map[string]map[string]json.RawMessage {
	for _, raw := range views {
		var v struct {
			LogicalID string `json:"logical_id"`
			Sources   map[string]struct {
				Present bool                       `json:"present"`
				Fields  map[string]json.RawMessage `json:"fields"`
			} `json:"sources"`
		}
		if json.Unmarshal(raw, &v) != nil || v.LogicalID != lid {
			continue
		}
		out := map[string]map[string]json.RawMessage{}
		for src, st := range v.Sources {
			if st.Present {
				out[src] = st.Fields
			}
		}
		return out
	}
	return nil
}

// VerifyCurrentState re-reads the plan's approved sources (read-only snapshot pull), then
// re-reconciles the plan's targets and every other invariant of the case entities against
// that fresh state (SF-FR-32). It reports VERIFIED_CURRENT_STATE / PARTIAL / UNKNOWN with a
// reason, records each target's field values at plan time and now, and never infers who
// changed a source or how. A caller without ingest permission gets an answer only when every
// source was snapshotted after the plan.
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
	var now, then struct {
		Findings []verifyFinding `json:"findings"`
	}
	// The same inputs as the pipeline: records unknown at the cutoff, unresolved or orphaned
	// make a result SOURCE_GAP or AMBIGUOUS_IDENTITY, never "expected record missing".
	if err := s.Engine.Call(ctx, "reconcile", reconcileRequest(in.Rules, cutoff, c.Views, c.Completeness, c.CaseInputs), &now); err != nil {
		return domain.VerificationResult{}, err
	}
	if err := s.Engine.Call(ctx, "reconcile", reconcileRequest(in.Rules, in.Cutoff, in.Before, in.Completeness, nil), &then); err != nil {
		return domain.VerificationResult{}, err
	}
	cur, old := findingIndex(now.Findings), findingIndex(then.Findings)
	details := []map[string]string{}
	changes := []map[string]any{}
	passed, still, other := 0, 0, 0
	isTarget := map[string]bool{}
	for _, t := range in.Targets {
		key := t["logical_id"] + "|" + t["rule_id"]
		isTarget[key] = true
		st := "NOT_EVALUATED"
		f, ok := cur[key]
		if ok {
			st = f.Category
		}
		details = append(details, map[string]string{"logical_id": t["logical_id"], "rule_id": t["rule_id"], "category": st})
		switch st {
		case "MATCHED":
			passed++
		case "CONFIRMED_MISMATCH":
			still++
		default:
			other++
		}
		ch := map[string]any{"logical_id": t["logical_id"], "rule_id": t["rule_id"],
			"before": map[string]any{"category": old[key].Category, "expected": old[key].Expected, "actual": old[key].Actual},
			"after":  map[string]any{"category": st, "expected": f.Expected, "actual": f.Actual}}
		// Field-level before (plan-time snapshot) and after (fresh read) of the target entity.
		fb, fa := viewFields(in.Before, t["logical_id"]), viewFields(c.Views, t["logical_id"])
		fields := []map[string]any{}
		srcs := map[string]bool{}
		for k := range fb {
			srcs[k] = true
		}
		for k := range fa {
			srcs[k] = true
		}
		for src := range srcs {
			names := map[string]bool{}
			for k := range fb[src] {
				names[k] = true
			}
			for k := range fa[src] {
				names[k] = true
			}
			for name := range names {
				if string(fb[src][name]) != string(fa[src][name]) {
					fields = append(fields, map[string]any{"source": src, "field": name, "before": fb[src][name], "after": fa[src][name]})
				}
			}
		}
		sort.Slice(fields, func(i, j int) bool {
			return fmt.Sprint(fields[i]["source"], fields[i]["field"]) < fmt.Sprint(fields[j]["source"], fields[j]["field"])
		})
		ch["field_changes"] = fields
		changes = append(changes, ch)
	}
	// Unaffected invariants: every other rule/entity of the case that passed at plan time.
	unaffected := []map[string]string{}
	regressed := 0
	keys := make([]string, 0, len(old))
	for k := range old {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if isTarget[k] || old[k].Category != "MATCHED" {
			continue
		}
		after := "NOT_EVALUATED"
		if f, ok := cur[k]; ok {
			after = f.Category
		}
		if after != "MATCHED" {
			regressed++
		}
		unaffected = append(unaffected, map[string]string{"logical_id": old[k].LogicalID, "rule_id": old[k].RuleID, "before": "MATCHED", "after": after})
	}
	// The unaffected control entities captured with the plan are re-checked too.
	if len(in.ControlIDs) > 0 {
		thenCtl, err := s.outcomes(ctx, in, in.Controls)
		if err != nil {
			return domain.VerificationResult{}, err
		}
		nowCtl, err := s.entityOutcomes(ctx, project, c, cutoff, in.ControlIDs)
		if err != nil {
			return domain.VerificationResult{}, err
		}
		ckeys := make([]string, 0, len(thenCtl))
		for k := range thenCtl {
			ckeys = append(ckeys, k)
		}
		sort.Strings(ckeys)
		for _, k := range ckeys {
			if cat, _, _ := strings.Cut(thenCtl[k], "|"); cat != "MATCHED" {
				continue
			}
			after, ok := nowCtl[k]
			if !ok {
				after = "NOT_EVALUATED"
			}
			if after != "MATCHED" {
				regressed++
			}
			lid, rule, _ := strings.Cut(k, outcomeSep)
			unaffected = append(unaffected, map[string]string{"logical_id": lid, "rule_id": rule, "before": "MATCHED", "after": after, "control": "true"})
		}
	}
	status, reason := StatusUnknown, ""
	switch {
	case len(in.Targets) == 0:
		reason = "NOT_EVALUATED"
	case passed == len(in.Targets) && regressed == 0:
		status = StatusVerifiedCurrent
	case passed == len(in.Targets):
		status, reason = StatusPartial, "UNAFFECTED_REGRESSION"
	case passed > 0 && still > 0:
		status, reason = StatusPartial, "STILL_MISMATCHED"
	case passed > 0:
		status, reason = StatusPartial, "INCONCLUSIVE"
	case still > 0:
		reason = "STILL_MISMATCHED"
	case other > 0:
		reason = "INCONCLUSIVE"
	default:
		reason = "NOT_EVALUATED"
	}
	d, _ := json.Marshal(details)
	chB, _ := json.Marshal(changes)
	unB, _ := json.Marshal(unaffected)
	note := "read-only re-read of the plan's approved sources, then re-reconciliation; no source was modified; no inference is made about who changed a source or how"
	if !reread {
		note = "re-reconciliation against snapshots taken after the plan (caller may not ingest); no source was modified; no inference is made about who changed a source or how"
	}
	vr := domain.VerificationResult{ID: domain.NewID("ver"), ProjectID: project, PlanID: planID, Status: status, Reason: reason, Details: d, Changes: chB, Unaffected: unB,
		SnapshotDigest: hashJSON(c.Views), SourceBatches: batches, CreatedAt: s.Now(), Note: note}
	if err := s.Store.Create(ctx, storage.KVerification, project, vr.ID, vr); err != nil {
		return vr, err
	}
	s.audit(ctx, project, "plan.verify_current_state", planID, map[string]string{"status": status, "reason": reason})
	return vr, nil
}

// PlanManifest returns the ValidatedPlan manifest (spec §7) of a plan: versions, candidate
// and rejected alternatives, the action graph, the latest lab trial's effect diff, checks,
// environment and evidence digests, risks and limits, and the read-only validation recipe.
func (s *Service) PlanManifest(ctx context.Context, project, planID string) (domain.ValidatedPlan, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return domain.ValidatedPlan{}, err
	}
	var plan domain.RecoveryPlan
	if err := s.Store.Get(ctx, storage.KPlan, project, planID, &plan); err != nil {
		return domain.ValidatedPlan{}, err
	}
	in, err := s.planInputs(ctx, plan)
	if err != nil {
		return domain.ValidatedPlan{}, err
	}
	m := domain.ValidatedPlan{Schema: "validated-plan/v1", PlanID: plan.ID, ProjectID: project, FindingIDs: plan.FindingIDs, CaseDigest: plan.CaseDigest,
		PreconditionHash: plan.PreconditionHash, Verdict: plan.Verdict, State: plan.State, Candidates: plan.Candidates, Rejected: plan.Rejected,
		ManualProposals: plan.ManualProposals, Selected: plan.Selected, LiveWarning: plan.LiveWarning, GeneratedAt: s.Now(),
		EvidenceDigests: map[string]string{}, Checks: map[string]any{}, ActionGraph: []map[string]any{}, Risks: []string{}}
	versions := map[string]any{}
	for _, fid := range plan.FindingIDs {
		var f domain.FindingRecord
		if err := s.Store.Get(ctx, storage.KFinding, project, fid, &f); err == nil {
			m.FindingSignatures = append(m.FindingSignatures, f.Signature)
			versions["invariants"] = append(asSlice(versions["invariants"]), map[string]any{"id": f.RuleID, "version": f.RuleVersion})
			var rec domain.Reconciliation
			if err := s.Store.Get(ctx, storage.KReconciliation, project, f.ReconciliationID, &rec); err == nil {
				versions["ruleset_id"], versions["crosswalk_revision"], versions["reconciliation_id"], versions["cutoff"] = rec.RuleSetID, rec.CrosswalkRevision, rec.ID, rec.Cutoff
			}
		}
	}
	var cat struct {
		Version int `json:"version"`
		Actions []struct {
			Kind     string          `json:"kind"`
			Adapter  string          `json:"adapter"`
			Rollback json.RawMessage `json:"rollback"`
		} `json:"actions"`
		Constraints json.RawMessage `json:"constraints"`
	}
	_ = json.Unmarshal(in.Catalog, &cat)
	versions["catalog_version"] = cat.Version
	m.Versions = versions
	var mr struct {
		Inputs      string          `json:"inputs_artifact"`
		Constraints json.RawMessage `json:"constraints"`
	}
	_ = json.Unmarshal(plan.ModelResult, &mr)
	m.Limits = mr.Constraints
	m.EvidenceDigests["plan_inputs"] = mr.Inputs
	m.EvidenceDigests["before_state"] = hashJSON(in.Before)
	var actions []struct {
		Kind           string `json:"kind"`
		Adapter        string `json:"adapter"`
		LogicalID      string `json:"logical_id"`
		IdempotencyKey string `json:"idempotency_key"`
		DependsOn      []int  `json:"depends_on"`
	}
	for _, raw := range in.Actions {
		var a struct {
			Kind           string `json:"kind"`
			Adapter        string `json:"adapter"`
			LogicalID      string `json:"logical_id"`
			IdempotencyKey string `json:"idempotency_key"`
			DependsOn      []int  `json:"depends_on"`
		}
		_ = json.Unmarshal(raw, &a)
		actions = append(actions, a)
	}
	rollback := []json.RawMessage{}
	for i, a := range actions {
		m.ActionGraph = append(m.ActionGraph, map[string]any{"index": i, "kind": a.Kind, "adapter": a.Adapter, "logical_id": a.LogicalID, "idempotency_key": a.IdempotencyKey, "depends_on": nonNilInts(a.DependsOn)})
		for _, d := range cat.Actions {
			if d.Adapter == a.Adapter && len(d.Rollback) > 0 && string(d.Rollback) != "null" {
				rollback = append(rollback, d.Rollback)
			}
		}
	}
	m.Rollback, _ = json.Marshal(rollback)
	var trials []domain.LabTrial
	_ = listAll(ctx, s.Store, storage.KTrial, project, map[string]any{"plan_id": plan.ID}, &trials)
	var latest *domain.LabTrial
	for i := range trials {
		t := &trials[i]
		if t.Mode != "lab" || t.FinishedAt == nil {
			continue
		}
		if latest == nil || t.FinishedAt.After(*latest.FinishedAt) {
			latest = t
		}
	}
	m.EffectDiff = json.RawMessage(`[]`)
	if latest != nil {
		m.Trial = map[string]any{"id": latest.ID, "profile": latest.Profile, "verdict": latest.Verdict, "environment": latest.Environment, "observations": latest.Observations,
			"state_digests": latest.StateDigests, "artifact": latest.Artifact, "lab_targets": latest.LabTargets, "finished_at": latest.FinishedAt}
		if len(latest.EffectDiff) > 0 {
			m.EffectDiff = latest.EffectDiff
		}
		m.EvidenceDigests["lab_trial"] = latest.Artifact
		var checks []struct {
			Name     string `json:"name"`
			Passed   bool   `json:"passed"`
			Executed *bool  `json:"executed"`
			Detail   string `json:"detail"`
		}
		_ = json.Unmarshal(latest.Checks, &checks)
		for _, c := range checks {
			executed := c.Executed == nil || *c.Executed
			m.Checks[c.Name] = map[string]any{"passed": c.Passed, "executed": executed, "detail": c.Detail}
			if !c.Passed {
				m.Risks = append(m.Risks, fmt.Sprintf("lab check %s did not pass: %s", c.Name, c.Detail))
			}
		}
	} else {
		m.Risks = append(m.Risks, "no lab trial: the plan is at most MODEL_ONLY")
	}
	if len(in.ControlIDs) == 0 {
		m.Risks = append(m.Risks, "no unaffected control entity could be captured for this case")
	}
	m.Risks = append(m.Risks, "the live state may have changed since the plan was made; verification only covers the lab profile and its fixture version")
	m.ValidationRecipe = map[string]any{
		"command": "stateforensics verify-current-state " + plan.ID,
		"api":     "POST /v1/projects/" + project + "/recovery-plans/" + plan.ID + "/verify-current-state",
		"steps": []string{
			"apply the change yourself through your authorized application (StateForensics never executes it)",
			"pull fresh read-only snapshots of every source of the case",
			"run verify-current-state: VERIFIED_CURRENT_STATE requires every target invariant to pass and no other invariant of the case to regress",
		},
		"expected_targets": in.Targets,
	}
	m.Claims = []string{"not a globally minimal correction (ranked by risk heuristics)", "no source state was changed by StateForensics", "a lab verdict holds for the named lab profile and fixture version only"}
	return m, nil
}

func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return []any{}
}

func nonNilInts(v []int) []int {
	if v == nil {
		return []int{}
	}
	return v
}
