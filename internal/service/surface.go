package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// API surface of §9 beyond the core flows (SF-FR-34): entity state views across sources,
// reconciliation resume and review, first-class rule components and plan cancellation.

// PlanCancelled is the terminal state of a withdrawn recovery plan.
const PlanCancelled = "CANCELLED"

// ---------------------------------------------------------------- entity views

// EntitySourceView is what one source says about an entity at a reconciliation's cutoff,
// with the evidence (ledger event references) the state was projected from.
type EntitySourceView struct {
	Source       string          `json:"source"`
	Present      bool            `json:"present"`
	Fields       json.RawMessage `json:"fields"`
	LastChange   string          `json:"last_change,omitempty"`
	OrderBasis   string          `json:"order_basis,omitempty"`
	Completeness any             `json:"completeness,omitempty"`
	Evidence     json.RawMessage `json:"evidence"`
}

// EntityViews is the state of one logical entity in every source of a reconciliation, with
// the provenance needed to reproduce it: the run, its frozen inputs and per-source evidence.
type EntityViews struct {
	LogicalID         string             `json:"logical_id"`
	EntityType        string             `json:"entity_type"`
	Identity          string             `json:"identity"`
	Parent            string             `json:"parent,omitempty"`
	ReconciliationID  string             `json:"reconciliation_id"`
	Cutoff            string             `json:"cutoff"`
	KnownAt           string             `json:"known_at,omitempty"`
	RuleSetID         string             `json:"ruleset_id"`
	RuleHash          string             `json:"rule_hash"`
	CrosswalkRevision int                `json:"crosswalk_revision"`
	EventsDigest      string             `json:"events_digest,omitempty"`
	Views             []EntitySourceView `json:"views"`
}

// entityTypeOf is the entity type of a logical id ("<entityType>:<key>").
func entityTypeOf(logicalID string) string {
	et, _, ok := strings.Cut(logicalID, ":")
	if !ok {
		return ""
	}
	return et
}

// GetEntityViews rebuilds an entity's per-source state views from the frozen inputs of a
// completed reconciliation (the given one, else the latest completed run whose rule set
// declares the entity type). Read-only; evidence.read. When the run's inputs can no longer be
// reproduced the result is INCONCLUSIVE, never a view of different data.
func (s *Service) GetEntityViews(ctx context.Context, project, logicalID, recID string) (EntityViews, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return EntityViews{}, err
	}
	et := entityTypeOf(logicalID)
	if et == "" || len(logicalID) > 512 {
		return EntityViews{}, Invalid("entity must be a logical id <entityType>:<key>")
	}
	rec, doc, err := s.viewsRun(ctx, project, et, recID)
	if err != nil {
		return EntityViews{}, err
	}
	dir, err := s.tempDir()
	if err != nil {
		return EntityViews{}, err
	}
	defer os.RemoveAll(dir)
	evPath := filepath.Join(dir, "events.jsonl")
	in, err := s.caseInputs(ctx, project, rec, "", evPath)
	if err != nil {
		return EntityViews{}, err
	}
	var matching any
	if len(doc.Matching) > 0 {
		matching = doc.Matching
	}
	var out struct {
		Views []struct {
			LogicalID  string                     `json:"logical_id"`
			EntityType string                     `json:"entity_type"`
			Identity   string                     `json:"identity"`
			Parent     *string                    `json:"parent"`
			Sources    map[string]json.RawMessage `json:"sources"`
		} `json:"views"`
	}
	err = s.Engine.Call(ctx, "pipeline", map[string]any{"rules": doc.engineRules(), "matching": matching, "events_path": evPath, "crosswalk": crosswalkForEngine(in.crosswalk),
		"cutoff": in.cutoff, "completeness": in.completeness, "include_matched": false, "include_views": true, "include_events": false, "focus": []string{logicalID},
		"snapshot_absent": in.absent, "quarantined": in.quarantined}, &out)
	if err != nil {
		return EntityViews{}, AsError(err)
	}
	for _, v := range out.Views {
		if v.LogicalID != logicalID {
			continue
		}
		ev := EntityViews{LogicalID: v.LogicalID, EntityType: v.EntityType, Identity: v.Identity, ReconciliationID: rec.ID, Cutoff: rec.Cutoff, KnownAt: rec.KnownAt,
			RuleSetID: rec.RuleSetID, RuleHash: rec.RuleHash, CrosswalkRevision: rec.CrosswalkRevision, EventsDigest: rec.EventsDigest, Views: []EntitySourceView{}}
		if v.Parent != nil {
			ev.Parent = *v.Parent
		}
		names := make([]string, 0, len(v.Sources))
		for n := range v.Sources {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			var st struct {
				Present    bool            `json:"present"`
				Fields     json.RawMessage `json:"fields"`
				LastChange *string         `json:"last_change"`
				OrderBasis string          `json:"order_basis"`
				Evidence   json.RawMessage `json:"evidence"`
			}
			if err := json.Unmarshal(v.Sources[n], &st); err != nil {
				return EntityViews{}, err
			}
			sv := EntitySourceView{Source: n, Present: st.Present, Fields: orEmpty(st.Fields, "{}"), OrderBasis: st.OrderBasis, Evidence: orEmpty(st.Evidence, "[]"),
				Completeness: rec.Completeness[n]}
			if st.LastChange != nil {
				sv.LastChange = *st.LastChange
			}
			ev.Views = append(ev.Views, sv)
		}
		return ev, nil
	}
	return EntityViews{}, NotFound()
}

func orEmpty(v json.RawMessage, empty string) json.RawMessage {
	if len(v) == 0 || string(v) == "null" {
		return json.RawMessage(empty)
	}
	return v
}

// viewsRun picks the reconciliation the views are rebuilt from and its rule document.
func (s *Service) viewsRun(ctx context.Context, project, entityType, recID string) (domain.Reconciliation, RuleDoc, error) {
	declares := func(rec domain.Reconciliation) (RuleDoc, bool) {
		var rs domain.RuleSet
		if s.Store.Get(ctx, storage.KRuleSet, project, rec.RuleSetID, &rs) != nil {
			return RuleDoc{}, false
		}
		doc, err := ruleDoc(rs)
		if err != nil {
			return RuleDoc{}, false
		}
		var ets map[string]json.RawMessage
		if json.Unmarshal(doc.EntityTypes, &ets) != nil {
			return RuleDoc{}, false
		}
		_, ok := ets[entityType]
		return doc, ok
	}
	if recID != "" {
		var rec domain.Reconciliation
		if err := s.Store.Get(ctx, storage.KReconciliation, project, recID, &rec); err != nil {
			return rec, RuleDoc{}, err
		}
		if rec.State != domain.RecCompleted {
			return rec, RuleDoc{}, Conflict("reconciliation %s is %s; views exist for completed runs only", rec.ID, rec.State)
		}
		doc, ok := declares(rec)
		if !ok {
			return rec, RuleDoc{}, NotFound()
		}
		return rec, doc, nil
	}
	var recs []domain.Reconciliation
	if err := listAll(ctx, s.Store, storage.KReconciliation, project, map[string]any{"state": domain.RecCompleted}, &recs); err != nil {
		return domain.Reconciliation{}, RuleDoc{}, err
	}
	sort.SliceStable(recs, func(i, j int) bool { return finishedAt(recs[i]).After(finishedAt(recs[j])) })
	for _, rec := range recs {
		if doc, ok := declares(rec); ok {
			return rec, doc, nil
		}
	}
	return domain.Reconciliation{}, RuleDoc{}, NotFound()
}

func finishedAt(r domain.Reconciliation) time.Time {
	if r.FinishedAt != nil {
		return *r.FinishedAt
	}
	return r.CreatedAt
}

// ---------------------------------------------------------------- reconciliation resume / review

// ResumeReconciliation re-submits a failed or cancelled reconciliation with the same rule
// set, cutoff and pinned knowledge time as a new job (the new run records resumed_from). The
// rule set must still be approved. Read-only towards sources like every reconciliation.
func (s *Service) ResumeReconciliation(ctx context.Context, project, recID, idemKey string) (domain.Job, error) {
	if _, err := s.authorize(ctx, project, auth.ReconcileRun); err != nil {
		return domain.Job{}, err
	}
	var rec domain.Reconciliation
	if err := s.Store.Get(ctx, storage.KReconciliation, project, recID, &rec); err != nil {
		return domain.Job{}, err
	}
	if rec.State != domain.RecFailed && rec.State != domain.RecCancelled {
		return domain.Job{}, Conflict("only a FAILED or CANCELLED reconciliation can be resumed (this one is %s)", rec.State)
	}
	// One resumption at a time: a run that already resumed this one and did not fail is the
	// continuation (resume that one instead when it fails).
	var next []domain.Reconciliation
	if err := listAll(ctx, s.Store, storage.KReconciliation, project, map[string]any{"resumed_from": rec.ID}, &next); err != nil {
		return domain.Job{}, err
	}
	for _, n := range next {
		if n.State != domain.RecFailed && n.State != domain.RecCancelled {
			return domain.Job{}, Conflict("reconciliation %s was already resumed by %s (%s)", rec.ID, n.ID, n.State)
		}
	}
	if idemKey == "" {
		// Retries of the same resume by the same caller return the same job.
		// Retries of the same resume by the same caller return the same job; after that run
		// failed too, resuming again submits a new one.
		idemKey = "resume-" + rec.ID + "-" + itoa(len(next))
	}
	params := map[string]string{}
	for k, v := range rec.Parameters {
		if k != "findings_artifact" {
			params[k] = v
		}
	}
	if len(params) == 0 {
		params = nil
	}
	req := ReconcileRequest{RuleSetID: rec.RuleSetID, Cutoff: rec.Cutoff, KnownAt: rec.KnownAt, Parameters: params, ResumedFrom: rec.ID}
	job, err := s.submitReconciliation(ctx, project, req, idemKey)
	if err == nil {
		s.audit(ctx, project, "reconcile.resume", rec.ID, map[string]any{"job": job.ID, "previous_state": rec.State})
	}
	return job, err
}

// ReconciliationReview is a reviewer's sign-off of a completed reconciliation.
type ReconciliationReview struct {
	Decision string `json:"decision"`
	Comment  string `json:"comment,omitempty"`
}

// ReviewReconciliation records a reviewer's accept or reject of a completed run's result
// (four-eyes: not by the run's creator unless the project allows self-approval). A review is
// final: the same decision again is idempotent, a different one is a conflict.
func (s *Service) ReviewReconciliation(ctx context.Context, project, recID string, in ReconciliationReview) (domain.Reconciliation, error) {
	p, err := s.authorize(ctx, project, auth.MatchReview)
	if err != nil {
		return domain.Reconciliation{}, err
	}
	if in.Decision != "accept" && in.Decision != "reject" {
		return domain.Reconciliation{}, Invalid("decision must be accept or reject")
	}
	if len(in.Comment) > 2000 {
		return domain.Reconciliation{}, Invalid("comment must be at most 2000 characters")
	}
	selfOK, pol, err := s.selfApproval(ctx, project)
	if err != nil {
		return domain.Reconciliation{}, err
	}
	var rec domain.Reconciliation
	changed, self := false, false
	err = s.Store.Update(ctx, storage.KReconciliation, project, recID, &rec, func() error {
		if rec.State != domain.RecCompleted {
			return Conflict("only a COMPLETED reconciliation can be reviewed (this one is %s)", rec.State)
		}
		decided := in.Decision + "ed"
		if rec.Review != "" {
			if rec.Review != decided {
				return Conflict("reconciliation already %s", rec.Review)
			}
			return nil
		}
		if rec.CreatedBy == p.Subject {
			if !selfOK {
				return Denied("the reviewer must differ from whoever ran the reconciliation")
			}
			self = true
		}
		now := s.Now()
		rec.Review, rec.ReviewedBy, rec.ReviewedAt, rec.ReviewComment, rec.ReviewSelf = decided, p.Subject, &now, in.Comment, self
		changed = true
		return nil
	})
	if err == nil && changed {
		s.audit(ctx, project, "reconcile.review", recID, map[string]any{"decision": rec.Review, "self_approved": self, "digest": rec.Digest,
			"policy_version": pol.Version, "policy_hash": pol.Hash})
	}
	return rec, err
}

// ---------------------------------------------------------------- rule components

// RuleComponents maps each first-class rule resource to its key in the rule document:
// mappings (entity types and their source field maps), authorities and invariants. They are
// stored as rule-set versions, so a component change is a new reviewed version (§9).
var RuleComponents = map[string]string{"mappings": "entityTypes", "authorities": "authorities", "invariants": "invariants"}

// RuleComponent is one component of one rule-set version.
type RuleComponent struct {
	ID          string          `json:"id"`
	Component   string          `json:"component"`
	RuleSet     string          `json:"ruleset"`
	Version     int             `json:"version"`
	Status      string          `json:"status"`
	Spec        json.RawMessage `json:"spec"`
	Hash        string          `json:"hash"`
	RuleSetHash string          `json:"ruleset_hash"`
	CreatedBy   string          `json:"created_by"`
	CreatedAt   time.Time       `json:"created_at"`
	ApprovedBy  string          `json:"approved_by,omitempty"`
	ApprovedAt  *time.Time      `json:"approved_at,omitempty"`
	Errors      []string        `json:"errors,omitempty"`
	Warnings    []string        `json:"warnings,omitempty"`
}

// RuleComponentRequest proposes a new version of one component of a named rule set.
// BaseVersion, when set, must be the latest version (optimistic concurrency).
type RuleComponentRequest struct {
	RuleSet     string          `json:"ruleset"`
	Spec        json.RawMessage `json:"spec"`
	BaseVersion int             `json:"base_version,omitempty"`
}

func componentKey(component string) (string, error) {
	k, ok := RuleComponents[component]
	if !ok {
		return "", Invalid("unknown rule component %q (mappings, authorities or invariants)", component)
	}
	return k, nil
}

func componentRaw(doc RuleDoc, key string) json.RawMessage {
	switch key {
	case "entityTypes":
		return doc.EntityTypes
	case "authorities":
		return doc.Authorities
	default:
		return doc.Invariants
	}
}

func toComponent(rs domain.RuleSet, component, key string) RuleComponent {
	doc, _ := ruleDoc(rs)
	raw := orEmpty(componentRaw(doc, key), "null")
	var v any
	_ = json.Unmarshal(raw, &v)
	return RuleComponent{ID: rs.ID, Component: component, RuleSet: rs.Name, Version: rs.Version, Status: rs.Status, Spec: raw, Hash: hashJSON(v), RuleSetHash: rs.Hash,
		CreatedBy: rs.CreatedBy, CreatedAt: rs.CreatedAt, ApprovedBy: rs.ApprovedBy, ApprovedAt: rs.ApprovedAt, Errors: rs.Errors, Warnings: rs.Warnings}
}

// ListRuleComponents lists one component of every rule-set version (optionally of one rule
// set name), oldest first by id order of the store.
func (s *Service) ListRuleComponents(ctx context.Context, project, component, ruleset string) ([]RuleComponent, error) {
	key, err := componentKey(component)
	if err != nil {
		return nil, err
	}
	sets, err := s.ListRuleSets(ctx, project)
	if err != nil {
		return nil, err
	}
	out := []RuleComponent{}
	for _, rs := range sets {
		if ruleset != "" && rs.Name != ruleset {
			continue
		}
		out = append(out, toComponent(rs, component, key))
	}
	return out, nil
}

// GetRuleComponent returns one component of a rule-set version.
func (s *Service) GetRuleComponent(ctx context.Context, project, component, id string) (RuleComponent, error) {
	key, err := componentKey(component)
	if err != nil {
		return RuleComponent{}, err
	}
	rs, err := s.GetRuleSet(ctx, project, id)
	if err != nil {
		return RuleComponent{}, err
	}
	return toComponent(rs, component, key), nil
}

// ProposeRuleComponent creates a new draft version of a rule set with one component
// replaced (validated by the engine like any rule set). It needs rules.write; the version
// runs nothing until a different reviewer approves it.
func (s *Service) ProposeRuleComponent(ctx context.Context, project, component string, in RuleComponentRequest) (RuleComponent, error) {
	key, err := componentKey(component)
	if err != nil {
		return RuleComponent{}, err
	}
	if _, err := s.authorize(ctx, project, auth.RulesWrite); err != nil {
		return RuleComponent{}, err
	}
	in.RuleSet = strings.TrimSpace(in.RuleSet)
	if in.RuleSet == "" {
		return RuleComponent{}, Invalid("ruleset (the rule set name) is required")
	}
	spec := json.RawMessage(strings.TrimSpace(string(in.Spec)))
	if len(spec) == 0 || string(spec) == "null" || !json.Valid(spec) {
		return RuleComponent{}, Invalid("spec must be a JSON value")
	}
	var prev []domain.RuleSet
	if err := listAll(ctx, s.Store, storage.KRuleSet, project, map[string]any{"name": in.RuleSet}, &prev); err != nil {
		return RuleComponent{}, err
	}
	if len(prev) == 0 {
		return RuleComponent{}, &Error{Code: CodeNotFound, Status: 404, Message: "no rule set named " + in.RuleSet + "; create it with POST /rulesets first"}
	}
	latest := prev[0]
	for _, r := range prev {
		if r.Version > latest.Version {
			latest = r
		}
	}
	if in.BaseVersion != 0 && in.BaseVersion != latest.Version {
		return RuleComponent{}, Conflict("base_version %d is not the latest version %d of %s", in.BaseVersion, latest.Version, in.RuleSet)
	}
	doc, err := ruleDoc(latest)
	if err != nil {
		return RuleComponent{}, err
	}
	switch key {
	case "entityTypes":
		doc.EntityTypes = spec
	case "authorities":
		doc.Authorities = spec
	default:
		doc.Invariants = spec
	}
	doc.Version = 0
	rs, err := s.CreateRuleSet(ctx, project, doc)
	if rs.ID != "" {
		s.audit(ctx, project, "rules.component.propose", rs.ID, map[string]any{"component": component, "ruleset": rs.Name, "version": rs.Version, "base_version": latest.Version, "status": rs.Status})
	}
	if err != nil {
		return RuleComponent{}, err
	}
	return toComponent(rs, component, key), nil
}

// ApproveRuleComponent approves the rule-set version carrying the component (rules.approve,
// reviewer distinct from the author: the rule-set four-eyes rule).
func (s *Service) ApproveRuleComponent(ctx context.Context, project, component, id string) (RuleComponent, error) {
	key, err := componentKey(component)
	if err != nil {
		return RuleComponent{}, err
	}
	rs, err := s.ApproveRuleSet(ctx, project, id)
	if err != nil {
		return RuleComponent{}, err
	}
	return toComponent(rs, component, key), nil
}

// ---------------------------------------------------------------- plan cancel

// PlanCancelRequest optionally says why a plan is withdrawn.
type PlanCancelRequest struct {
	Reason string `json:"reason,omitempty"`
}

// CancelPlan withdraws a recovery plan (plan.create or plan.approve): its state becomes
// CANCELLED (terminal, idempotent), queued or running rehearsals of it are cancelled, and it
// can no longer be approved or rehearsed. Trials and approvals already recorded stay as
// evidence. Nothing outside the lab is touched.
func (s *Service) CancelPlan(ctx context.Context, project, planID string, in PlanCancelRequest) (domain.RecoveryPlan, error) {
	p, err := s.authorize(ctx, project, auth.PlanCreate)
	if err != nil {
		if p, err = s.authorize(ctx, project, auth.PlanApprove); err != nil {
			return domain.RecoveryPlan{}, err
		}
	}
	if len(in.Reason) > 2000 {
		return domain.RecoveryPlan{}, Invalid("reason must be at most 2000 characters")
	}
	var plan domain.RecoveryPlan
	changed, prevState := false, ""
	err = s.Store.Update(ctx, storage.KPlan, project, planID, &plan, func() error {
		if plan.State == PlanCancelled {
			return nil
		}
		now := s.Now()
		prevState = plan.State
		plan.State, plan.CancelledBy, plan.CancelledAt, plan.CancelReason = PlanCancelled, p.Subject, &now, in.Reason
		changed = true
		return nil
	})
	if err != nil {
		return plan, err
	}
	if !changed {
		return plan, nil
	}
	var jobs []domain.Job
	_ = listAll(ctx, s.Store, storage.KJob, storage.GlobalProject, map[string]any{"project_id": project, "kind": "rehearse"}, &jobs)
	cancelled := []string{}
	for _, j := range jobs {
		if j.State != domain.JobQueued && j.State != domain.JobRunning {
			continue
		}
		var req RehearseRequest
		if json.Unmarshal(j.Input, &req) != nil || req.PlanID != planID {
			continue
		}
		if _, err := s.cancelJob(ctx, j.ID, j); err == nil {
			cancelled = append(cancelled, j.ID)
		}
	}
	s.audit(ctx, project, "plan.cancel", planID, map[string]any{"previous_state": prevState, "reason": in.Reason, "cancelled_jobs": cancelled})
	return plan, nil
}
