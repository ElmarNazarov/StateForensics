package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// Project ingest quotas (§11 "event quarantine overflow / CDC lag: quotas, backpressure, gap
// state, alert, no silently dropped known data"; §17.3 bytes and storage budgets).
//
// The deployment sets each quota (IngestQuotas, from SF_QUOTA_QUARANTINE_RECORDS,
// SF_QUOTA_STORAGE_BYTES, SF_QUOTA_INGEST_BYTES and SF_QUOTA_INGEST_PERIOD): the value is the
// default of every project and the most a project may set; 0 means unlimited. A project admin
// may set a lower value (PUT /v1/projects/{project}/limits).
//
// Enforcement never drops data the platform already holds and never acknowledges data it did
// not keep:
//   - a pull read that starts while a quota is reached is refused (RESOURCE_LIMIT, HTTP 429)
//     and recorded as an open gap of kind "quota", so the source is not complete and absence
//     is never inferred from it;
//   - a pull read that reaches a quota stops at the next page boundary, before reading the
//     next page (backpressure): checkpoints cover only what was appended, the unread remainder
//     stays at the source, and the read is partial with a quota gap. A page already read is
//     recorded in full, quarantined records included, even when that crosses a quota;
//   - a webhook push over a quota is refused with 429 and its replay keys are released, so the
//     sender's retry is accepted once there is room;
//   - a quarantine reprocess over the storage or ingest-bytes quota is refused (the records
//     stay quarantined, their gaps stay open).
// Quota gaps close like every gap: by a later read of the source in full, or a four-eyes
// accepted-loss attestation.

// Quota names (metric label values, API field prefixes, gap reasons).
const (
	QuotaQuarantineRecords = "quarantine_records"
	QuotaStorageBytes      = "storage_bytes"
	QuotaIngestBytes       = "ingest_bytes"
)

// IngestQuotaNames lists the ingest quotas in a stable order.
var IngestQuotaNames = []string{QuotaQuarantineRecords, QuotaStorageBytes, QuotaIngestBytes}

// GapQuota is the gap kind of a read refused or stopped by a project quota.
const GapQuota = "quota"

// DefaultIngestPeriod is the ingest-bytes accounting period when none is configured.
const DefaultIngestPeriod = 24 * time.Hour

// IngestQuotas are the deployment's per-project ingest quotas: each is the default and the
// maximum of a project's own value; 0 means unlimited.
type IngestQuotas struct {
	QuarantineRecords int64
	StorageBytes      int64
	IngestBytes       int64
	// IngestPeriod is the accounting period of IngestBytes; periods are aligned to the Unix
	// epoch in UTC (one day: UTC midnight to midnight).
	IngestPeriod time.Duration
}

// ParseIngestQuotas reads the deployment ingest quotas from their environment values (empty:
// unlimited; the period defaults to one day). Byte values accept a KiB, MiB, GiB or TiB
// suffix (powers of 1024).
func ParseIngestQuotas(records, storageBytes, ingestBytes, period string) (IngestQuotas, error) {
	var q IngestQuotas
	var err error
	if q.QuarantineRecords, err = parseQuotaValue("SF_QUOTA_QUARANTINE_RECORDS", records, false); err != nil {
		return q, err
	}
	if q.StorageBytes, err = parseQuotaValue("SF_QUOTA_STORAGE_BYTES", storageBytes, true); err != nil {
		return q, err
	}
	if q.IngestBytes, err = parseQuotaValue("SF_QUOTA_INGEST_BYTES", ingestBytes, true); err != nil {
		return q, err
	}
	q.IngestPeriod = DefaultIngestPeriod
	if p := strings.TrimSpace(period); p != "" {
		d, err := time.ParseDuration(p)
		if err != nil || d < time.Minute || d > 31*24*time.Hour {
			return q, fmt.Errorf("SF_QUOTA_INGEST_PERIOD must be a duration between 1m and 744h, got %q", period)
		}
		q.IngestPeriod = d
	}
	return q, nil
}

func parseQuotaValue(name, v string, bytes bool) (int64, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	mult := int64(1)
	if bytes {
		for _, u := range []struct {
			suffix string
			m      int64
		}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"TiB", 1 << 40}} {
			if n, ok := strings.CutSuffix(v, u.suffix); ok {
				v, mult = strings.TrimSpace(n), u.m
				break
			}
		}
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 || (mult > 1 && n > (1<<62)/mult) {
		unit := "a non-negative integer"
		if bytes {
			unit = "a non-negative byte count (optionally with KiB, MiB, GiB or TiB)"
		}
		return 0, fmt.Errorf("%s must be %s, got %q", name, unit, v)
	}
	return n * mult, nil
}

// ingestPeriod is the configured ingest-bytes accounting period.
func (s *Service) ingestPeriod() time.Duration {
	if s.Cfg.IngestQuotas.IngestPeriod > 0 {
		return s.Cfg.IngestQuotas.IngestPeriod
	}
	return DefaultIngestPeriod
}

// periodStart is the start of the ingest period containing t (UTC, epoch-aligned).
func (s *Service) periodStart(t time.Time) time.Time {
	p := s.ingestPeriod()
	u := t.UTC()
	return time.Unix(0, u.UnixNano()-u.UnixNano()%int64(p)).UTC()
}

// quotaLimits are the effective ingest quotas of a project (0 = unlimited).
type quotaLimits map[string]int64

func (q quotaLimits) any() bool {
	for _, v := range q {
		if v > 0 {
			return true
		}
	}
	return false
}

func (s *Service) deploymentQuota(name string) int64 {
	switch name {
	case QuotaQuarantineRecords:
		return s.Cfg.IngestQuotas.QuarantineRecords
	case QuotaStorageBytes:
		return s.Cfg.IngestQuotas.StorageBytes
	case QuotaIngestBytes:
		return s.Cfg.IngestQuotas.IngestBytes
	}
	return 0
}

func projectQuota(l domain.ProjectLimits, name string) int64 {
	switch name {
	case QuotaQuarantineRecords:
		return l.QuarantineRecords
	case QuotaStorageBytes:
		return l.StorageBytes
	case QuotaIngestBytes:
		return l.IngestBytes
	}
	return 0
}

// effectiveQuota is the project's own value when set and allowed, else the deployment value.
func effectiveQuota(project, deployment int64) int64 {
	if project > 0 && (deployment == 0 || project <= deployment) {
		return project
	}
	return deployment
}

func (s *Service) quotaLimitsOf(pr domain.Project) quotaLimits {
	out := quotaLimits{}
	for _, n := range IngestQuotaNames {
		out[n] = effectiveQuota(projectQuota(pr.Limits, n), s.deploymentQuota(n))
	}
	return out
}

// A store failure is returned, never read as "no project override": that would silently
// replace a project's lower quota by the deployment maximum (fail open).
func (s *Service) projectQuotaLimits(ctx context.Context, project string) (quotaLimits, error) {
	var pr domain.Project
	if err := s.Store.Get(ctx, storage.KProject, project, project, &pr); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}
	return s.quotaLimitsOf(pr), nil
}

// quotaUsage is a project's current use of each ingest quota.
type quotaUsage struct {
	QuarantineRecords int64
	ArtifactBytes     int64
	RecordBytes       int64
	PeriodBytes       int64
	PeriodStart       time.Time
}

func (u quotaUsage) of(name string) int64 {
	switch name {
	case QuotaQuarantineRecords:
		return u.QuarantineRecords
	case QuotaStorageBytes:
		return u.ArtifactBytes + u.RecordBytes
	case QuotaIngestBytes:
		return u.PeriodBytes
	}
	return 0
}

// measureQuotaUsage reads a project's quota usage from the store: open quarantined records,
// bytes of unexpired CAS artifacts, ledger record bytes appended by its batches less those
// retention removed, and record bytes appended in the current ingest period. Batches written
// before batches recorded their bytes count as 0.
func (s *Service) measureQuotaUsage(ctx context.Context, project string) (quotaUsage, error) {
	now := s.Now()
	u := quotaUsage{PeriodStart: s.periodStart(now)}
	var qs []domain.QuarantineRecord
	if err := listAll(ctx, s.Store, storage.KQuarantine, project, nil, &qs); err != nil {
		return u, err
	}
	for _, q := range qs {
		if q.Status != "reprocessed" && (q.ExpiresAt.IsZero() || q.ExpiresAt.After(now)) {
			u.QuarantineRecords++
		}
	}
	var arts []domain.Artifact
	if err := listAll(ctx, s.Store, storage.KArtifact, project, nil, &arts); err != nil {
		return u, err
	}
	for _, a := range arts {
		if a.ExpiresAt.IsZero() || a.ExpiresAt.After(now) {
			u.ArtifactBytes += int64(a.Bytes)
		}
	}
	var batches []domain.IngestBatch
	if err := listAll(ctx, s.Store, storage.KBatch, project, nil, &batches); err != nil {
		return u, err
	}
	for _, b := range batches {
		u.RecordBytes += b.Bytes
		if !b.CreatedAt.Before(u.PeriodStart) {
			u.PeriodBytes += b.Bytes
		}
	}
	var srcs []domain.Source
	if err := listAll(ctx, s.Store, storage.KSource, project, nil, &srcs); err != nil {
		return u, err
	}
	for _, src := range srcs {
		u.RecordBytes -= src.LedgerBytesPurged
	}
	u.RecordBytes = max(u.RecordBytes, 0)
	return u, nil
}

// quotaState is the limits and usage of one project at the start of an ingest operation.
type quotaState struct {
	limits quotaLimits
	usage  quotaUsage
}

// loadQuotaState returns the project's quota limits and, when any quota applies, its usage.
func (s *Service) loadQuotaState(ctx context.Context, project string) (quotaState, error) {
	lim, err := s.projectQuotaLimits(ctx, project)
	if err != nil {
		return quotaState{}, err
	}
	st := quotaState{limits: lim}
	if !st.limits.any() {
		return st, nil
	}
	st.usage, err = s.measureQuotaUsage(ctx, project)
	return st, err
}

// reached returns the first of the given quotas whose usage, plus what the running operation
// added (record bytes, quarantined records), has reached its limit; "" when none has.
func (st quotaState) reached(addBytes int64, addQuarantined int, names ...string) string {
	if len(names) == 0 {
		names = IngestQuotaNames
	}
	for _, n := range names {
		lim := st.limits[n]
		if lim <= 0 {
			continue
		}
		used := st.usage.of(n)
		switch n {
		case QuotaQuarantineRecords:
			used += int64(addQuarantined)
		default:
			used += addBytes
		}
		if used >= lim {
			return n
		}
	}
	return ""
}

func (st quotaState) describe(name string) string {
	return st.describeWith(name, 0, 0)
}

func (st quotaState) describeWith(name string, addBytes int64, addQuarantined int) string {
	used := st.usage.of(name)
	if name == QuotaQuarantineRecords {
		used += int64(addQuarantined)
	} else {
		used += addBytes
	}
	return fmt.Sprintf("%d of %d", used, st.limits[name])
}

func quotaRefusal(project, name, detail, what string) error {
	return errf(CodeResourceLimit, 429, "project %s has reached its %s quota (%s): %s; free room (reprocess or let quarantined records expire, shorten retention) "+
		"or raise the project's limit with PUT /v1/projects/{project}/limits, then retry", project, name, detail, what)
}

// recordQuotaGap records an open quota gap for a source (reusing an open one, so repeated
// refusals of a polled stream do not pile up gaps) and returns it.
func (s *Service) recordQuotaGap(ctx context.Context, project string, src domain.Source, quota, reason string) (domain.Gap, error) {
	var gaps []domain.Gap
	if err := listAll(ctx, s.Store, storage.KGap, project, map[string]any{"source_id": src.ID}, &gaps); err != nil {
		return domain.Gap{}, err
	}
	for _, g := range gaps {
		if gapKind(g) == GapQuota && g.ClosedAt == nil && !g.Resolved && g.Attestation == nil {
			return g, nil
		}
	}
	g := domain.Gap{ID: domain.NewID("gap"), SourceID: src.ID, Source: src.Spec.SourceID, Partition: "quota", From: quota, To: quota, Kind: GapQuota,
		Reason: reason, DetectedAt: s.Now()}
	return g, s.Store.Create(ctx, storage.KGap, project, g.ID, g)
}

// markQuotaLimited records on the source which quota limited its latest read ("" clears it).
func (s *Service) markQuotaLimited(ctx context.Context, project, id, quota string) {
	var cur domain.Source
	_ = s.Store.Update(ctx, storage.KSource, project, id, &cur, func() error {
		if quota == "" {
			cur.QuotaLimited, cur.QuotaLimitedAt = "", nil
			return nil
		}
		now := s.Now()
		cur.QuotaLimited, cur.QuotaLimitedAt = quota, &now
		return nil
	})
}

// refuseRead refuses a pull read that would start over a quota: the source keeps an open
// quota gap (it is not complete; nothing after its checkpoint was read), the refusal is
// audited and counted, and the caller gets RESOURCE_LIMIT (HTTP 429).
func (s *Service) refuseRead(ctx context.Context, project string, src domain.Source, st quotaState, quota string) error {
	detail := st.describe(quota)
	g, err := s.recordQuotaGap(ctx, project, src, quota, fmt.Sprintf("read refused: the project's %s quota is reached (%s); nothing after the checkpoint was read, "+
		"so absence is not inferred from this source until a later full read", quota, detail))
	if err != nil {
		return fmt.Errorf("record quota gap: %w", err)
	}
	s.markQuotaLimited(ctx, project, src.ID, quota)
	s.Metrics.Inc(telemetry.MIngestQuotaRefused, project, quota, "pull")
	s.audit(ctx, project, "source.ingest.refused", src.ID, map[string]any{"quota": quota, "used": st.usage.of(quota), "limit": st.limits[quota], "gap": g.ID})
	return quotaRefusal(project, quota, detail, "the read was not started and the source keeps an open quota gap")
}
