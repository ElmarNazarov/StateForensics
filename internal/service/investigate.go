package service

import (
	"context"
	"encoding/json"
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

// loadCase rebuilds the focused case from the ledger with the same rules/cutoff as the run.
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
	if cutoff == "" {
		cutoff = rec.Cutoff
	}
	completeness, _, err := s.completenessFor(ctx, project, rec.Sources, cutoff)
	if err != nil {
		return nil, err
	}
	dir, err := s.tempDir()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	evPath := filepath.Join(dir, "events.jsonl")
	_, absent, err := s.writeEvents(ctx, project, rec.Sources, evPath)
	if err != nil {
		return nil, err
	}
	xw, err := s.latestCrosswalk(ctx, project)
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
	err = s.Engine.Call(ctx, "pipeline", map[string]any{"rules": doc.engineRules(), "matching": matching, "events_path": evPath, "crosswalk": crosswalkForEngine(xw),
		"cutoff": cutoff, "completeness": completeness, "include_matched": false, "include_views": true, "include_events": true, "focus": []string{f.LogicalID}, "snapshot_absent": absent}, &out)
	if err != nil {
		return nil, err
	}
	var gaps []domain.Gap
	_ = listAll(ctx, s.Store, storage.KGap, project, map[string]any{"resolved": false}, &gaps)
	gm := []map[string]string{}
	for _, g := range gaps {
		gm = append(gm, map[string]string{"source": g.Source, "partition": g.Partition, "from": g.From, "to": g.To, "reason": g.Reason})
	}
	var sib []domain.FindingRecord
	_ = listAll(ctx, s.Store, storage.KFinding, project, map[string]any{"reconciliation_id": rec.ID, "superseded": false}, &sib)
	sibs := []json.RawMessage{}
	for _, x := range sib {
		sibs = append(sibs, x.Finding)
	}
	return &caseContext{Finding: f, Rec: rec, Doc: doc, Events: out.Events, Views: out.Views, Parents: out.Parents, Gaps: gm, Incomplete: out.Reconcile.Summary.Incomplete,
		Completeness: completeness, Siblings: sibs, CaseInputs: out.CaseInputs, Identity: out.Identity, CrosswalkRevision: xw.Revision, FocusTruncated: out.FocusTruncated,
		Cutoff: cutoff}, nil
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
	var aiProps []json.RawMessage
	aiUsed := false
	if req.UseAI {
		var pr domain.Project
		_ = s.Store.Get(ctx, storage.KProject, project, project, &pr)
		if !pr.AIEnabled || s.AI == nil || pr.AIProvider == "" || pr.AIProvider == "off" {
			return domain.Investigation{}, Denied("AI assistance is disabled for this project (provider off by default)")
		}
		props, err := s.AI.Propose(ctx, AIRequest{Finding: c.Finding.Finding, Graph: g.Graph, Redacted: true, Provider: pr.AIProvider})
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
		RejectedAI: ex.RejectedAI, Impact: ex.Impact, Divergence: ex.Divergence, AIUsed: aiUsed, CreatedAt: s.Now()}
	if err := s.Store.Create(ctx, storage.KInvestigation, project, inv.ID, inv); err != nil {
		return inv, err
	}
	s.audit(ctx, project, "finding.investigate", findingID, map[string]any{"investigation": inv.ID, "ai_used": aiUsed})
	return inv, nil
}

func nonNil(v []json.RawMessage) []json.RawMessage {
	if v == nil {
		return []json.RawMessage{}
	}
	return v
}

// experimentsFor reports lab trials of the finding's recovery plans as recovery evidence for
// the hypotheses whose intervention they exercised (the selected candidate's action kinds
// must be among the hypothesis' intervention candidates, frozen with the plan).
//
// A recovery trial never counts as a reproduction ("reproduced" is always false), so it
// never raises a hypothesis to EXPERIMENT_SUPPORTED: a fix that works in the lab does not
// show the hypothesised cause produced the mismatch (the fixture's replay adapter copies the
// authority value whatever the cause). EXPERIMENT_SUPPORTED needs a lab intervention that
// injects the hypothesised cause and reproduces the mismatch; the lab has no such cause-
// injection trial yet, so no hypothesis reaches that class.
func (s *Service) experimentsFor(ctx context.Context, project, findingID string) []map[string]any {
	var plans []domain.RecoveryPlan
	_ = listAll(ctx, s.Store, storage.KPlan, project, nil, &plans)
	out := []map[string]any{}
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

// SetAI toggles AI assistance for a project (admin; off by default; audited).
func (s *Service) SetAI(ctx context.Context, project string, enabled bool, provider string) (domain.Project, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectAdmin); err != nil {
		return domain.Project{}, err
	}
	switch provider {
	case "off", "local", "openai", "anthropic":
	default:
		return domain.Project{}, Invalid("provider must be off|local|openai|anthropic")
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
