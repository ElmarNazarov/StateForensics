package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

func (s *Server) respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, status, v)
}

type page[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next,omitempty"`
}

// body decodes JSON into a fresh T, writing the error response itself on failure.
func body[T any](s *Server, w http.ResponseWriter, r *http.Request) (T, bool) {
	var v T
	if err := s.decode(w, r, &v); err != nil {
		s.fail(w, r, err)
		return v, false
	}
	return v, true
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.CreateProject](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.CreateProject(r.Context(), in)
	s.respond(w, r, 201, v, err)
}
func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.Project) string { return x.ID }, func() ([]domain.Project, error) { return s.Svc.ListProjects(r.Context()) })
}
func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetProject(r.Context(), pp(r, "project"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	err := s.Svc.DeleteProject(r.Context(), pp(r, "project"))
	s.respond(w, r, 200, map[string]bool{"deleted": err == nil}, err)
}

type aiReq struct {
	Enabled  bool   `json:"enabled"`
	Provider string `json:"provider"`
}

func (s *Server) setAI(w http.ResponseWriter, r *http.Request) {
	in, ok := body[aiReq](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.SetAI(r.Context(), pp(r, "project"), in.Enabled, in.Provider)
	s.respond(w, r, 200, v, err)
}
func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.Membership) string { return x.Subject }, func() ([]domain.Membership, error) { return s.Svc.ListMembers(r.Context(), pp(r, "project")) })
}

type memberReq struct {
	Subject string      `json:"subject"`
	Role    domain.Role `json:"role"`
}

func (s *Server) addMember(w http.ResponseWriter, r *http.Request) {
	in, ok := body[memberReq](s, w, r)
	if !ok {
		return
	}
	err := s.Svc.AddMember(r.Context(), pp(r, "project"), in.Subject, in.Role)
	s.respond(w, r, 201, in, err)
}
func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	err := s.Svc.RemoveMember(r.Context(), pp(r, "project"), pp(r, "subject"))
	s.respond(w, r, 200, map[string]bool{"removed": err == nil}, err)
}

const auditPageLimit = 500

// audit pages the hash chain in sequence order. ?after=<seq> is still accepted for callers
// that page by sequence number; "next" is an opaque cursor like every other list.
func (s *Server) audit(w http.ResponseWriter, r *http.Request) {
	p, err := pageParams(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// The audit chain keeps its historical page size; the store caps a read at 1000 rows.
	p.limit = min(p.limit, auditPageLimit)
	var after int64
	if p.after != "" {
		after, _ = strconv.ParseInt(p.after, 10, 64)
	} else if v := r.URL.Query().Get("after"); v != "" {
		if after, err = strconv.ParseInt(v, 10, 64); err != nil || after < 0 {
			s.fail(w, r, service.Invalid("after must be a non-negative sequence number"))
			return
		}
	}
	v, err := s.Svc.Audit(r.Context(), pp(r, "project"), after, p.limit+1)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := page[domain.AuditEvent]{Items: v}
	if out.Items == nil {
		out.Items = []domain.AuditEvent{}
	}
	if len(v) > p.limit {
		out.Items = v[:p.limit]
		out.Next = p.next(strconv.FormatInt(out.Items[p.limit-1].Seq, 10))
	}
	writeJSON(w, 200, out)
}
func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.Job) string { return x.ID }, func() ([]domain.Job, error) { return s.Svc.ListJobs(r.Context(), pp(r, "project")) })
}

// ---------------------------------------------------------------- sources

func (s *Server) createSource(w http.ResponseWriter, r *http.Request) {
	in, ok := body[domain.SourceSpec](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.CreateSource(r.Context(), pp(r, "project"), in)
	s.respond(w, r, 201, v, err)
}
func (s *Server) listSources(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.Source) string { return x.ID }, func() ([]domain.Source, error) { return s.Svc.ListSources(r.Context(), pp(r, "project")) })
}
func (s *Server) getSource(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetSource(r.Context(), pp(r, "project"), pp(r, "source"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) validateSource(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.ValidateSource(r.Context(), pp(r, "project"), pp(r, "source"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) approveSource(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.ApproveSource(r.Context(), pp(r, "project"), pp(r, "source"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) revokeSource(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.RevokeSource(r.Context(), pp(r, "project"), pp(r, "source"))
	s.respond(w, r, 200, v, err)
}

type snapshotReq struct {
	MaxPages int `json:"max_pages"`
}

func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) {
	in, ok := body[snapshotReq](s, w, r)
	if !ok {
		return
	}
	project, src := pp(r, "project"), pp(r, "source")
	if err := s.Svc.Authz.Authorize(r.Context(), auth.From(r.Context()), project, auth.SourceIngest); err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := s.Svc.GetSource(r.Context(), project, src); err != nil {
		s.fail(w, r, err)
		return
	}
	v, err := s.Svc.Jobs.Submit(r.Context(), project, "ingest", map[string]any{"source_id": src, "max_pages": in.MaxPages}, r.Header.Get("Idempotency-Key"))
	s.respond(w, r, 202, v, err)
}
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	state := map[string]string{"start": domain.SrcStreaming, "pause": domain.SrcPaused, "stop": domain.SrcStopped}[pp(r, "action")]
	if state == "" {
		s.fail(w, r, service.NotFound())
		return
	}
	v, err := s.Svc.SetSourceState(r.Context(), pp(r, "project"), pp(r, "source"), state)
	s.respond(w, r, 200, v, err)
}
func (s *Server) checkpoints(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.Checkpoint) string { return x.ID }, func() ([]domain.Checkpoint, error) {
		return s.Svc.ListCheckpoints(r.Context(), pp(r, "project"), pp(r, "source"))
	})
}
func (s *Server) gaps(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.Gap) string { return x.ID }, func() ([]domain.Gap, error) { return s.Svc.ListGaps(r.Context(), pp(r, "project"), pp(r, "source")) })
}
func (s *Server) quarantine(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.QuarantineRecord) string { return x.ID }, func() ([]domain.QuarantineRecord, error) {
		return s.Svc.ListQuarantine(r.Context(), pp(r, "project"), pp(r, "source"))
	})
}
func (s *Server) quarantineRaw(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetQuarantineRaw(r.Context(), pp(r, "project"), pp(r, "source"), pp(r, "record"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) reprocessQuarantine(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.ReprocessRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ReprocessQuarantine(r.Context(), pp(r, "project"), pp(r, "source"), in)
	s.respond(w, r, 200, v, err)
}
func (s *Server) sourceProfile(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetSourceProfile(r.Context(), pp(r, "project"), pp(r, "source"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) schemaVersions(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.SchemaVersion) string { return x.ID }, func() ([]domain.SchemaVersion, error) {
		return s.Svc.ListSchemaVersions(r.Context(), pp(r, "project"), pp(r, "source"))
	})
}
func (s *Server) listRevisions(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.SourceRevision) string { return x.ID }, func() ([]domain.SourceRevision, error) {
		return s.Svc.ListSourceRevisions(r.Context(), pp(r, "project"), pp(r, "source"))
	})
}
func (s *Server) proposeRevision(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.ProposeRevision](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ProposeSourceRevision(r.Context(), pp(r, "project"), pp(r, "source"), in)
	s.respond(w, r, 201, v, err)
}
func (s *Server) approveRevision(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.ApproveSourceRevision(r.Context(), pp(r, "project"), pp(r, "source"), pp(r, "revision"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) getLimits(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetProjectLimits(r.Context(), pp(r, "project"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) setLimits(w http.ResponseWriter, r *http.Request) {
	in, ok := body[domain.ProjectLimits](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.SetProjectLimits(r.Context(), pp(r, "project"), in)
	s.respond(w, r, 200, v, err)
}
func (s *Server) batches(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.IngestBatch) string { return x.ID }, func() ([]domain.IngestBatch, error) {
		return s.Svc.ListBatches(r.Context(), pp(r, "project"), pp(r, "source"))
	})
}

type noteReq struct {
	Note string `json:"note"`
}

func (s *Server) resolveGap(w http.ResponseWriter, r *http.Request) {
	in, ok := body[noteReq](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ResolveGap(r.Context(), pp(r, "project"), pp(r, "gap"), in.Note)
	s.respond(w, r, 200, v, err)
}

func (s *Server) attestGap(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.GapAttestRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.AttestGap(r.Context(), pp(r, "project"), pp(r, "gap"), in)
	s.respond(w, r, 200, v, err)
}

func (s *Server) approveGapAttestation(w http.ResponseWriter, r *http.Request) {
	in, ok := body[noteReq](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ApproveGapAttestation(r.Context(), pp(r, "project"), pp(r, "gap"), in.Note)
	s.respond(w, r, 200, v, err)
}

func (s *Server) resetCheckpoint(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.CheckpointResetRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ResetCheckpoint(r.Context(), pp(r, "project"), pp(r, "source"), in)
	s.respond(w, r, 200, v, err)
}

func (s *Server) webhook(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		s.fail(w, r, &service.Error{Code: service.CodeResourceLimit, Status: 413, Message: "payload too large"})
		return
	}
	n, err := s.Svc.ReceiveWebhook(r.Context(), pp(r, "project"), pp(r, "source"), r.Header.Get("X-SF-Signature"), r.Header.Get("X-SF-Nonce"), b)
	s.respond(w, r, 202, map[string]int{"accepted": n}, err)
}

// ---------------------------------------------------------------- rules / identity

func (s *Server) createRuleSet(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.RuleDoc](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.CreateRuleSet(r.Context(), pp(r, "project"), in)
	s.respond(w, r, 201, v, err)
}
func (s *Server) listRuleSets(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.RuleSet) string { return x.ID }, func() ([]domain.RuleSet, error) { return s.Svc.ListRuleSets(r.Context(), pp(r, "project")) })
}
func (s *Server) getRuleSet(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetRuleSet(r.Context(), pp(r, "project"), pp(r, "ruleset"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) approveRuleSet(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.ApproveRuleSet(r.Context(), pp(r, "project"), pp(r, "ruleset"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) getCrosswalk(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetCrosswalk(r.Context(), pp(r, "project"))
	s.respond(w, r, 200, v, err)
}

type crosswalkReq struct {
	Entries []domain.CrosswalkEntry `json:"entries"`
	Replace bool                    `json:"replace"`
	Reason  string                  `json:"reason"`
}

func (s *Server) addCrosswalk(w http.ResponseWriter, r *http.Request) {
	in, ok := body[crosswalkReq](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.AddCrosswalk(r.Context(), pp(r, "project"), in.Entries, in.Replace, in.Reason)
	s.respond(w, r, 201, v, err)
}
func (s *Server) listCandidates(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.MatchCandidate) string { return x.ID }, func() ([]domain.MatchCandidate, error) {
		return s.Svc.ListCandidates(r.Context(), pp(r, "project"), r.URL.Query().Get("decision"))
	})
}

type decisionReq struct {
	Decision string `json:"decision"`
}

func (s *Server) reviewCandidate(w http.ResponseWriter, r *http.Request) {
	in, ok := body[decisionReq](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ReviewCandidate(r.Context(), pp(r, "project"), pp(r, "candidate"), in.Decision)
	s.respond(w, r, 200, v, err)
}

// ---------------------------------------------------------------- reconciliation / findings

func (s *Server) startReconciliation(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.ReconcileRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.StartReconciliation(r.Context(), pp(r, "project"), in, r.Header.Get("Idempotency-Key"))
	s.respond(w, r, 202, v, err)
}
func (s *Server) listReconciliations(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.Reconciliation) string { return x.ID }, func() ([]domain.Reconciliation, error) {
		return s.Svc.ListReconciliations(r.Context(), pp(r, "project"))
	})
}
func (s *Server) getReconciliation(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetReconciliation(r.Context(), pp(r, "project"), pp(r, "rec"))
	s.respond(w, r, 200, v, err)
}
func findingFilter(r *http.Request, p pageReq) service.FindingFilter {
	q := r.URL.Query()
	return service.FindingFilter{ReconciliationID: q.Get("reconciliation_id"), Category: q.Get("category"), RuleID: q.Get("rule_id"),
		Status: q.Get("status"), Source: q.Get("source"), Cutoff: q.Get("cutoff"),
		IncludeSuperseded: q.Get("include_superseded") == "true", After: p.after, Limit: p.limit}
}

// findings pages through the service's own keyset listing (filters are applied while
// scanning, so a page is filled from matching rows only).
func (s *Server) findings(w http.ResponseWriter, r *http.Request, rec string) {
	p, err := pageParams(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f := findingFilter(r, p)
	if rec != "" {
		f.ReconciliationID = rec
	}
	v, last, err := s.Svc.ListFindings(r.Context(), pp(r, "project"), f)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := page[domain.FindingRecord]{Items: v}
	if last != "" {
		out.Next = p.next(last)
	}
	writeJSON(w, 200, out)
}
func (s *Server) recFindings(w http.ResponseWriter, r *http.Request)  { s.findings(w, r, pp(r, "rec")) }
func (s *Server) listFindings(w http.ResponseWriter, r *http.Request) { s.findings(w, r, "") }
func (s *Server) coverage(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.Coverage(r.Context(), pp(r, "project"), pp(r, "rec"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) recEvents(w http.ResponseWriter, r *http.Request) {
	rec, err := s.Svc.GetReconciliation(r.Context(), pp(r, "project"), pp(r, "rec"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.sse(w, r, rec.JobID)
}
func (s *Server) cancelRec(w http.ResponseWriter, r *http.Request) {
	rec, err := s.Svc.GetReconciliation(r.Context(), pp(r, "project"), pp(r, "rec"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v, err := s.Svc.CancelJob(r.Context(), rec.JobID)
	s.respond(w, r, 200, v, err)
}
func (s *Server) getFinding(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetFinding(r.Context(), pp(r, "project"), pp(r, "finding"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) findingPart(part string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		inv, err := s.Svc.LatestInvestigation(r.Context(), pp(r, "project"), pp(r, "finding"))
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var v json.RawMessage
		switch part {
		case "timeline":
			v = inv.Timeline
		case "graph":
			v = inv.Graph
		default:
			v, _ = json.Marshal(map[string]json.RawMessage{"hypotheses": inv.Hypotheses, "rejected_ai": inv.RejectedAI, "impact": inv.Impact, "divergence": inv.Divergence})
		}
		writeJSON(w, 200, v)
	}
}
func (s *Server) investigate(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.InvestigateRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.Investigate(r.Context(), pp(r, "project"), pp(r, "finding"), in)
	s.respond(w, r, 201, v, err)
}

type dispositionReq struct {
	Disposition string `json:"disposition"`
}

func (s *Server) reviewFinding(w http.ResponseWriter, r *http.Request) {
	in, ok := body[dispositionReq](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ReviewFinding(r.Context(), pp(r, "project"), pp(r, "finding"), in.Disposition)
	s.respond(w, r, 200, v, err)
}

// ---------------------------------------------------------------- recovery / bundles

func (s *Server) createPlan(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.CreatePlan(r.Context(), pp(r, "project"), pp(r, "finding"))
	s.respond(w, r, 201, v, err)
}
func (s *Server) exportFinding(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.ExportBundle(r.Context(), pp(r, "project"), service.ExportRequest{FindingID: pp(r, "finding")})
	s.respond(w, r, 201, v, err)
}
func (s *Server) listPlans(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.RecoveryPlan) string { return x.ID }, func() ([]domain.RecoveryPlan, error) { return s.Svc.ListPlans(r.Context(), pp(r, "project")) })
}
func (s *Server) getPlan(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetPlan(r.Context(), pp(r, "project"), pp(r, "plan"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) approvePlan(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.ApprovalRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ApprovePlan(r.Context(), pp(r, "project"), pp(r, "plan"), in)
	s.respond(w, r, 201, v, err)
}
func (s *Server) approveFinding(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.ApprovalRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ApproveFindingExport(r.Context(), pp(r, "project"), pp(r, "finding"), in)
	s.respond(w, r, 201, v, err)
}
func (s *Server) detokenize(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.DetokenizeRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.DetokenizeIdentifiers(r.Context(), pp(r, "project"), in)
	s.respond(w, r, 200, v, err)
}
func (s *Server) rehearse(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.RehearseRequest](s, w, r)
	if !ok {
		return
	}
	in.PlanID = pp(r, "plan")
	v, err := s.Svc.StartRehearsal(r.Context(), pp(r, "project"), in, r.Header.Get("Idempotency-Key"))
	s.respond(w, r, 202, v, err)
}
func (s *Server) trials(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.LabTrial) string { return x.ID }, func() ([]domain.LabTrial, error) {
		return s.Svc.ListTrials(r.Context(), pp(r, "project"), pp(r, "plan"))
	})
}
func (s *Server) effects(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x map[string]any) string { return x["trial_id"].(string) }, func() ([]map[string]any, error) {
		v, err := s.Svc.ListTrials(r.Context(), pp(r, "project"), pp(r, "plan"))
		out := []map[string]any{}
		for _, t := range v {
			out = append(out, map[string]any{"trial_id": t.ID, "mode": t.Mode, "profile": t.Profile, "verdict": t.Verdict, "effects": t.Effects})
		}
		return out, err
	})
}
func (s *Server) planManifest(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.PlanManifest(r.Context(), pp(r, "project"), pp(r, "plan"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) approveExperiment(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.ExperimentApprovalRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ApproveExperiment(r.Context(), pp(r, "project"), pp(r, "finding"), in)
	s.respond(w, r, 201, v, err)
}
func (s *Server) startExperiment(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.ExperimentRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.StartExperiment(r.Context(), pp(r, "project"), pp(r, "finding"), in, r.Header.Get("Idempotency-Key"))
	s.respond(w, r, 202, v, err)
}
func (s *Server) listExperiments(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.Experiment) string { return x.ID }, func() ([]domain.Experiment, error) {
		return s.Svc.ListExperiments(r.Context(), pp(r, "project"), pp(r, "finding"))
	})
}
func (s *Server) exportPlan(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.ExportBundle(r.Context(), pp(r, "project"), service.ExportRequest{PlanID: pp(r, "plan")})
	s.respond(w, r, 201, v, err)
}
func (s *Server) verifyCurrent(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.VerifyCurrentState(r.Context(), pp(r, "project"), pp(r, "plan"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) getBundle(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetBundle(r.Context(), pp(r, "project"), pp(r, "bundle"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) downloadBundle(w http.ResponseWriter, r *http.Request) {
	z, b, err := s.Svc.DownloadBundle(r.Context(), pp(r, "project"), pp(r, "bundle"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, b.CaseID))
	w.Header().Set("X-SF-Artifact-Digest", b.ArtifactRef)
	_, _ = w.Write(z)
}
func (s *Server) replayStored(w http.ResponseWriter, r *http.Request) {
	z, _, err := s.Svc.DownloadBundle(r.Context(), pp(r, "project"), pp(r, "bundle"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v, err := s.Svc.Replay(r.Context(), z, nil)
	s.respond(w, r, 200, v, err)
}
func (s *Server) replay(w http.ResponseWriter, r *http.Request) {
	z, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<20))
	if err != nil {
		s.fail(w, r, &service.Error{Code: service.CodeResourceLimit, Status: 413, Message: "bundle too large"})
		return
	}
	var trusted []string
	if k := r.URL.Query().Get("trusted_key"); k != "" {
		trusted = append(trusted, k)
	}
	v, err := s.Svc.ReplayUpload(r.Context(), z, trusted)
	s.respond(w, r, 200, v, err)
}

// ---------------------------------------------------------------- schedules / jobs

func (s *Server) createSchedule(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.ScheduleRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.CreateSchedule(r.Context(), pp(r, "project"), in)
	s.respond(w, r, 201, v, err)
}
func (s *Server) listSchedules(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.Schedule) string { return x.ID }, func() ([]domain.Schedule, error) { return s.Svc.ListSchedules(r.Context(), pp(r, "project")) })
}
func (s *Server) approveSchedule(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.ApproveSchedule(r.Context(), pp(r, "project"), pp(r, "schedule"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) revokeSchedule(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.RevokeSchedule(r.Context(), pp(r, "project"), pp(r, "schedule"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetJob(r.Context(), pp(r, "job"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.CancelJob(r.Context(), pp(r, "job"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) jobEvents(w http.ResponseWriter, r *http.Request) { s.sse(w, r, pp(r, "job")) }

// sse streams ordered job events; Last-Event-ID resumes after a reconnect. Event payloads
// are typed state messages only (never raw source payloads).
func (s *Server) sse(w http.ResponseWriter, r *http.Request, jobID string) {
	job, err := s.Svc.GetJob(r.Context(), jobID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		s.fail(w, r, service.Invalid("streaming unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	last, _ := strconv.Atoi(r.Header.Get("Last-Event-ID"))
	if v := r.URL.Query().Get("after"); v != "" {
		last, _ = strconv.Atoi(v)
	}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	live := s.liveCheck(r)
	for {
		for _, e := range job.Events {
			if e.Seq <= last {
				continue
			}
			b, _ := json.Marshal(map[string]any{"seq": e.Seq, "type": e.Type, "message": e.Message, "time": e.Time, "job_state": job.State})
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, b)
			last = e.Seq
		}
		fl.Flush()
		switch job.State {
		case domain.JobSucceeded, domain.JobFailed, domain.JobCancelled, domain.JobBlocked:
			fmt.Fprintf(w, "event: end\ndata: {\"job_state\":%q}\n\n", job.State)
			fl.Flush()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
		if !live(ctx) {
			return // the credential was revoked or expired: end the stream
		}
		if job, err = s.Svc.GetJob(ctx, jobID); err != nil {
			return
		}
	}
}

// streamLiveInterval is how often a running stream re-checks its credential.
var streamLiveInterval = 2 * time.Second

// streamContext bounds a Server-Sent Events stream: 30 minutes, and never past the expiry of
// the credential that opened it.
func (s *Server) streamContext(r *http.Request) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(30 * time.Minute)
	if p := auth.From(r.Context()); p != nil && !p.ExpiresAt.IsZero() && p.ExpiresAt.Before(deadline) {
		deadline = p.ExpiresAt
	}
	return context.WithDeadline(r.Context(), deadline)
}

// liveCheck returns a function a stream calls on every poll: it re-checks, at most every
// streamLiveInterval, that the credential that opened the stream is still unrevoked and
// unexpired (revocation is checked on every request, so a stream must not outlive it).
func (s *Server) liveCheck(r *http.Request) func(context.Context) bool {
	p := auth.From(r.Context())
	var last time.Time
	return func(ctx context.Context) bool {
		if time.Since(last) < streamLiveInterval {
			return true
		}
		last = time.Now()
		return auth.Live(ctx, s.Svc.Store, p)
	}
}

// ---------------------------------------------------------------- tokens / plugins / ops

type tokenReq struct {
	Subject  string   `json:"subject"`
	Scopes   []string `json:"scopes"`
	Projects []string `json:"projects"`
	Sources  []string `json:"sources"`
	TTLHours int      `json:"ttl_hours"`
	Reason   string   `json:"reason"`
}

func (s *Server) issueToken(w http.ResponseWriter, r *http.Request) {
	in, ok := body[tokenReq](s, w, r)
	if !ok {
		return
	}
	if in.Subject == "" {
		in.Subject = auth.From(r.Context()).Subject
	}
	tok, t, err := s.Svc.IssueTokenFor(r.Context(), service.TokenRequest{Subject: in.Subject, Scopes: in.Scopes, Projects: in.Projects, Sources: in.Sources,
		TTL: time.Duration(in.TTLHours) * time.Hour, Reason: in.Reason})
	w.Header().Set("Cache-Control", "no-store")
	s.respond(w, r, 201, map[string]any{"token": tok, "id": t.ID, "expires_at": t.ExpiresAt, "scopes": t.Scopes, "projects": t.Projects, "sources": t.Sources}, err)
}

func (s *Server) listPlugins(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.PluginManifest) string { return x.Name + "@" + x.Version }, func() ([]domain.PluginManifest, error) { return s.Svc.ListPlugins(r.Context()) })
}
func (s *Server) registerPlugin(w http.ResponseWriter, r *http.Request) {
	in, ok := body[domain.PluginManifest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.RegisterPlugin(r.Context(), in)
	s.respond(w, r, 201, v, err)
}

type conformanceReq struct {
	ConformanceDigest string `json:"conformance_digest"`
}

func (s *Server) approvePlugin(w http.ResponseWriter, r *http.Request) {
	in, ok := body[conformanceReq](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ApprovePlugin(r.Context(), pp(r, "plugin"), in.ConformanceDigest)
	s.respond(w, r, 200, v, err)
}

func (s *Server) admin(w http.ResponseWriter, r *http.Request) bool {
	if p := auth.From(r.Context()); p == nil || !p.Admin {
		s.fail(w, r, service.Denied("global admin required"))
		return false
	}
	return true
}

func (s *Server) doctor(w http.ResponseWriter, r *http.Request) {
	if !s.admin(w, r) {
		return
	}
	writeJSON(w, 200, s.Svc.Doctor(r.Context()))
}

// connectorHealth and workerPools: a project operator (ops.read) passes ?project=<id>; the
// deployment-wide view (no project) needs a global administrator. The service authorizes.
func (s *Server) connectorHealth(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x map[string]any) string { return fmt.Sprint(x["project"]) + "/" + fmt.Sprint(x["source_id"]) }, func() ([]map[string]any, error) {
		return s.Svc.ConnectorHealth(r.Context(), r.URL.Query().Get("project"))
	})
}
func (s *Server) workerPools(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.WorkerPools(r.Context(), r.URL.Query().Get("project"))
	s.respond(w, r, 200, v, err)
}
func (s *Server) purge(w http.ResponseWriter, r *http.Request) {
	if !s.admin(w, r) {
		return
	}
	writeJSON(w, 200, s.Svc.PurgeExpired(r.Context()))
}
func (s *Server) backup(w http.ResponseWriter, r *http.Request) {
	if !s.admin(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := s.Svc.Backup(r.Context(), w); err != nil {
		s.Log.Error("backup failed", "err", err)
	}
}

// auditVerify reports the integrity of the audit trail: hash chain, retention checkpoint and
// signed head anchors (status verified, unanchored, tampered or key_unavailable).
func (s *Server) auditVerify(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.VerifyAuditNow(r.Context())
	s.respond(w, r, 200, v, err)
}

// auditAnchor signs the current audit chain head with the deployment key now.
func (s *Server) auditAnchor(w http.ResponseWriter, r *http.Request) {
	a, err := s.Svc.AnchorAuditNow(r.Context())
	s.respond(w, r, 200, a, err)
}
func (s *Server) restore(w http.ResponseWriter, r *http.Request) {
	err := s.Svc.Restore(r.Context(), http.MaxBytesReader(w, r.Body, 4<<30))
	s.respond(w, r, 200, map[string]bool{"restored": err == nil}, err)
}
