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
	completeness, _, err := s.completenessFor(ctx, project, rec.Sources)
	if err != nil {
		return nil, err
	}
	dir, err := s.tempDir()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	evPath := filepath.Join(dir, "events.jsonl")
	if _, err := s.writeEvents(ctx, project, rec.Sources, evPath); err != nil {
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
		Views     []json.RawMessage `json:"views"`
		Events    []json.RawMessage `json:"events"`
		Parents   map[string]string `json:"parents"`
		Reconcile struct {
			Summary struct {
				Incomplete []string `json:"incomplete_sources"`
			} `json:"summary"`
		} `json:"reconcile"`
	}
	err = s.Engine.Call(ctx, "pipeline", map[string]any{"rules": doc.engineRules(), "matching": matching, "events_path": evPath, "crosswalk": crosswalkForEngine(xw),
		"cutoff": cutoff, "completeness": completeness, "include_matched": false, "include_views": true, "include_events": true, "focus": []string{f.LogicalID}}, &out)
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
		Completeness: completeness, Siblings: sibs}, nil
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
	graphIn := map[string]any{"events": c.Events, "findings": []json.RawMessage{c.Finding.Finding}, "gaps": c.Gaps, "parents": c.Parents, "focus": []string{c.Finding.LogicalID}}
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
	}
	if err := s.Engine.Call(ctx, "explain", map[string]any{"finding": c.Finding.Finding, "graph": graphIn, "all_findings": c.Siblings, "incomplete_sources": c.Incomplete,
		"experiments": experiments, "ai_proposals": nonNil(aiProps)}, &ex); err != nil {
		return domain.Investigation{}, err
	}
	inv := domain.Investigation{ID: domain.NewID("inv"), ProjectID: project, FindingID: findingID, Graph: g.Graph, Timeline: g.Timeline, Hypotheses: ex.Hypotheses,
		RejectedAI: ex.RejectedAI, Impact: ex.Impact, AIUsed: aiUsed, CreatedAt: s.Now()}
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

// experimentsFor turns lab trials that reproduced the baseline mismatch into experiment
// evidence for the downstream-processing hypothesis (EXPERIMENT_SUPPORTED needs a real lab run).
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
			for _, c := range checks {
				if c.Name == "baseline_mismatch" {
					out = append(out, map[string]any{"hypothesis_kind": "downstream_processing_failure", "trial_id": t.ID, "reproduced": c.Passed && t.Verdict == domain.VerdictLabVerified, "profile": t.Profile})
				}
			}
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
