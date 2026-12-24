package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// caseContext is the focused evidence for one finding: mapped events, views, parents, gaps.
type caseContext struct {
	Finding      domain.FindingRecord
	Rec          domain.Reconciliation
	Doc          RuleDoc
	Events       []json.RawMessage
	Views        []json.RawMessage
	Parents      map[string]string
	Gaps         []map[string]string
	Incomplete   []string
	Completeness map[string]any
	Siblings     []json.RawMessage
	// CaseInputs are the pipeline's inputs to reconcile besides the views (unknown_at_cutoff,
	// unresolved, orphaned). A later reconcile of Views must pass them (caseInputs) to reach
	// the pipeline's category.
	CaseInputs map[string]json.RawMessage
	// Identity is the pipeline's identity provenance of Events (match method, crosswalk entry
	// validity), resolved with CrosswalkRevision (0 = no crosswalk).
	Identity          []json.RawMessage
	CrosswalkRevision int
	// FocusTruncated: the focused evidence hit the pipeline's bound (the graph is partial).
	FocusTruncated bool
	Cutoff         string
}

// graphInput is the engine's evidence-graph request for the case. Optional inputs are only
// set when present, so the request stays valid for older engines and replayed bundles.
func (c *caseContext) graphInput() map[string]any {
	in := map[string]any{"events": c.Events, "findings": []json.RawMessage{c.Finding.Finding}, "gaps": c.Gaps, "parents": c.Parents, "focus": []string{c.Finding.LogicalID},
		"input_truncated": c.FocusTruncated}
	if len(c.Completeness) > 0 {
		in["completeness"] = c.Completeness
	}
	if c.Cutoff != "" {
		in["cutoff"] = c.Cutoff
	}
	if len(c.Identity) > 0 {
		in["identity"] = c.Identity
	}
	if c.CrosswalkRevision > 0 {
		in["crosswalk_revision"] = c.CrosswalkRevision
	}
	return in
}

// reconcileRequest is the engine's reconcile request for views at a cutoff, with the case
// inputs besides the views (absent keys keep the engine defaults).
func reconcileRequest(rules any, cutoff string, views []json.RawMessage, completeness any, inputs map[string]json.RawMessage) map[string]any {
	req := map[string]any{"rules": rules, "cutoff": cutoff, "entities": views, "completeness": completeness, "include_matched": true}
	for _, k := range []string{"unknown_at_cutoff", "unresolved", "orphaned"} {
		if v := inputs[k]; len(v) > 0 && string(v) != "null" {
			req[k] = v
		}
	}
	return req
}

// loadCase rebuilds the focused case of a finding. Without an explicit cutoff it is the
// case as the finding's reconciliation saw it: the same rule set, the ledger up to the
// run's high-water sequence (digest-checked), the run's crosswalk revision, completeness
// and snapshot-absent keys (SF-FR-23, SF-NFR-05). Later ingests, crosswalk reviews or
// source state never change an old case silently; when those frozen inputs can no longer
// be reproduced (retention purged events, expired artifact) the case is INCONCLUSIVE.
// With an explicit cutoff (verify-current-state) it uses the current inputs.
func (s *Service) loadCase(ctx context.Context, project, findingID string, cutoff string) (*caseContext, error) {
	var f domain.FindingRecord
	if err := s.Store.Get(ctx, storage.KFinding, project, findingID, &f); err != nil {
		return nil, err
	}
	var rec domain.Reconciliation
	if err := s.Store.Get(ctx, storage.KReconciliation, project, f.ReconciliationID, &rec); err != nil {
		return nil, err
	}
	var rs domain.RuleSet
	if err := s.Store.Get(ctx, storage.KRuleSet, project, rec.RuleSetID, &rs); err != nil {
		return nil, err
	}
	doc, err := ruleDoc(rs)
	if err != nil {
		return nil, err
	}
	dir, err := s.tempDir()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	evPath := filepath.Join(dir, "events.jsonl")
	in, err := s.caseInputs(ctx, project, rec, cutoff, evPath)
	if err != nil {
		return nil, err
	}
	var matching any
	if len(doc.Matching) > 0 {
		matching = doc.Matching
	}
	var out struct {
		Views          []json.RawMessage          `json:"views"`
		Events         []json.RawMessage          `json:"events"`
		Parents        map[string]string          `json:"parents"`
		CaseInputs     map[string]json.RawMessage `json:"case_inputs"`
		Identity       []json.RawMessage          `json:"identity"`
		FocusTruncated bool                       `json:"focus_truncated"`
		Reconcile      struct {
			Summary struct {
				Incomplete []string `json:"incomplete_sources"`
			} `json:"summary"`
		} `json:"reconcile"`
	}
	err = s.Engine.Call(ctx, "pipeline", map[string]any{"rules": doc.engineRules(), "matching": matching, "events_path": evPath, "crosswalk": crosswalkForEngine(in.crosswalk),
		"cutoff": in.cutoff, "completeness": in.completeness, "include_matched": false, "include_views": true, "include_events": true, "focus": []string{f.LogicalID}, "snapshot_absent": in.absent, "quarantined": in.quarantined}, &out)
	if err != nil {
		return nil, err
	}
	// A failed lookup is an error, never an empty list: open gaps and sibling findings decide
	// whether the impact scope may be reported as complete.
	var gaps []domain.Gap
	if err := listAll(ctx, s.Store, storage.KGap, project, map[string]any{"resolved": false}, &gaps); err != nil {
		return nil, err
	}
	gm := []map[string]string{}
	for _, g := range gaps {
		gm = append(gm, map[string]string{"source": g.Source, "partition": g.Partition, "from": g.From, "to": g.To, "reason": g.Reason})
	}
	// Siblings: what the same reconciliation reported (its immutable occurrences).
	var occ []domain.FindingOccurrence
	if err := listAll(ctx, s.Store, storage.KFindingOccurrence, project, map[string]any{"reconciliation_id": rec.ID}, &occ); err != nil {
		return nil, err
	}
	sibs := []json.RawMessage{}
	for _, x := range occ {
		sibs = append(sibs, x.Finding)
	}
	return &caseContext{Finding: f, Rec: rec, Doc: doc, Events: out.Events, Views: out.Views, Parents: out.Parents, Gaps: gm, Incomplete: out.Reconcile.Summary.Incomplete,
		Completeness: in.completeness, Siblings: sibs, CaseInputs: out.CaseInputs, Identity: out.Identity, CrosswalkRevision: in.crosswalk.Revision, FocusTruncated: out.FocusTruncated,
		Cutoff: in.cutoff}, nil
}

// pipelineInputs are the inputs of a case besides the rules: cutoff, completeness,
// crosswalk revision and snapshot-absent keys (the events are written to a file).
type pipelineInputs struct {
	cutoff       string
	completeness map[string]any
	crosswalk    domain.CrosswalkRevision
	absent       []snapshotAbsentKey
	quarantined  []json.RawMessage
}

// caseInputs writes the case's events to evPath and returns the other pipeline inputs:
// frozen ones of the reconciliation without an explicit cutoff, current ones with it.
func (s *Service) caseInputs(ctx context.Context, project string, rec domain.Reconciliation, cutoff, evPath string) (pipelineInputs, error) {
	if cutoff != "" {
		completeness, _, err := s.completenessFor(ctx, project, rec.Sources, cutoff)
		if err != nil {
			return pipelineInputs{}, err
		}
		_, absent, err := s.writeEvents(ctx, project, rec.Sources, evPath)
		if err != nil {
			return pipelineInputs{}, err
		}
		xw, err := s.latestCrosswalk(ctx, project)
		if err != nil {
			return pipelineInputs{}, err
		}
		quarantined, err := s.quarantinedIdentities(ctx, project, rec.Sources, cutoff, s.Now())
		if err != nil {
			return pipelineInputs{}, err
		}
		return pipelineInputs{cutoff: cutoff, completeness: completeness, crosswalk: xw, absent: absent, quarantined: quarantined}, nil
	}
	in := pipelineInputs{cutoff: rec.Cutoff, completeness: rec.Completeness}
	unavailable := func(why string) error {
		return errf(CodeInconclusive, 409, "the inputs of reconciliation %s can no longer be reproduced (%s); run a new reconciliation to examine the current state", rec.ID, why)
	}
	if rec.EventsDigest == "" {
		// A reconciliation recorded before inputs were pinned: its ledger bound is unknown,
		// so the case cannot be shown as that run saw it.
		return in, unavailable("the run predates pinned inputs")
	}
	if rec.LedgerSeq > 0 || rec.EventCount > 0 {
		got, err := s.streamEvents(ctx, project, rec.Sources, evPath, rec.LedgerSeq)
		if err != nil {
			return in, err
		}
		if got.Digest != rec.EventsDigest {
			return in, unavailable(fmt.Sprintf("the ledger up to sequence %d changed since the run (%d events now)", rec.LedgerSeq, got.N))
		}
	} else if err := os.WriteFile(evPath, nil, 0o600); err != nil {
		return in, err
	}
	xw, err := s.crosswalkRevision(ctx, project, rec.CrosswalkRevision)
	if err != nil {
		return in, unavailable(fmt.Sprintf("crosswalk revision %d: %v", rec.CrosswalkRevision, err))
	}
	in.crosswalk = xw
	in.absent = []snapshotAbsentKey{}
	if rec.SnapshotAbsentArtifact != "" {
		b, err := s.CAS.Get(ctx, "sanitized", rec.SnapshotAbsentArtifact)
		if err != nil {
			return in, unavailable("snapshot membership artifact: " + err.Error())
		}
		if err := json.Unmarshal(b, &in.absent); err != nil {
			return in, unavailable("snapshot membership artifact: " + err.Error())
		}
	}
	in.quarantined = []json.RawMessage{}
	if rec.QuarantinedArtifact != "" {
		b, err := s.CAS.Get(ctx, "sanitized", rec.QuarantinedArtifact)
		if err != nil {
			return in, unavailable("quarantined identities artifact: " + err.Error())
		}
		if err := json.Unmarshal(b, &in.quarantined); err != nil {
			return in, unavailable("quarantined identities artifact: " + err.Error())
		}
	}
	if in.completeness == nil {
		in.completeness = map[string]any{}
	}
	return in, nil
}

type InvestigateRequest struct {
	UseAI bool `json:"use_ai"`
}

// Investigate builds the evidence graph, partial-order timeline, evidence-classed hypotheses
// and impact scope for a finding. AI proposals (if enabled for the project) are untrusted
// and grounded by the engine; ungrounded ones are kept as rejected for audit.
func (s *Service) Investigate(ctx context.Context, project, findingID string, req InvestigateRequest) (domain.Investigation, error) {
	if _, err := s.authorize(ctx, project, auth.Investigate); err != nil {
		return domain.Investigation{}, err
	}
	c, err := s.loadCase(ctx, project, findingID, "")
	if err != nil {
		return domain.Investigation{}, err
	}
	graphIn := c.graphInput()
	var g struct {
		Graph    json.RawMessage `json:"graph"`
		Timeline json.RawMessage `json:"timeline"`
	}
	if err := s.Engine.Call(ctx, "graph", graphIn, &g); err != nil {
		return domain.Investigation{}, err
	}
	experiments := s.experimentsFor(ctx, project, findingID)
	var aiProps, aiRejected []json.RawMessage
	aiUsed := false
	if req.UseAI {
		var pr domain.Project
		_ = s.Store.Get(ctx, storage.KProject, project, project, &pr)
		if !pr.AIEnabled || s.AI == nil || pr.AIProvider == "" || pr.AIProvider == "off" {
			return domain.Investigation{}, Denied("AI assistance is disabled for this project (provider off by default)")
		}
		areq := AIRequest{Finding: c.Finding.Finding, Graph: g.Graph, Redacted: true, Provider: pr.AIProvider}
		var props []json.RawMessage
		var err error
		if rr, ok := s.AI.(AIRejectionReporter); ok {
			props, aiRejected, err = rr.ProposeWithRejections(ctx, areq)
		} else {
			props, err = s.AI.Propose(ctx, areq)
		}
		if err != nil {
			return domain.Investigation{}, errf(CodeInconclusive, 502, "AI provider failed: %v", err)
		}
		aiProps, aiUsed = props, true
	}
	var ex struct {
		Hypotheses json.RawMessage `json:"hypotheses"`
		RejectedAI json.RawMessage `json:"rejected_ai"`
		Impact     json.RawMessage `json:"impact"`
		Divergence json.RawMessage `json:"divergence"`
	}
	if err := s.Engine.Call(ctx, "explain", map[string]any{"finding": c.Finding.Finding, "graph": graphIn, "all_findings": c.Siblings, "incomplete_sources": c.Incomplete,
		"experiments": experiments, "ai_proposals": nonNil(aiProps)}, &ex); err != nil {
		return domain.Investigation{}, err
	}
	inv := domain.Investigation{ID: domain.NewID("inv"), ProjectID: project, FindingID: findingID, Graph: g.Graph, Timeline: g.Timeline, Hypotheses: ex.Hypotheses,
		RejectedAI: mergeRejectedAI(ex.RejectedAI, aiRejected), Impact: ex.Impact, Divergence: ex.Divergence, AIUsed: aiUsed, CreatedAt: s.Now()}
	if err := s.Store.Create(ctx, storage.KInvestigation, project, inv.ID, inv); err != nil {
		return inv, err
	}
	s.audit(ctx, project, "finding.investigate", findingID, map[string]any{"investigation": inv.ID, "ai_used": aiUsed})
	return inv, nil
}

// mergeRejectedAI appends the AI layer's own rejections ({id, reason}) to the engine's
// grounding rejections ([id, reason]) so the audit trail holds both. An entry that is not of
// that shape is kept as it is, never dropped.
func mergeRejectedAI(engine json.RawMessage, provider []json.RawMessage) json.RawMessage {
	if len(provider) == 0 {
		return engine
	}
	var all []json.RawMessage
	if len(engine) > 0 && string(engine) != "null" {
		if err := json.Unmarshal(engine, &all); err != nil {
			all = []json.RawMessage{engine}
		}
	}
	for _, p := range provider {
		var r struct {
			ID     string `json:"id"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(p, &r) != nil || r.ID == "" {
			all = append(all, p)
			continue
		}
		b, _ := json.Marshal([]string{r.ID, r.Reason})
		all = append(all, b)
	}
	out, _ := json.Marshal(all)
	return out
}

func nonNil(v []json.RawMessage) []json.RawMessage {
	if v == nil {
		return []json.RawMessage{}
	}
	return v
}

// experimentsFor reports the evidence the explain step may use for the finding's hypotheses.
//
// Controlled cause-injection experiments (SF-FR-22) whose finding signature still matches the
// finding are reported with their outcome: a reproduced experiment — the approved typed lab
// fault reproduced the same violation under matching synthetic preconditions while the
// control run without it did not — raises the hypothesis to EXPERIMENT_SUPPORTED for that lab
// profile and fixture version only (never a historical claim).
//
// Lab trials of the finding's recovery plans are recovery evidence, not cause evidence: they
// stay reproduced=false (a fix that works in the lab does not show the hypothesised cause
// produced the mismatch; the replay adapter copies the authority value whatever the cause).
func (s *Service) experimentsFor(ctx context.Context, project, findingID string) []map[string]any {
	out := []map[string]any{}
	var f domain.FindingRecord
	if s.Store.Get(ctx, storage.KFinding, project, findingID, &f) == nil {
		var exps []domain.Experiment
		_ = listAll(ctx, s.Store, storage.KExperiment, project, map[string]any{"finding_id": findingID}, &exps)
		for _, e := range exps {
			if e.Status != "COMPLETED" || e.FindingSignature != f.Signature {
				continue
			}
			out = append(out, map[string]any{"hypothesis_kind": e.HypothesisKind, "trial_id": e.ID, "reproduced": e.Reproduced, "evidence": "cause_injection",
				"profile": e.Profile, "fixture_version": e.FixtureVersion, "fault": e.Fault})
		}
	}
	var plans []domain.RecoveryPlan
	_ = listAll(ctx, s.Store, storage.KPlan, project, nil, &plans)
	for _, p := range plans {
		hit := false
		for _, f := range p.FindingIDs {
			hit = hit || f == findingID
		}
		if !hit {
			continue
		}
		kinds := testedHypotheses(s.selectedActionKinds(p), s.planHypotheses(ctx, p))
		if len(kinds) == 0 {
			continue
		}
		var trials []domain.LabTrial
		_ = listAll(ctx, s.Store, storage.KTrial, project, map[string]any{"plan_id": p.ID}, &trials)
		for _, t := range trials {
			if t.Mode != "lab" {
				continue
			}
			var checks []struct {
				Name   string `json:"name"`
				Passed bool   `json:"passed"`
			}
			_ = json.Unmarshal(t.Checks, &checks)
			passed := map[string]bool{}
			for _, c := range checks {
				passed[c.Name] = c.Passed
			}
			if _, ok := passed["baseline_mismatch_observed"]; !ok {
				continue
			}
			recovered := passed["baseline_mismatch_observed"] && passed["negative_control_fails"] && t.Verdict == domain.VerdictLabVerified
			for _, k := range kinds {
				out = append(out, map[string]any{"hypothesis_kind": k, "trial_id": t.ID, "reproduced": false, "evidence": "recovery_trial", "recovery_verified": recovered, "profile": t.Profile})
			}
		}
	}
	return out
}

// selectedActionKinds returns the action kinds of the plan's selected candidate.
func (s *Service) selectedActionKinds(p domain.RecoveryPlan) []string {
	var cands []struct {
		ID      string `json:"id"`
		Actions []struct {
			Kind string `json:"kind"`
		} `json:"actions"`
	}
	_ = json.Unmarshal(p.Candidates, &cands)
	out := []string{}
	for _, c := range cands {
		if c.ID != p.Selected {
			continue
		}
		for _, a := range c.Actions {
			out = append(out, a.Kind)
		}
	}
	return out
}

type hypothesisRef struct {
	Kind          string   `json:"kind"`
	Interventions []string `json:"intervention_candidates"`
}

// planHypotheses reads the hypotheses frozen with the plan (empty when inputs expired).
func (s *Service) planHypotheses(ctx context.Context, p domain.RecoveryPlan) []hypothesisRef {
	in, err := s.planInputs(ctx, p)
	if err != nil {
		return nil
	}
	var hs []hypothesisRef
	_ = json.Unmarshal(in.Hypotheses, &hs)
	return hs
}

// testedHypotheses lists hypothesis kinds whose intervention candidates include every action
// kind the trial executed.
func testedHypotheses(actions []string, hs []hypothesisRef) []string {
	if len(actions) == 0 {
		return nil
	}
	out := []string{}
	for _, h := range hs {
		all := true
		for _, a := range actions {
			found := false
			for _, c := range h.Interventions {
				found = found || c == a
			}
			all = all && found
		}
		if all {
			out = append(out, h.Kind)
		}
	}
	return out
}

func (s *Service) LatestInvestigation(ctx context.Context, project, findingID string) (domain.Investigation, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return domain.Investigation{}, err
	}
	var invs []domain.Investigation
	if err := listAll(ctx, s.Store, storage.KInvestigation, project, map[string]any{"finding_id": findingID}, &invs); err != nil {
		return domain.Investigation{}, err
	}
	if len(invs) == 0 {
		return domain.Investigation{}, storage.ErrNotFound
	}
	return invs[len(invs)-1], nil
}

// SetAI toggles AI assistance for a project (off by default; audited). Turning it off or
// using the local provider is a project administration task; sending material to a cloud
// provider (openai, anthropic) is egress of confidential material and an owner decision
// (project.policy, §16.4 D2).
func (s *Service) SetAI(ctx context.Context, project string, enabled bool, provider string) (domain.Project, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectAdmin); err != nil {
		return domain.Project{}, err
	}
	switch provider {
	case "off", "local", "openai", "anthropic":
	default:
		return domain.Project{}, Invalid("provider must be off|local|openai|anthropic")
	}
	if enabled && (provider == "openai" || provider == "anthropic") {
		if _, err := s.authorize(ctx, project, auth.ProjectPolicy); err != nil {
			return domain.Project{}, Denied("only a project owner can enable a cloud AI provider (egress of project material)")
		}
	}
	if enabled && provider != "off" {
		if sup, ok := s.AI.(AIProviderSupport); ok && !sup.Supports(provider) {
			return domain.Project{}, Invalid("AI provider %q is not configured on this deployment", provider)
		}
	}
	var pr domain.Project
	err := s.Store.Update(ctx, storage.KProject, project, project, &pr, func() error {
		pr.AIEnabled, pr.AIProvider = enabled && provider != "off", provider
		return nil
	})
	pr.Salt = ""
	if err == nil {
		s.audit(ctx, project, "project.ai", project, map[string]any{"enabled": pr.AIEnabled, "provider": provider})
	}
	return pr, err
}
