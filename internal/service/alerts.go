package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Sanitized schedule alerts (S10, ADR-0003). StateForensics sends no outbound message: every
// scheduled run (and every skipped or suspended slot) appends one alert record that holds
// only counts per category, rule ids and versions, and a coverage summary (source names and
// their completeness status, open gap count). It never holds logical ids, keys, field values
// or error text. Alerts are pulled: GET /v1/projects/{project}/alerts (cursor paginated), an
// SSE stream, and the sf_schedule_alerts_total{project,severity} metric that the operator's
// own Prometheus/Alertmanager turns into notifications.

var alertCategories = map[string]bool{"MATCHED": true, "PENDING_WINDOW": true, "CONFIRMED_MISMATCH": true, "POSSIBLE_MISMATCH": true, "AMBIGUOUS_IDENTITY": true,
	"SOURCE_GAP": true, "EXPECTED_DIFFERENCE": true, "UNKNOWN_RULE": true, "INFRA_ERROR": true}

// warnCategories raise an alert to warning; CONFIRMED_MISMATCH raises it to critical.
var warnCategories = []string{"POSSIBLE_MISMATCH", "AMBIGUOUS_IDENTITY", "SOURCE_GAP", "UNKNOWN_RULE", "INFRA_ERROR"}

var alertTokenRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

func alertID(seq int64) string { return fmt.Sprintf("alr_%016d", seq) }

func (s *Service) blockedAlert(sc domain.Schedule, status, reason string) domain.ScheduleAlert {
	return domain.ScheduleAlert{ProjectID: sc.ProjectID, ScheduleID: sc.ID, Status: status, Severity: domain.SeverityWarning, Reason: reason,
		RuleSetID: sc.RuleSetID, RuleHash: sc.RuleHash, Rules: []domain.AlertRule{}, ByCategory: map[string]int{}, Coverage: domain.AlertCoverage{Incomplete: []domain.AlertSourceCoverage{}}}
}

// runAlert summarizes a finished scheduled run. It reads only aggregate fields of the
// reconciliation record and the rule ids of the stored findings.
func (s *Service) runAlert(ctx context.Context, sc domain.Schedule, job *domain.Job, req ReconcileRequest, res any, runErr error) domain.ScheduleAlert {
	a := domain.ScheduleAlert{ProjectID: job.ProjectID, ScheduleID: sc.ID, JobID: job.ID, RuleSetID: req.RuleSetID, Cutoff: req.Cutoff,
		Rules: []domain.AlertRule{}, ByCategory: map[string]int{}, Coverage: domain.AlertCoverage{Incomplete: []domain.AlertSourceCoverage{}}}
	var rec domain.Reconciliation
	var recs []domain.Reconciliation
	if listAll(ctx, s.Store, storage.KReconciliation, job.ProjectID, map[string]any{"job_id": job.ID}, &recs) == nil {
		for _, r := range recs {
			if rec.ID == "" || r.CreatedAt.After(rec.CreatedAt) || (r.CreatedAt.Equal(rec.CreatedAt) && r.ID > rec.ID) {
				rec = r
			}
		}
	}
	a.ReconciliationID, a.RuleVersion, a.RuleHash, a.Digest = rec.ID, rec.RuleVersion, rec.RuleHash, rec.Digest
	if rec.Cutoff != "" {
		a.Cutoff = rec.Cutoff
	}
	switch {
	case runErr == nil:
		a.Status = domain.AlertCompleted
	case errors.Is(runErr, context.Canceled) || rec.State == domain.RecCancelled:
		a.Status, a.ErrorCode = domain.AlertCancelled, CodeInconclusive
	default:
		a.Status, a.ErrorCode = domain.AlertFailed, AsError(runErr).Code
	}
	if m, ok := res.(map[string]any); ok {
		if bc, ok := m["by_category"].(map[string]int); ok {
			for k, v := range bc {
				if alertCategories[k] {
					a.ByCategory[k] = v
				}
			}
		}
	}
	// Rules: every invariant id of the rule set at its version, with its stored findings.
	var rs domain.RuleSet
	if s.Store.Get(ctx, storage.KRuleSet, job.ProjectID, req.RuleSetID, &rs) == nil {
		if a.RuleVersion == 0 {
			a.RuleVersion = rs.Version
		}
		if a.RuleHash == "" {
			a.RuleHash = rs.Hash
		}
		perRule := map[string]int{}
		if rec.ID != "" {
			var fs []domain.FindingRecord
			if listAll(ctx, s.Store, storage.KFinding, job.ProjectID, map[string]any{"reconciliation_id": rec.ID}, &fs) == nil {
				for _, f := range fs {
					if f.Category != "MATCHED" {
						perRule[f.RuleID]++
					}
				}
			}
		}
		if doc, err := ruleDoc(rs); err == nil {
			var invs []struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(doc.Invariants, &invs)
			for _, inv := range invs {
				if alertTokenRe.MatchString(inv.ID) {
					a.Rules = append(a.Rules, domain.AlertRule{ID: inv.ID, Version: a.RuleVersion, Findings: perRule[inv.ID]})
				}
			}
		}
	}
	a.Coverage = s.alertCoverage(ctx, job.ProjectID, rec)
	a.Severity = alertSeverity(a)
	return a
}

// alertCoverage reduces a reconciliation's completeness map to source names and statuses.
func (s *Service) alertCoverage(ctx context.Context, project string, rec domain.Reconciliation) domain.AlertCoverage {
	c := domain.AlertCoverage{Incomplete: []domain.AlertSourceCoverage{}}
	names := make([]string, 0, len(rec.Completeness))
	for n := range rec.Completeness {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		c.SourcesTotal++
		status := "unknown"
		if m, ok := rec.Completeness[n].(map[string]any); ok {
			if st, ok := m["status"].(string); ok && alertTokenRe.MatchString(st) {
				status = st
			}
		}
		if status == "complete" {
			c.SourcesComplete++
			continue
		}
		src := n
		if !alertTokenRe.MatchString(src) {
			src = "invalid-source-name"
		}
		c.Incomplete = append(c.Incomplete, domain.AlertSourceCoverage{Source: src, Status: status})
	}
	if len(rec.Sources) > 0 {
		var gaps []domain.Gap
		if listAll(ctx, s.Store, storage.KGap, project, map[string]any{"resolved": false}, &gaps) == nil {
			for _, g := range gaps {
				if contains(rec.Sources, g.Source) {
					c.OpenGaps++
				}
			}
		}
	}
	return c
}

func alertSeverity(a domain.ScheduleAlert) string {
	switch {
	case a.Status == domain.AlertFailed || a.ByCategory["CONFIRMED_MISMATCH"] > 0:
		return domain.SeverityCritical
	case a.Status != domain.AlertCompleted || len(a.Coverage.Incomplete) > 0 || a.Coverage.OpenGaps > 0:
		return domain.SeverityWarning
	}
	for _, c := range warnCategories {
		if a.ByCategory[c] > 0 {
			return domain.SeverityWarning
		}
	}
	return domain.SeverityInfo
}

// recordScheduleAlert appends an alert unless one for the same job and status exists (a job
// re-run after a lease expiry must not alert twice). Errors are audited, never fatal to the run.
func (s *Service) recordScheduleAlert(ctx context.Context, a domain.ScheduleAlert) {
	if a.JobID != "" {
		var dup []domain.ScheduleAlert
		if listAll(ctx, s.Store, storage.KScheduleAlert, a.ProjectID, map[string]any{"job_id": a.JobID, "status": a.Status}, &dup) == nil && len(dup) > 0 {
			return
		}
	}
	if _, err := s.appendAlert(ctx, a); err != nil {
		s.audit(ctx, a.ProjectID, "schedule.alert_error", a.ScheduleID, map[string]string{"code": AsError(err).Code})
	}
}

// appendAlert stores the alert under the next per-project sequence number. The id is claimed
// with an insert that fails if taken, and a writer only reads sequence n after alert n is
// committed, so alerts become visible in sequence order with no gaps: a reader resuming after
// seq k never misses an alert committed later with a smaller seq.
func (s *Service) appendAlert(ctx context.Context, a domain.ScheduleAlert) (domain.ScheduleAlert, error) {
	if a.Rules == nil {
		a.Rules = []domain.AlertRule{}
	}
	if a.ByCategory == nil {
		a.ByCategory = map[string]int{}
	}
	if a.Coverage.Incomplete == nil {
		a.Coverage.Incomplete = []domain.AlertSourceCoverage{}
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = s.Now()
	}
	for attempt := 0; attempt < 100; attempt++ {
		var last []domain.ScheduleAlert
		if _, err := s.Store.List(ctx, storage.KScheduleAlert, a.ProjectID, storage.ListQuery{Desc: true, Limit: 1}, &last); err != nil {
			return a, err
		}
		a.Seq = 1
		if len(last) == 1 {
			a.Seq = last[0].Seq + 1
		}
		a.ID = alertID(a.Seq)
		err := s.Store.Create(ctx, storage.KScheduleAlert, a.ProjectID, a.ID, a)
		if errors.Is(err, storage.ErrConflict) {
			continue
		}
		if err != nil {
			return a, err
		}
		s.audit(ctx, a.ProjectID, "schedule.alert", a.ID, map[string]string{"schedule_id": a.ScheduleID, "status": a.Status, "severity": a.Severity})
		return a, nil
	}
	return a, Conflict("could not allocate an alert sequence number")
}

// AlertFilter selects alerts; After is the opaque cursor (the last alert id seen).
type AlertFilter struct {
	ScheduleID string
	Severity   string
	After      string
	Limit      int
}

// ListAlerts returns sanitized schedule alerts in sequence order. Alerts hold no business
// data, so project read access suffices.
func (s *Service) ListAlerts(ctx context.Context, project string, f AlertFilter) ([]domain.ScheduleAlert, string, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, "", err
	}
	where := map[string]any{}
	if f.ScheduleID != "" {
		where["schedule_id"] = f.ScheduleID
	}
	if f.Severity != "" {
		switch f.Severity {
		case domain.SeverityInfo, domain.SeverityWarning, domain.SeverityCritical:
		default:
			return nil, "", Invalid("severity must be info, warning or critical")
		}
		where["severity"] = f.Severity
	}
	if f.After != "" && !regexp.MustCompile(`^alr_[0-9]{16}$`).MatchString(f.After) {
		return nil, "", Invalid("invalid cursor")
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	out := []domain.ScheduleAlert{}
	next, err := s.Store.List(ctx, storage.KScheduleAlert, project, storage.ListQuery{Where: where, After: f.After, Limit: f.Limit}, &out)
	return out, next, err
}

// AlertCounter is one series of sf_schedule_alerts_total: alerts by project and severity.
type AlertCounter struct {
	Project  string
	Severity string
	Count    int64
	Last     time.Time
}

type alertTally struct {
	after  string
	counts map[string]int64
	last   map[string]time.Time
}

// AlertCounters returns the alert counts per project and severity, read incrementally from
// the alert records (exact across API and worker processes; no business labels).
func (s *Service) AlertCounters(ctx context.Context) ([]AlertCounter, error) {
	var projects []domain.Project
	if err := listAll(ctx, s.Store, storage.KProject, "*", nil, &projects); err != nil {
		return nil, err
	}
	s.alertMu.Lock()
	defer s.alertMu.Unlock()
	if s.alertTally == nil {
		s.alertTally = map[string]*alertTally{}
	}
	var out []AlertCounter
	for _, pr := range projects {
		t := s.alertTally[pr.ID]
		if t == nil {
			t = &alertTally{counts: map[string]int64{}, last: map[string]time.Time{}}
			s.alertTally[pr.ID] = t
		}
		for {
			var page []domain.ScheduleAlert
			next, err := s.Store.List(ctx, storage.KScheduleAlert, pr.ID, storage.ListQuery{After: t.after, Limit: 1000}, &page)
			if err != nil {
				return nil, err
			}
			for _, a := range page {
				t.counts[a.Severity]++
				if a.CreatedAt.After(t.last[a.Severity]) {
					t.last[a.Severity] = a.CreatedAt
				}
				t.after = a.ID
			}
			if next == "" {
				break
			}
		}
		for sev, n := range t.counts {
			out = append(out, AlertCounter{Project: pr.ID, Severity: sev, Count: n, Last: t.last[sev]})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Project != out[j].Project {
			return out[i].Project < out[j].Project
		}
		return out[i].Severity < out[j].Severity
	})
	return out, nil
}
