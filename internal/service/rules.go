package service

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// RuleDoc is the versioned rules document: mappings (entityTypes), authorities, invariants,
// optional matching policy and the approved recovery action catalog.
type RuleDoc struct {
	Name        string            `json:"name"`
	Version     int               `json:"version,omitempty"`
	EntityTypes json.RawMessage   `json:"entityTypes"`
	Authorities json.RawMessage   `json:"authorities,omitempty"`
	Conversions json.RawMessage   `json:"conversions,omitempty"`
	Invariants  json.RawMessage   `json:"invariants"`
	Matching    json.RawMessage   `json:"matching,omitempty"`
	Catalog     json.RawMessage   `json:"catalog,omitempty"`
	Extra       map[string]string `json:"labels,omitempty"`
}

func (d RuleDoc) engineRules() map[string]any {
	m := map[string]any{"version": d.Version}
	if len(d.EntityTypes) > 0 {
		m["entityTypes"] = d.EntityTypes
	}
	if len(d.Authorities) > 0 {
		m["authorities"] = d.Authorities
	}
	if len(d.Conversions) > 0 {
		m["conversions"] = d.Conversions
	}
	if len(d.Invariants) > 0 {
		m["invariants"] = d.Invariants
	}
	return m
}

// CreateRuleSet validates and stores a new draft version. Rules are data: the DSL is a fixed
// typed expression language; no free-form SQL or code is accepted (SF-FR-10).
func (s *Service) CreateRuleSet(ctx context.Context, project string, doc RuleDoc) (domain.RuleSet, error) {
	p, err := s.authorize(ctx, project, auth.RulesWrite)
	if err != nil {
		return domain.RuleSet{}, err
	}
	doc.Name = strings.TrimSpace(doc.Name)
	if doc.Name == "" {
		return domain.RuleSet{}, Invalid("name required")
	}
	if len(doc.Invariants) == 0 || len(doc.EntityTypes) == 0 {
		return domain.RuleSet{}, Invalid("entityTypes and invariants are required")
	}
	var prev []domain.RuleSet
	_, _ = s.Store.List(ctx, storage.KRuleSet, project, storage.ListQuery{Where: map[string]any{"name": doc.Name}, Limit: 10000}, &prev)
	doc.Version = len(prev) + 1
	var v struct {
		Valid  bool     `json:"valid"`
		Errors []string `json:"errors"`
	}
	if err := s.Engine.Call(ctx, "validate_rules", map[string]any{"rules": doc.engineRules()}, &v); err != nil {
		return domain.RuleSet{}, AsError(err)
	}
	// Pipeline-level check: entity type mappings must parse.
	var dry struct{}
	if err := s.Engine.Call(ctx, "pipeline", map[string]any{"rules": doc.engineRules(), "events": []any{}, "cutoff": "2000-01-01T00:00:00Z"}, &dry); err != nil {
		v.Valid = false
		v.Errors = append(v.Errors, AsError(err).Message)
	}
	if len(doc.Catalog) > 0 {
		var cat struct {
			AllowDirect bool `json:"allow_direct_mutation"`
		}
		if err := json.Unmarshal(doc.Catalog, &cat); err != nil {
			v.Valid = false
			v.Errors = append(v.Errors, "catalog: "+err.Error())
		}
	}
	spec, _ := json.Marshal(doc)
	rs := domain.RuleSet{ID: domain.NewID("rs"), ProjectID: project, Name: doc.Name, Version: doc.Version, Spec: spec, Hash: hashJSON(doc.engineRules()), Status: "draft", CreatedBy: p.Subject, CreatedAt: s.Now(), Errors: v.Errors}
	if !v.Valid {
		rs.Status = "invalid"
	}
	if err := s.Store.Create(ctx, storage.KRuleSet, project, rs.ID, rs); err != nil {
		return rs, err
	}
	s.audit(ctx, project, "rules.create", rs.ID, map[string]any{"name": rs.Name, "version": rs.Version, "hash": rs.Hash, "status": rs.Status})
	if !v.Valid {
		return rs, &Error{Code: CodeInvalidInput, Status: 400, Message: "rule set has errors: " + strings.Join(v.Errors, "; ")}
	}
	return rs, nil
}

// ApproveRuleSet requires a reviewer distinct from the author unless self-approval is
// explicitly enabled for local personal mode (recorded in the audit trail).
func (s *Service) ApproveRuleSet(ctx context.Context, project, id string) (domain.RuleSet, error) {
	p, err := s.authorize(ctx, project, auth.RulesApprove)
	if err != nil {
		return domain.RuleSet{}, err
	}
	var rs domain.RuleSet
	self := false
	selfOK, pol, err := s.selfApproval(ctx, project)
	if err != nil {
		return domain.RuleSet{}, err
	}
	err = s.Store.Update(ctx, storage.KRuleSet, project, id, &rs, func() error {
		if rs.Status == "invalid" {
			return Invalid("invalid rule sets cannot be approved")
		}
		if rs.Status == "approved" {
			return nil
		}
		if rs.CreatedBy == p.Subject {
			if !selfOK {
				return Denied("reviewer must differ from the author")
			}
			self = true
		}
		now := s.Now()
		rs.Status, rs.ApprovedBy, rs.ApprovedAt = "approved", p.Subject, &now
		rs.PolicyVersion, rs.PolicyHash = pol.Version, pol.Hash
		return nil
	})
	if err == nil {
		s.audit(ctx, project, "rules.approve", id, map[string]any{"hash": rs.Hash, "self_approved": self, "policy_version": pol.Version, "policy_hash": pol.Hash})
	}
	return rs, err
}

func (s *Service) ListRuleSets(ctx context.Context, project string) ([]domain.RuleSet, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	out := []domain.RuleSet{}
	_, err := s.Store.List(ctx, storage.KRuleSet, project, storage.ListQuery{Limit: 10000}, &out)
	return out, err
}

func (s *Service) GetRuleSet(ctx context.Context, project, id string) (domain.RuleSet, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return domain.RuleSet{}, err
	}
	var rs domain.RuleSet
	return rs, s.Store.Get(ctx, storage.KRuleSet, project, id, &rs)
}

func ruleDoc(rs domain.RuleSet) (RuleDoc, error) {
	var d RuleDoc
	err := json.Unmarshal(rs.Spec, &d)
	return d, err
}

// ---------------------------------------------------------------- crosswalk

func (s *Service) latestCrosswalk(ctx context.Context, project string) (domain.CrosswalkRevision, error) {
	var revs []domain.CrosswalkRevision
	if _, err := s.Store.List(ctx, storage.KCrosswalk, project, storage.ListQuery{Limit: 100000}, &revs); err != nil {
		return domain.CrosswalkRevision{}, err
	}
	best := domain.CrosswalkRevision{Entries: []domain.CrosswalkEntry{}}
	for _, r := range revs {
		if r.Revision > best.Revision {
			best = r
		}
	}
	return best, nil
}

func (s *Service) GetCrosswalk(ctx context.Context, project string) (domain.CrosswalkRevision, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return domain.CrosswalkRevision{}, err
	}
	return s.latestCrosswalk(ctx, project)
}

// AddCrosswalk appends a new revision (previous revisions stay immutable for replay).
func (s *Service) AddCrosswalk(ctx context.Context, project string, entries []domain.CrosswalkEntry, replace bool, reason string) (domain.CrosswalkRevision, error) {
	p, err := s.authorize(ctx, project, auth.MatchReview)
	if err != nil {
		return domain.CrosswalkRevision{}, err
	}
	for i, e := range entries {
		if e.Source == "" || e.ExternalID == "" || e.LogicalID == "" {
			return domain.CrosswalkRevision{}, Invalid("entry %d: source, externalId and logicalId are required", i)
		}
		switch e.Status {
		case "approved", "candidate", "rejected", "retired":
		case "":
			entries[i].Status = "approved"
		default:
			return domain.CrosswalkRevision{}, Invalid("entry %d: status must be approved|candidate|rejected|retired", i)
		}
	}
	cur, err := s.latestCrosswalk(ctx, project)
	if err != nil {
		return domain.CrosswalkRevision{}, err
	}
	merged := entries
	if !replace {
		key := func(e domain.CrosswalkEntry) string {
			return e.Source + "\x1f" + e.Namespace + "\x1f" + e.ExternalID + "\x1f" + e.ValidFrom
		}
		idx := map[string]int{}
		merged = append([]domain.CrosswalkEntry{}, cur.Entries...)
		for i, e := range merged {
			idx[key(e)] = i
		}
		for _, e := range entries {
			if i, ok := idx[key(e)]; ok {
				merged[i] = e
			} else {
				merged = append(merged, e)
			}
		}
	}
	sort.SliceStable(merged, func(i, j int) bool {
		a, b := merged[i], merged[j]
		return a.Source+a.ExternalID+a.ValidFrom < b.Source+b.ExternalID+b.ValidFrom
	})
	rev := domain.CrosswalkRevision{ID: domain.NewID("xw"), ProjectID: project, Revision: cur.Revision + 1, Parent: cur.Revision, Entries: merged, CreatedBy: p.Subject, CreatedAt: s.Now(), Reason: reason}
	if err := s.Store.Create(ctx, storage.KCrosswalk, project, rev.ID, rev); err != nil {
		return rev, err
	}
	s.audit(ctx, project, "crosswalk.revise", rev.ID, map[string]any{"revision": rev.Revision, "entries": len(entries), "reason": reason})
	return rev, nil
}

// ---------------------------------------------------------------- match candidates

func (s *Service) ListCandidates(ctx context.Context, project, decision string) ([]domain.MatchCandidate, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return nil, err
	}
	q := storage.ListQuery{Limit: 10000}
	if decision != "" {
		q.Where = map[string]any{"decision": decision}
	}
	out := []domain.MatchCandidate{}
	_, err := s.Store.List(ctx, storage.KCandidate, project, q, &out)
	return out, err
}

// ReviewCandidate records a human decision. Fuzzy scores are never decisive: acceptance
// writes an approved crosswalk entry in a new revision.
func (s *Service) ReviewCandidate(ctx context.Context, project, id, decision string) (domain.MatchCandidate, error) {
	p, err := s.authorize(ctx, project, auth.MatchReview)
	if err != nil {
		return domain.MatchCandidate{}, err
	}
	if decision != "accept" && decision != "reject" {
		return domain.MatchCandidate{}, Invalid("decision must be accept or reject")
	}
	var c domain.MatchCandidate
	err = s.Store.Update(ctx, storage.KCandidate, project, id, &c, func() error {
		if c.Decision != "pending" && c.Decision != decision+"ed" {
			return Conflict("candidate already %s", c.Decision)
		}
		c.Decision, c.ReviewedBy = decision+"ed", p.Subject
		return nil
	})
	if err != nil {
		return c, err
	}
	if decision == "accept" {
		if _, err := s.AddCrosswalk(ctx, project, []domain.CrosswalkEntry{{Source: c.Source, ExternalID: c.ExternalID, LogicalID: c.LogicalID, Status: "approved", ReviewID: c.ID, Confidence: "reviewed"}}, false, "match candidate review "+c.ID); err != nil {
			return c, err
		}
	}
	s.audit(ctx, project, "match.review", id, map[string]string{"decision": decision})
	return c, nil
}
