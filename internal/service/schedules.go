package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Schedules (SF-FR-37, scenario S10): a workspace rule schedule runs reconciliation over
// already-ingested ledger data on an interval, within a run budget. It is created by a
// member who may run reconciliations, approved by a different member who may approve
// schedules, and signed with a deployment HMAC key. Runs execute as a scoped service
// principal (svc:schedule:<id>, this project only, reconcile scope only) that holds no source
// credentials, so a schedule can never read a source or write anywhere: there is no implicit
// credential. Each run produces a sanitized, pull-based alert (alerts.go).

type ScheduleRequest struct {
	RuleSetID       string `json:"ruleset_id"`
	IntervalSeconds int    `json:"interval_seconds"`
	BudgetRuns      int    `json:"budget_runs"`
	AlertWebhook    string `json:"alert_webhook,omitempty"`
}

// Skip/suspend reasons are fixed codes: they appear in the audit trail and in alerts, which
// must never carry free text derived from data.
const (
	reasonSignatureInvalid  = "signature_invalid"
	reasonRuleSetUnapproved = "rule_set_not_approved"
	reasonRuleSetChanged    = "rule_set_changed"
	reasonRuleSetUnreadable = "rule_set_unreadable"
	reasonSourceUnavailable = "source_unavailable"
	reasonSourceRevoked     = "source_revoked"
	reasonCreatorNoRun      = "creator_lacks_reconcile_run"
	reasonApproverNoApprove = "approver_lacks_schedule_approve"
	// The project policy no longer permits the creator to have approved their own schedule.
	reasonSelfApprovalWithdrawn = "self_approval_withdrawn"
	reasonScheduleRevoked       = "schedule_revoked"
	reasonScheduleSuspended     = "schedule_suspended"
	reasonScheduleUnknown       = "schedule_not_found"
)

func (s *Service) CreateSchedule(ctx context.Context, project string, req ScheduleRequest) (domain.Schedule, error) {
	p, err := s.authorize(ctx, project, auth.ScheduleWrite)
	if err != nil {
		return domain.Schedule{}, err
	}
	if req.IntervalSeconds < 60 || req.IntervalSeconds > 31*24*3600 {
		return domain.Schedule{}, Invalid("interval_seconds must be between 60 and 2678400")
	}
	if req.BudgetRuns <= 0 || req.BudgetRuns > 100000 {
		return domain.Schedule{}, Invalid("budget_runs must be 1..100000")
	}
	if req.AlertWebhook != "" {
		// Outbound delivery is deliberately absent (ADR-0003): results are pull-based alerts
		// (GET /alerts, SSE, sf_schedule_alerts_total) that the operator's own Alertmanager
		// turns into notifications. Accepting the field would silently drop alerts.
		return domain.Schedule{}, errf(CodeUnsupported, 400, "alert_webhook is not supported: StateForensics sends no outbound messages; read sanitized results from GET /v1/projects/{project}/alerts, its SSE stream or the sf_schedule_alerts_total metric (ADR-0003)")
	}
	rs, err := s.approvedRuleSet(ctx, project, req.RuleSetID)
	if err != nil {
		return domain.Schedule{}, err
	}
	sc := domain.Schedule{ID: domain.NewID("sch"), ProjectID: project, RuleSetID: rs.ID, IntervalSeconds: req.IntervalSeconds, BudgetRuns: req.BudgetRuns, AlertWebhook: req.AlertWebhook,
		NextRun: s.Now().Add(time.Duration(req.IntervalSeconds) * time.Second), CreatedBy: p.Subject, CreatedAt: s.Now()}
	sc.RunAs = schedulePrincipalName(sc.ID)
	if err := s.Store.Create(ctx, storage.KSchedule, project, sc.ID, sc); err != nil {
		return sc, err
	}
	s.audit(ctx, project, "schedule.create", sc.ID, req)
	return sc, nil
}

// approvedRuleSet loads a rule set and refuses one that has not passed four-eyes review:
// a schedule must never run rules that StartReconciliation would refuse.
func (s *Service) approvedRuleSet(ctx context.Context, project, id string) (domain.RuleSet, error) {
	var rs domain.RuleSet
	if err := s.Store.Get(ctx, storage.KRuleSet, project, id, &rs); err != nil {
		return rs, err
	}
	if rs.Status != "approved" {
		return rs, &Error{Code: CodeApprovalRequired, Status: 403, Message: "rule set must be approved before it can be scheduled"}
	}
	return rs, nil
}

func schedulePrincipalName(id string) string { return "svc:schedule:" + id }

// schedulePrincipal is the identity a scheduled run executes as: bound to the schedule's
// project, reconcile scope only, no source credentials and no membership of its own.
func schedulePrincipal(sc domain.Schedule) *auth.Principal {
	return &auth.Principal{Subject: schedulePrincipalName(sc.ID), Kind: "service", Scopes: []string{"reconcile"}, Projects: []string{sc.ProjectID}}
}

// ---------------------------------------------------------------- signature

const scheduleSigPrefix = "hmac-sha256:"

// scheduleKey loads the HMAC key that signs schedules, in this order: SF_SCHEDULE_SIGNING_KEY
// (Cfg.ScheduleKey); a key derived from the deployment signing key SF_BUNDLE_SIGNING_KEY
// (Cfg.SigningKey, already shared by every replica, see the Helm chart); or a random key
// generated once under DataDir/keys (shared by replicas on one data volume). A store writer
// without the key cannot forge or re-sign a schedule.
func (s *Service) scheduleKey() ([]byte, error) {
	s.schedKeyMu.Lock()
	defer s.schedKeyMu.Unlock()
	if s.schedKey != nil {
		return s.schedKey, nil
	}
	if s.Cfg.ScheduleKey != "" {
		k, err := base64.StdEncoding.DecodeString(s.Cfg.ScheduleKey)
		if err != nil || len(k) < 32 {
			return nil, errors.New("SF_SCHEDULE_SIGNING_KEY must be a base64 key of at least 32 bytes")
		}
		s.schedKey = k
		return k, nil
	}
	if s.Cfg.SigningKey != "" {
		seed, err := base64.StdEncoding.DecodeString(s.Cfg.SigningKey)
		if err != nil || len(seed) < 32 {
			return nil, errors.New("SF_BUNDLE_SIGNING_KEY must be a base64 32-byte seed; generate a pair with `stateforensics keygen`")
		}
		mac := hmac.New(sha256.New, seed)
		mac.Write([]byte("sf-schedule-signing/v1"))
		s.schedKey = mac.Sum(nil)
		return s.schedKey, nil
	}
	if s.Cfg.DataDir == "" {
		return nil, errors.New("no schedule signing key: set SF_SCHEDULE_SIGNING_KEY or a data directory")
	}
	k, err := loadOrCreateKeyFile(filepath.Join(s.Cfg.DataDir, "keys", "schedule-signing.key"))
	if err != nil {
		return nil, err
	}
	s.schedKey = k
	return k, nil
}

// loadOrCreateKeyFile reads a base64 key file or publishes a new random one with an exclusive
// link of a complete temporary file, so concurrent starters agree on one key.
func loadOrCreateKeyFile(p string) ([]byte, error) {
	read := func() ([]byte, error) {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		k, err := base64.StdEncoding.DecodeString(string(trimNL(b)))
		if err != nil || len(k) < 32 {
			return nil, fmt.Errorf("key file %s is unreadable or too short", p)
		}
		return k, nil
	}
	if k, err := read(); err == nil {
		return k, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".key-*.tmp")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		tmp.Close()
		return nil, err
	}
	if _, err := tmp.WriteString(base64.StdEncoding.EncodeToString(raw) + "\n"); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Link(tmp.Name(), p); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("publish key %s: %w", p, err)
	}
	return read()
}

func trimNL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}

// scheduleSig is the keyed signature over everything that decides what a schedule runs and
// under whose authority: id, project, rule set and its pinned content hash, interval, budget,
// creator, approver and run-as principal.
func (s *Service) scheduleSig(sc domain.Schedule) (string, error) {
	key, err := s.scheduleKey()
	if err != nil {
		return "", err
	}
	payload, _ := json.Marshal([]any{"sf-schedule/v1", sc.ID, sc.ProjectID, sc.RuleSetID, sc.RuleHash, sc.IntervalSeconds, sc.BudgetRuns, sc.AlertWebhook, sc.CreatedBy, sc.ApprovedBy, sc.RunAs})
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	return scheduleSigPrefix + hex.EncodeToString(mac.Sum(nil)), nil
}

func (s *Service) scheduleSigValid(sc domain.Schedule) bool {
	want, err := s.scheduleSig(sc)
	return err == nil && sc.Signature != "" && hmac.Equal([]byte(want), []byte(sc.Signature))
}

// ---------------------------------------------------------------- approve / revoke

// ApproveSchedule signs the schedule; only approved, unrevoked, unsuspended schedules with a
// valid signature and budget run. Approving a suspended schedule resumes it once every
// source its rule set reads is approved again.
func (s *Service) ApproveSchedule(ctx context.Context, project, id string) (domain.Schedule, error) {
	p, err := s.authorize(ctx, project, auth.ScheduleApprove)
	if err != nil {
		return domain.Schedule{}, err
	}
	var sc domain.Schedule
	if err := s.Store.Get(ctx, storage.KSchedule, project, id, &sc); err != nil {
		return sc, err
	}
	rs, err := s.approvedRuleSet(ctx, project, sc.RuleSetID)
	if err != nil {
		return sc, err
	}
	if reason := s.scheduleSourcesProblem(ctx, project, rs); reason != "" {
		return sc, &Error{Code: CodeApprovalRequired, Status: 403, Message: "every source the rule set reads must be approved and not revoked (" + reason + ")"}
	}
	if _, err := s.scheduleKey(); err != nil {
		return sc, err
	}
	selfOK, pol, err := s.selfApproval(ctx, project)
	if err != nil {
		return sc, err
	}
	err = s.Store.Update(ctx, storage.KSchedule, project, id, &sc, func() error {
		if sc.CreatedBy == p.Subject && !selfOK {
			return Denied("schedule approver must differ from its creator")
		}
		if sc.Revoked {
			return Conflict("schedule revoked")
		}
		now := s.Now()
		sc.Approved, sc.ApprovedBy, sc.ApprovedAt, sc.RuleHash = true, p.Subject, &now, rs.Hash
		sc.RunAs = schedulePrincipalName(sc.ID)
		sc.PolicyVersion, sc.PolicyHash = pol.Version, pol.Hash
		sc.Suspended, sc.SuspendedReason, sc.SuspendedAt = false, "", nil
		sig, err := s.scheduleSig(sc)
		if err != nil {
			return err
		}
		sc.Signature = sig
		return nil
	})
	if err == nil {
		s.audit(ctx, project, "schedule.approve", id, map[string]any{"signature": sc.Signature, "rule_hash": sc.RuleHash, "run_as": sc.RunAs,
			"policy_version": pol.Version, "policy_hash": pol.Hash})
	}
	return sc, err
}

// RevokeSchedule stops a schedule for good and cancels the reconciliations it already queued
// (a running one observes the cancellation at its next heartbeat).
func (s *Service) RevokeSchedule(ctx context.Context, project, id string) (domain.Schedule, error) {
	p, err := s.authorize(ctx, project, auth.ScheduleWrite)
	if err != nil {
		return domain.Schedule{}, err
	}
	var sc domain.Schedule
	err = s.Store.Update(ctx, storage.KSchedule, project, id, &sc, func() error {
		if !sc.Revoked {
			now := s.Now()
			sc.Revoked, sc.RevokedBy, sc.RevokedAt = true, p.Subject, &now
		}
		return nil
	})
	if err != nil {
		return sc, err
	}
	n := s.cancelScheduleJobs(ctx, project, id, reasonScheduleRevoked)
	s.audit(ctx, project, "schedule.revoke", id, map[string]int{"cancelled_jobs": n})
	return sc, nil
}

func (s *Service) ListSchedules(ctx context.Context, project string) ([]domain.Schedule, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	out := []domain.Schedule{}
	return out, listAll(ctx, s.Store, storage.KSchedule, project, nil, &out)
}

// cancelScheduleJobs cancels the queued and running reconcile jobs a schedule submitted.
// Callers have already authorized the revocation that requires it.
func (s *Service) cancelScheduleJobs(ctx context.Context, project, scheduleID, reason string) int {
	var jobs []domain.Job
	if err := listAll(ctx, s.Store, storage.KJob, storage.GlobalProject, map[string]any{"project_id": project, "kind": "reconcile"}, &jobs); err != nil {
		return 0
	}
	n := 0
	for _, j := range jobs {
		if j.State != domain.JobQueued && j.State != domain.JobRunning {
			continue
		}
		var in ReconcileRequest
		if json.Unmarshal(j.Input, &in) != nil || in.ScheduleID != scheduleID {
			continue
		}
		var job domain.Job
		changed := false
		_ = s.Store.Update(ctx, storage.KJob, storage.GlobalProject, j.ID, &job, func() error {
			if job.State != domain.JobQueued && job.State != domain.JobRunning {
				return nil
			}
			if !job.CancelRequested {
				job.CancelRequested = true
				job.Events = append(job.Events, domain.JobEvent{Seq: len(job.Events) + 1, Time: s.Now(), Type: "cancel", Message: "cancelled: " + reason})
			}
			if job.State == domain.JobQueued {
				job.State, job.Error, job.ErrorCode = domain.JobCancelled, "cancelled: "+reason, CodeInconclusive
				job.Events = append(job.Events, domain.JobEvent{Seq: len(job.Events) + 1, Time: s.Now(), Type: "state", Message: domain.JobCancelled})
			}
			job.UpdatedAt = s.Now()
			changed = true
			return nil
		})
		if !changed {
			continue
		}
		s.Jobs.mu.Lock()
		if c, ok := s.Jobs.cancels[j.ID]; ok {
			c()
		}
		s.Jobs.mu.Unlock()
		s.audit(ctx, project, "job.cancel", j.ID, map[string]string{"reason": reason, "schedule_id": scheduleID})
		n++
	}
	return n
}

// suspendSchedulesForSource suspends every schedule whose rule set reads the source and
// cancels their queued runs: revoking a source (its credentials) stops dependent schedules
// instead of letting them spend budget on runs over a source that is gone. Approving the
// schedule again resumes it.
func (s *Service) suspendSchedulesForSource(ctx context.Context, project, sourceName, reason string) int {
	var all []domain.Schedule
	if err := listAll(ctx, s.Store, storage.KSchedule, project, map[string]any{"revoked": false}, &all); err != nil {
		return 0
	}
	n := 0
	for _, sc := range all {
		var rs domain.RuleSet
		if s.Store.Get(ctx, storage.KRuleSet, project, sc.RuleSetID, &rs) != nil {
			continue
		}
		names, err := ruleSetSources(rs)
		if err != nil || !contains(names, sourceName) {
			continue
		}
		var cur domain.Schedule
		changed := false
		_ = s.Store.Update(ctx, storage.KSchedule, project, sc.ID, &cur, func() error {
			if cur.Revoked || cur.Suspended {
				return nil
			}
			now := s.Now()
			cur.Suspended, cur.SuspendedReason, cur.SuspendedAt = true, reason, &now
			changed = true
			return nil
		})
		if !changed {
			continue
		}
		jobs := s.cancelScheduleJobs(ctx, project, sc.ID, reason)
		s.audit(ctx, project, "schedule.suspend", sc.ID, map[string]any{"reason": reason, "source": sourceName, "cancelled_jobs": jobs})
		s.recordScheduleAlert(ctx, s.blockedAlert(cur, domain.AlertSuspended, reason))
		n++
	}
	return n
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// ruleSetSources lists the source names a rule set reads (none for a rule set without entity
// types, such as a governance fixture).
func ruleSetSources(rs domain.RuleSet) ([]string, error) {
	if len(rs.Spec) == 0 {
		return nil, nil
	}
	doc, err := ruleDoc(rs)
	if err != nil {
		return nil, err
	}
	if len(doc.EntityTypes) == 0 {
		return nil, nil
	}
	return sourcesOf(doc)
}

// scheduleSourcesProblem returns a reason code when a source the rule set reads is missing,
// unapproved or revoked ("" when every source is usable).
func (s *Service) scheduleSourcesProblem(ctx context.Context, project string, rs domain.RuleSet) string {
	names, err := ruleSetSources(rs)
	if err != nil {
		return reasonRuleSetUnreadable
	}
	for _, n := range names {
		src, err := s.sourceByName(ctx, project, n)
		if err != nil {
			return reasonSourceUnavailable
		}
		if src.Revoked {
			return reasonSourceRevoked
		}
		if !src.Approved {
			return reasonSourceUnavailable
		}
	}
	return ""
}

// ---------------------------------------------------------------- tick

// TickSchedules submits due runs. A schedule never gains credentials: it runs reconciliation
// over already-ingested ledger data as its scoped service principal. Every tick re-checks the
// keyed signature, that the rule set is still approved with the pinned content, that every
// source it reads is still approved, that the creator may still run reconciliations and the
// approver may still approve schedules; otherwise the slot is skipped, audited and alerted.
// The claim re-checks revoked/approved/suspended/signature atomically, so a revocation that
// lands between listing and claiming wins.
func (s *Service) TickSchedules(ctx context.Context) int {
	var all []domain.Schedule
	_ = listAll(ctx, s.Store, storage.KSchedule, "*", map[string]any{"approved": true, "revoked": false}, &all)
	n := 0
	for _, sc := range all {
		if sc.Suspended || sc.NextRun.After(s.Now()) || sc.RunsUsed >= sc.BudgetRuns {
			continue
		}
		if reason := s.scheduleBlocked(ctx, sc); reason != "" {
			// Skip this slot without spending budget; the next check is one interval later.
			var cur domain.Schedule
			skipped := false
			_ = s.Store.Update(ctx, storage.KSchedule, sc.ProjectID, sc.ID, &cur, func() error {
				if cur.Revoked || cur.NextRun.After(s.Now()) {
					return nil
				}
				cur.NextRun = s.Now().Add(time.Duration(cur.IntervalSeconds) * time.Second)
				skipped = true
				return nil
			})
			if skipped {
				s.audit(ctx, sc.ProjectID, "schedule.skip", sc.ID, map[string]string{"reason": reason})
				s.recordScheduleAlert(ctx, s.blockedAlert(sc, domain.AlertSkipped, reason))
			}
			continue
		}
		if s.beforeScheduleClaim != nil {
			s.beforeScheduleClaim(sc)
		}
		var cur domain.Schedule
		claimed := false
		_ = s.Store.Update(ctx, storage.KSchedule, sc.ProjectID, sc.ID, &cur, func() error {
			if !cur.Approved || cur.Revoked || cur.Suspended || !s.scheduleSigValid(cur) {
				return nil
			}
			if cur.NextRun.After(s.Now()) || cur.RunsUsed >= cur.BudgetRuns {
				return nil
			}
			now := s.Now()
			cur.RunsUsed++
			cur.LastRun = &now
			cur.NextRun = now.Add(time.Duration(cur.IntervalSeconds) * time.Second)
			claimed = true
			return nil
		})
		if !claimed {
			continue
		}
		jctx := auth.With(ctx, schedulePrincipal(cur))
		key := cur.ID + ":" + cur.LastRun.Format(time.RFC3339)
		job, err := s.Jobs.Submit(jctx, cur.ProjectID, "reconcile", ReconcileRequest{RuleSetID: cur.RuleSetID, Cutoff: cur.LastRun.Format(time.RFC3339), ScheduleID: cur.ID}, key)
		if err == nil {
			n++
			s.audit(jctx, cur.ProjectID, "schedule.run", cur.ID, map[string]any{"job_id": job.ID, "run": cur.RunsUsed, "budget": cur.BudgetRuns, "creator": cur.CreatedBy, "approver": cur.ApprovedBy, "run_as": schedulePrincipalName(cur.ID)})
		}
	}
	return n
}

// scheduleBlocked returns the reason code why a due schedule must not run now ("" when it may).
func (s *Service) scheduleBlocked(ctx context.Context, sc domain.Schedule) string {
	if !s.scheduleSigValid(sc) {
		return reasonSignatureInvalid
	}
	rs, err := s.approvedRuleSet(ctx, sc.ProjectID, sc.RuleSetID)
	if err != nil {
		return reasonRuleSetUnapproved
	}
	if sc.RuleHash != rs.Hash {
		return reasonRuleSetChanged
	}
	if reason := s.scheduleSourcesProblem(ctx, sc.ProjectID, rs); reason != "" {
		return reason
	}
	if s.Authz.Authorize(ctx, &auth.Principal{Subject: sc.CreatedBy, Kind: "user"}, sc.ProjectID, auth.ReconcileRun) != nil {
		return reasonCreatorNoRun
	}
	if s.Authz.Authorize(ctx, &auth.Principal{Subject: sc.ApprovedBy, Kind: "user"}, sc.ProjectID, auth.ScheduleApprove) != nil {
		return reasonApproverNoApprove
	}
	if sc.CreatedBy == sc.ApprovedBy {
		if ok, _, err := s.selfApproval(ctx, sc.ProjectID); err != nil || !ok {
			return reasonSelfApprovalWithdrawn
		}
	}
	return ""
}

// scheduleRunnable re-checks, when a queued scheduled run starts executing, that its schedule
// may still run: a revocation, suspension or lost authority between submit and execution
// blocks the run instead of letting it proceed.
func (s *Service) scheduleRunnable(ctx context.Context, project, id string) (domain.Schedule, string) {
	var sc domain.Schedule
	if err := s.Store.Get(ctx, storage.KSchedule, project, id, &sc); err != nil {
		return sc, reasonScheduleUnknown
	}
	switch {
	case sc.Revoked:
		return sc, reasonScheduleRevoked
	case sc.Suspended:
		return sc, reasonScheduleSuspended
	case !sc.Approved:
		return sc, reasonRuleSetUnapproved
	}
	return sc, s.scheduleBlocked(ctx, sc)
}

// runScheduledReconciliation is the job body of a scheduled run: re-check, run, alert.
func (s *Service) runScheduledReconciliation(ctx context.Context, job *domain.Job, req ReconcileRequest) (any, error) {
	if job.CreatedBy != schedulePrincipalName(req.ScheduleID) {
		// Only the scheduler submits runs for a schedule (StartReconciliation refuses
		// schedule_id); anything else is not a run of this schedule.
		return nil, Denied("schedule runs are submitted by the scheduler only")
	}
	sc, reason := s.scheduleRunnable(ctx, job.ProjectID, req.ScheduleID)
	if reason != "" {
		if reason != reasonScheduleUnknown {
			a := s.blockedAlert(sc, domain.AlertSkipped, reason)
			a.JobID = job.ID
			s.recordScheduleAlert(ctx, a)
		}
		s.audit(ctx, job.ProjectID, "schedule.blocked", req.ScheduleID, map[string]string{"job_id": job.ID, "reason": reason})
		return nil, &Error{Code: CodeApprovalRequired, Status: 403, Message: "scheduled run blocked: " + reason}
	}
	res, err := s.runReconciliation(ctx, job, req)
	s.recordScheduleAlert(context.WithoutCancel(ctx), s.runAlert(context.WithoutCancel(ctx), sc, job, req, res, err))
	return res, err
}
