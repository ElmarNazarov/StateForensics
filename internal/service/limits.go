package service

import (
	"context"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Reconciliation event budget (admitted limit "reconcile event budget"): the deployment sets
// the maximum (SF_MAX_EVENTS, Config.MaxEvents, default 5,000,000), which is also the default
// of every project; a project admin may set a lower or equal budget for the project. Both are
// discoverable: the deployment values in /v1/capabilities, the project's in its limits.
//
// Ingest quotas (quotas.go) follow the same pattern: the deployment value is the default and
// the maximum (0 = unlimited), a project admin may set a lower one, and the limits view shows
// the effective value, the deployment maximum and the current usage of each.

// ProjectLimitsView is the effective resource limits of a project and its quota usage.
type ProjectLimitsView struct {
	ReconcileEventBudget        int  `json:"reconcile_event_budget"`
	ReconcileEventBudgetMax     int  `json:"reconcile_event_budget_max"`
	ReconcileEventBudgetDefault bool `json:"reconcile_event_budget_default"`
	// Ingest quotas: effective limit (0 = unlimited), deployment maximum (0 = unlimited) and
	// current usage.
	QuarantineRecords     int64 `json:"quarantine_records"`
	QuarantineRecordsMax  int64 `json:"quarantine_records_max"`
	QuarantineRecordsUsed int64 `json:"quarantine_records_used"`
	StorageBytes          int64 `json:"storage_bytes"`
	StorageBytesMax       int64 `json:"storage_bytes_max"`
	StorageBytesUsed      int64 `json:"storage_bytes_used"`
	// StorageArtifactBytes and StorageRecordBytes split StorageBytesUsed into unexpired CAS
	// artifacts and ledger record bytes.
	StorageArtifactBytes int64 `json:"storage_artifact_bytes"`
	StorageRecordBytes   int64 `json:"storage_record_bytes"`
	IngestBytes          int64 `json:"ingest_bytes"`
	IngestBytesMax       int64 `json:"ingest_bytes_max"`
	IngestBytesUsed      int64 `json:"ingest_bytes_used"`
	// IngestPeriodSeconds is the accounting period of ingest_bytes; IngestPeriodStart the
	// start of the current one (UTC, epoch-aligned).
	IngestPeriodSeconds int64     `json:"ingest_period_seconds"`
	IngestPeriodStart   time.Time `json:"ingest_period_start"`
}

// eventBudget is the event budget of reconciliations in a project.
func (s *Service) eventBudget(ctx context.Context, project string) int {
	var pr domain.Project
	if s.Store.Get(ctx, storage.KProject, project, project, &pr) == nil {
		if b := pr.Limits.ReconcileEventBudget; b > 0 && b <= s.Cfg.MaxEvents {
			return b
		}
	}
	return s.Cfg.MaxEvents
}

func (s *Service) limitsView(ctx context.Context, project string) (ProjectLimitsView, error) {
	b := s.eventBudget(ctx, project)
	v := ProjectLimitsView{ReconcileEventBudget: b, ReconcileEventBudgetMax: s.Cfg.MaxEvents, ReconcileEventBudgetDefault: b == s.Cfg.MaxEvents}
	lim, err := s.projectQuotaLimits(ctx, project)
	if err != nil {
		return v, err
	}
	u, err := s.measureQuotaUsage(ctx, project)
	if err != nil {
		return v, err
	}
	v.QuarantineRecords, v.QuarantineRecordsMax, v.QuarantineRecordsUsed = lim[QuotaQuarantineRecords], s.Cfg.IngestQuotas.QuarantineRecords, u.of(QuotaQuarantineRecords)
	v.StorageBytes, v.StorageBytesMax, v.StorageBytesUsed = lim[QuotaStorageBytes], s.Cfg.IngestQuotas.StorageBytes, u.of(QuotaStorageBytes)
	v.StorageArtifactBytes, v.StorageRecordBytes = u.ArtifactBytes, u.RecordBytes
	v.IngestBytes, v.IngestBytesMax, v.IngestBytesUsed = lim[QuotaIngestBytes], s.Cfg.IngestQuotas.IngestBytes, u.of(QuotaIngestBytes)
	v.IngestPeriodSeconds, v.IngestPeriodStart = int64(s.ingestPeriod()/time.Second), u.PeriodStart
	return v, nil
}

// GetProjectLimits returns the effective limits of a project and its quota usage.
func (s *Service) GetProjectLimits(ctx context.Context, project string) (ProjectLimitsView, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return ProjectLimitsView{}, err
	}
	return s.limitsView(ctx, project)
}

// SetProjectLimits sets a project's limits (project admin). A value of 0 restores the
// deployment default; a negative value or one above the deployment maximum is refused.
func (s *Service) SetProjectLimits(ctx context.Context, project string, l domain.ProjectLimits) (ProjectLimitsView, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectAdmin); err != nil {
		return ProjectLimitsView{}, err
	}
	fields := map[string]string{}
	if l.ReconcileEventBudget < 0 || l.ReconcileEventBudget > s.Cfg.MaxEvents {
		fields["reconcile_event_budget"] = "must be between 1 and the deployment maximum " + itoa(s.Cfg.MaxEvents) + " (0 restores the default)"
	}
	for _, n := range IngestQuotaNames {
		v, dep := projectQuota(l, n), s.deploymentQuota(n)
		switch {
		case v < 0:
			fields[n] = "must not be negative (0 restores the deployment default)"
		case dep > 0 && v > dep:
			fields[n] = "must be at most the deployment maximum " + i64toa(dep) + " (0 restores the default)"
		}
	}
	if len(fields) > 0 {
		return ProjectLimitsView{}, &Error{Code: CodeInvalidInput, Status: 400, Message: "invalid limits", Fields: fields}
	}
	var pr domain.Project
	if err := s.Store.Update(ctx, storage.KProject, project, project, &pr, func() error { pr.Limits = l; return nil }); err != nil {
		return ProjectLimitsView{}, err
	}
	v, err := s.limitsView(ctx, project)
	if err != nil {
		return v, err
	}
	s.audit(ctx, project, "project.limits", project, map[string]any{"reconcile_event_budget": v.ReconcileEventBudget, "max": v.ReconcileEventBudgetMax,
		"quarantine_records": v.QuarantineRecords, "storage_bytes": v.StorageBytes, "ingest_bytes": v.IngestBytes})
	return v, nil
}
