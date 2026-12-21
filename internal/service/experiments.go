package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Controlled cause-injection experiments (SF-FR-22, SF-T-21). A reviewer approves one
// experiment — a finding (bound to its signature), a hypothesis kind, a typed lab fault and a
// lab profile — then a developer runs it. The lab provisions the finding's entity (tokenized)
// in its pre-fault state with unaffected controls, delivers the upstream event once with the
// fault injected and once without, and the engine's experiment oracle decides whether the
// same violation was reproduced only under injection. A reproduced experiment raises the
// hypothesis to EXPERIMENT_SUPPORTED for that lab profile and fixture version only.

type ExperimentRequest struct {
	HypothesisKind string `json:"hypothesis_kind"`
	Fault          string `json:"fault,omitempty"`
	Profile        string `json:"profile,omitempty"`
}

type ExperimentApprovalRequest struct {
	HypothesisKind string `json:"hypothesis_kind"`
	Fault          string `json:"fault,omitempty"`
	Profile        string `json:"profile,omitempty"`
	Decision       string `json:"decision"` // approve | reject
	Comment        string `json:"comment"`
}

type experimentJob struct {
	FindingID string `json:"finding_id"`
	ExperimentRequest
}

// resolveExperiment fills profile and fault and checks the finding, hypothesis and fault.
func (s *Service) resolveExperiment(ctx context.Context, project, findingID string, req *ExperimentRequest) (domain.FindingRecord, error) {
	var f domain.FindingRecord
	if err := s.Store.Get(ctx, storage.KFinding, project, findingID, &f); err != nil {
		return f, err
	}
	if f.Category != "CONFIRMED_MISMATCH" && f.Category != "POSSIBLE_MISMATCH" {
		return f, errf(CodeInconclusive, 409, "experiments need a mismatch finding (finding is %s)", f.Category)
	}
	if req.HypothesisKind == "" {
		return f, Invalid("hypothesis_kind required")
	}
	// The hypothesis must be one the investigation raised for this finding.
	var invs []domain.Investigation
	_ = listAll(ctx, s.Store, storage.KInvestigation, project, map[string]any{"finding_id": findingID}, &invs)
	known := false
	if len(invs) > 0 {
		var hs []struct {
			Kind string `json:"kind"`
		}
		_ = json.Unmarshal(invs[len(invs)-1].Hypotheses, &hs)
		for _, h := range hs {
			known = known || h.Kind == req.HypothesisKind
		}
	}
	if !known {
		return f, Invalid("hypothesis %s is not among the finding's investigated hypotheses; investigate the finding first", req.HypothesisKind)
	}
	if s.Lab == nil {
		return f, errf(CodeUnsupported, 400, "no lab runner configured")
	}
	if req.Profile == "" {
		req.Profile = s.Cfg.LabProfile
	}
	info, err := s.Lab.Describe(ctx, req.Profile)
	if err != nil {
		return f, err
	}
	tests := func(id string) bool {
		for _, h := range info.Faults[id].Hypotheses {
			if h == req.HypothesisKind {
				return true
			}
		}
		return false
	}
	if req.Fault == "" {
		ids := make([]string, 0, len(info.Faults))
		for id := range info.Faults {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if tests(id) {
				req.Fault = id
				break
			}
		}
		if req.Fault == "" {
			return f, errf(CodeUnsupported, 400, "lab profile %s has no typed fault that tests hypothesis %s", req.Profile, req.HypothesisKind)
		}
	}
	if _, ok := info.Faults[req.Fault]; !ok {
		return f, errf(CodeUnsupported, 400, "fault %s is not implemented by lab profile %s", req.Fault, req.Profile)
	}
	if !tests(req.Fault) {
		return f, Invalid("fault %s does not test hypothesis %s", req.Fault, req.HypothesisKind)
	}
	return f, nil
}

func experimentInputHash(f domain.FindingRecord, req ExperimentRequest) string {
	return hashJSON([]string{f.ID, f.Signature, req.HypothesisKind, req.Fault, req.Profile})
}

// ApproveExperiment records a reviewer's decision on one cause-injection experiment, bound to
// the finding's signature, the hypothesis, the fault and the lab profile.
func (s *Service) ApproveExperiment(ctx context.Context, project, findingID string, req ExperimentApprovalRequest) (domain.Approval, error) {
	p, err := s.authorize(ctx, project, auth.PlanApprove)
	if err != nil {
		return domain.Approval{}, err
	}
	if req.Decision != "approve" && req.Decision != "reject" {
		return domain.Approval{}, Invalid("decision must be approve or reject")
	}
	er := ExperimentRequest{HypothesisKind: req.HypothesisKind, Fault: req.Fault, Profile: req.Profile}
	f, err := s.resolveExperiment(ctx, project, findingID, &er)
	if err != nil {
		return domain.Approval{}, err
	}
	inputHash := experimentInputHash(f, er)
	id := "apr-" + hashJSON([]string{findingID, p.Subject, "lab_experiment", inputHash})[7:27]
	var existing domain.Approval
	if s.Store.Get(ctx, storage.KApproval, project, id, &existing) == nil && existing.Decision == req.Decision {
		return existing, nil
	}
	a := domain.Approval{ID: id, ProjectID: project, SubjectKind: "experiment", SubjectID: findingID, InputHash: inputHash, Reviewer: p.Subject, Decision: req.Decision,
		Scope: "lab_experiment", Comment: req.Comment, ExpiresAt: s.Now().Add(s.Cfg.ApprovalTTL), CreatedAt: s.Now()}
	if err := s.Store.Put(ctx, storage.KApproval, project, a.ID, a); err != nil {
		return a, err
	}
	s.audit(ctx, project, "experiment.approval", findingID, map[string]any{"decision": req.Decision, "hypothesis_kind": er.HypothesisKind, "fault": er.Fault, "profile": er.Profile, "input_hash": inputHash})
	return a, nil
}

// experimentApproval returns the valid approval of the experiment for requester, if any. The
// reviewer must differ from the requester unless self-approval is allowed (local mode).
func (s *Service) experimentApproval(ctx context.Context, project string, f domain.FindingRecord, req ExperimentRequest, requester string) (domain.Approval, error) {
	var apps []domain.Approval
	_ = listAll(ctx, s.Store, storage.KApproval, project, map[string]any{"subject_id": f.ID}, &apps)
	h := experimentInputHash(f, req)
	selfOK, _, err := s.selfApproval(ctx, project)
	if err != nil {
		return domain.Approval{}, err
	}
	var ok *domain.Approval
	for i := range apps {
		a := &apps[i]
		if a.SubjectKind != "experiment" || a.Scope != "lab_experiment" || a.InputHash != h || s.Now().After(a.ExpiresAt) {
			continue
		}
		if a.Decision == "reject" {
			return domain.Approval{}, &Error{Code: CodeApprovalRequired, Status: 403, Message: "the experiment was rejected by a reviewer"}
		}
		if a.Reviewer == requester && !selfOK {
			continue
		}
		ok = a
	}
	if ok == nil {
		return domain.Approval{}, &Error{Code: CodeApprovalRequired, Status: 403, Message: "a cause-injection experiment requires a valid approval by a reviewer other than the requester (scope lab_experiment) for this finding signature, hypothesis, fault and profile"}
	}
	return *ok, nil
}

// StartExperiment enqueues an approved cause-injection experiment.
func (s *Service) StartExperiment(ctx context.Context, project, findingID string, req ExperimentRequest, idemKey string) (domain.Job, error) {
	p, err := s.authorize(ctx, project, auth.LabRehearse)
	if err != nil {
		return domain.Job{}, err
	}
	f, err := s.resolveExperiment(ctx, project, findingID, &req)
	if err != nil {
		return domain.Job{}, err
	}
	if _, err := s.experimentApproval(ctx, project, f, req, p.Subject); err != nil {
		return domain.Job{}, err
	}
	return s.Jobs.Submit(ctx, project, "experiment", experimentJob{FindingID: findingID, ExperimentRequest: req}, idemKey)
}

func (s *Service) runExperiment(ctx context.Context, job *domain.Job, req experimentJob) (any, error) {
	project := job.ProjectID
	sctx := s.systemCtx(ctx, job)
	er := req.ExperimentRequest
	f, err := s.resolveExperiment(ctx, project, req.FindingID, &er)
	if err != nil {
		return nil, err
	}
	approval, err := s.experimentApproval(ctx, project, f, er, job.CreatedBy)
	if err != nil {
		return nil, err
	}
	c, err := s.loadCase(sctx, project, req.FindingID, "")
	if err != nil {
		return nil, errf(CodeInconclusive, 409, "cannot rebuild the case: %s", AsError(err).Message)
	}
	var fd struct {
		finding
		Expected *struct {
			T string `json:"t"`
			V any    `json:"v"`
		} `json:"expected"`
	}
	_ = json.Unmarshal(c.Finding.Finding, &fd)
	if fd.Signature != "" && fd.Signature != f.Signature {
		return nil, Conflict("the finding changed since the experiment was approved; approve it again")
	}
	if fd.Expected == nil || fd.Expected.V == nil {
		return nil, errf(CodeUnsupported, 400, "the finding has no expected value to deliver in the lab")
	}
	exp := domain.Experiment{ID: domain.NewID("exp"), ProjectID: project, FindingID: f.ID, FindingSignature: f.Signature, HypothesisKind: er.HypothesisKind, Fault: er.Fault,
		Profile: er.Profile, ApprovalID: approval.ID, JobID: job.ID, CreatedBy: job.CreatedBy, StartedAt: s.Now()}
	fail := func(note string, err error) (any, error) {
		exp.Status, exp.Note = "ERROR", note
		now := s.Now()
		exp.FinishedAt = &now
		_ = s.Store.Create(ctx, storage.KExperiment, project, exp.ID, exp)
		return nil, err
	}
	in := planInputs{Rules: c.Doc.engineRules(), Cutoff: c.Rec.Cutoff, Completeness: c.Completeness, Before: c.Views,
		Targets: []map[string]string{{"logical_id": f.LogicalID, "rule_id": f.RuleID}}}
	if in.Controls, in.ControlIDs, err = s.controlViews(sctx, project, exp.ID, c, controlCount); err != nil {
		return fail("controls: "+AsError(err).Message, err)
	}
	lp, err := s.labPayloadFor(sctx, project, exp.ID, c, in)
	if err != nil {
		return fail("lab data refused: "+AsError(err).Message, err)
	}
	target := lp.Targets[0]
	lctx, cancel := context.WithTimeout(ctx, s.Cfg.LabTimeout)
	defer cancel()
	release, err := s.acquireLab(lctx)
	if err != nil {
		return fail("lab error: "+err.Error(), err)
	}
	s.Jobs.Event(ctx, job, "lab", fmt.Sprintf("injecting %s on %s", er.Fault, er.Profile))
	lr, err := s.Lab.Experiment(lctx, LabExperimentRequest{Project: project, Profile: er.Profile, RunID: exp.ID, Entities: lp.Views, Target: target["logical_id"], Fault: er.Fault,
		Params: map[string]string{"expected": fmt.Sprint(fd.Expected.V)}})
	release()
	if err != nil {
		return fail("lab error: "+err.Error(), err)
	}
	ein := map[string]any{"rules": in.Rules, "cutoff": in.Cutoff, "completeness": in.Completeness, "target": target, "hypothesis_kind": er.HypothesisKind, "fault": er.Fault,
		"lab_profile": er.Profile, "fixture_version": lr.Environment.FixtureVersion, "case_state": lp.Views, "injected_pre": lr.InjectedPre, "control_pre": lr.ControlPre,
		"injected_after": lr.InjectedAfter, "control_after": lr.ControlAfter, "fault_acknowledged": lr.FaultAcknowledged, "control_fault_free": lr.ControlFaultFree,
		"outbound": nonNilOut(lr.Outbound)}
	var out struct {
		Reproduced   bool            `json:"reproduced"`
		Checks       json.RawMessage `json:"checks"`
		StateDigests json.RawMessage `json:"state_digests"`
		Note         string          `json:"note"`
	}
	if err := s.Engine.Call(ctx, "experiment", ein, &out); err != nil {
		return nil, err
	}
	evidence, _ := json.Marshal(map[string]any{"schema": "lab-experiment-evidence/v1", "experiment_id": exp.ID, "finding_signature": f.Signature, "experiment_input": ein,
		"reproduced": out.Reproduced, "environment": lr.Environment, "observations": lr.Observations})
	art, err := s.putArtifact(ctx, project, "lab-experiment.json", "sanitized", evidence, s.retention(ctx, project))
	if err != nil {
		return nil, err
	}
	now := s.Now()
	exp.Status, exp.Reproduced, exp.Checks, exp.StateDigests, exp.Note, exp.Artifact, exp.FinishedAt = "COMPLETED", out.Reproduced, out.Checks, out.StateDigests, out.Note, art.Digest, &now
	exp.FixtureVersion = lr.Environment.FixtureVersion
	exp.Environment, _ = json.Marshal(lr.Environment)
	if err := s.Store.Create(ctx, storage.KExperiment, project, exp.ID, exp); err != nil {
		return nil, err
	}
	s.audit(ctx, project, "experiment.run", f.ID, map[string]any{"experiment": exp.ID, "hypothesis_kind": er.HypothesisKind, "fault": er.Fault, "profile": er.Profile, "reproduced": out.Reproduced})
	return map[string]any{"experiment_id": exp.ID, "reproduced": out.Reproduced, "finding_id": f.ID}, nil
}

// ListExperiments returns the finding's cause-injection experiments.
func (s *Service) ListExperiments(ctx context.Context, project, findingID string) ([]domain.Experiment, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return nil, err
	}
	if err := s.Store.Get(ctx, storage.KFinding, project, findingID, &domain.FindingRecord{}); err != nil {
		return nil, err
	}
	out := []domain.Experiment{}
	return out, listAll(ctx, s.Store, storage.KExperiment, project, map[string]any{"finding_id": findingID}, &out)
}
