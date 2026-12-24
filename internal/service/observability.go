package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// ---------------------------------------------------------------- tracing

// jobSpan starts the span of one job execution. A queued job runs on a worker context with
// no span: it continues the trace of the request that submitted it (job.Traceparent) and
// keeps that request's id. Span attributes are platform ids and enums only, never the input.
func jobSpan(ctx context.Context, job *domain.Job, worker string) (context.Context, trace.Span) {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		ctx = telemetry.ContextWithTraceparent(ctx, job.Traceparent)
	}
	if RequestID(ctx) == "" && job.RequestID != "" {
		ctx = WithRequestID(ctx, job.RequestID)
	}
	ctx, span := telemetry.Start(ctx, "job "+job.Kind, trace.WithSpanKind(trace.SpanKindConsumer), trace.WithAttributes(
		attribute.String("sf.job.id", job.ID), attribute.String("sf.job.kind", job.Kind), attribute.String("sf.project.id", job.ProjectID),
		attribute.Int("sf.job.attempt", job.Attempts), attribute.Bool("sf.job.inline", worker == "inline")))
	return telemetry.EnsureTrace(ctx), span
}

func endJobSpan(span trace.Span, state, code string) {
	span.SetAttributes(attribute.String("sf.job.state", state))
	if state == domain.JobFailed || state == domain.JobBlocked {
		span.SetStatus(codes.Error, code)
	}
	span.End()
}

// ---------------------------------------------------------------- metrics from operations

// observeJob records the outcome of one job execution and the sanitized counters derived
// from its result (findings by category, lab verdicts).
func (s *Service) observeJob(job *domain.Job, result any, runErr error, d time.Duration) {
	code := job.ErrorCode
	if code == "" {
		code = "none"
	}
	s.Metrics.Inc(telemetry.MJobsFinished, job.Kind, job.State, code)
	s.Metrics.Observe(telemetry.MJobSeconds, d.Seconds(), job.Kind, job.State)
	if runErr != nil || job.State != domain.JobSucceeded {
		return
	}
	m, ok := result.(map[string]any)
	if !ok {
		return
	}
	switch job.Kind {
	case "reconcile":
		if counts, ok := m["by_category"].(map[string]int); ok {
			for cat, n := range counts {
				s.Metrics.Add(telemetry.MFindings, float64(n), job.ProjectID, cat)
			}
		}
	case "rehearse":
		if v, ok := m["verdict"].(string); ok {
			s.Metrics.Inc(telemetry.MLabVerdicts, v, "lab")
		}
	}
}

// observeIngest records an ingest run (pull) of a source: records by outcome, the batch by
// completeness and detected gaps. Labels are the project and source ids, never names or keys.
func (s *Service) observeIngest(project, sourceID string, res IngestResult, err error) {
	if err != nil {
		return
	}
	s.observeBatch(project, sourceID, res.Batch, len(res.Gaps))
}

func (s *Service) observeBatch(project, sourceID string, b domain.IngestBatch, gaps int) {
	for outcome, n := range map[string]int{"accepted": b.Accepted, "quarantined": b.Quarantined, "duplicate": b.Duplicates, "conflict": b.Conflicts} {
		if n > 0 {
			s.Metrics.Add(telemetry.MIngestRecords, float64(n), project, sourceID, outcome)
		}
	}
	s.Metrics.Inc(telemetry.MIngestBatches, project, sourceID, b.Completeness)
	if gaps > 0 {
		s.Metrics.Add(telemetry.MGapsDetected, float64(gaps), project, sourceID)
	}
}

// openConfirmedMismatches counts, per project, the open CONFIRMED_MISMATCH findings: chain
// heads (not superseded) not dispositioned as false_positive or expected_difference. One
// filtered listing of finding records across projects per refresh of the state gauges.
func (s *Service) openConfirmedMismatches(ctx context.Context) (map[string]int, error) {
	var fs []domain.FindingRecord
	if err := listAll(ctx, s.Store, storage.KFinding, "*", map[string]any{"category": "CONFIRMED_MISMATCH", "superseded": false}, &fs); err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, f := range fs {
		if f.Category != "CONFIRMED_MISMATCH" || f.Superseded || f.Review == "false_positive" || f.Review == "expected_difference" {
			continue
		}
		out[f.ProjectID]++
	}
	return out, nil
}

// ---------------------------------------------------------------- lab instrumentation

// LabHealth is the result of contacting one lab profile endpoint.
type LabHealth struct {
	Profile string
	OK      bool
	Detail  string
}

// LabHealthChecker is implemented by lab runners that can contact their endpoints (doctor).
type LabHealthChecker interface {
	CheckHealth(ctx context.Context) []LabHealth
}

// InstrumentLab wraps a lab runner so rehearsal time, outcomes and action counts are
// measured (labelled environment="lab": lab results are never live recovery).
func InstrumentLab(r LabRunner, m *telemetry.Metrics) LabRunner {
	if r == nil {
		return nil
	}
	return &instrumentedLab{LabRunner: r, m: m}
}

type instrumentedLab struct {
	LabRunner
	m *telemetry.Metrics
}

func (l *instrumentedLab) Rehearse(ctx context.Context, req LabRequest) (LabResult, error) {
	ctx, span := telemetry.Start(ctx, "lab rehearse", trace.WithAttributes(attribute.String("sf.lab.profile", req.Profile),
		attribute.Int("sf.lab.actions", len(req.Actions)), attribute.String("sf.environment", "lab")))
	defer span.End()
	start := time.Now()
	res, err := l.LabRunner.Rehearse(ctx, req)
	outcome := "ok"
	if err != nil {
		outcome = "error"
		span.SetStatus(codes.Error, "lab rehearsal failed")
	}
	l.m.Observe(telemetry.MLabSeconds, time.Since(start).Seconds(), req.Profile, "lab")
	l.m.Inc(telemetry.MLabRehearsals, req.Profile, outcome, "lab")
	// One observation is recorded per action request sent to a lab adapter (main run twice
	// for idempotence, fresh run, negative control).
	l.m.Add(telemetry.MLabActions, float64(len(res.Observations)), req.Profile, "lab")
	return res, err
}

// CheckHealth forwards to the wrapped runner when it can contact its endpoints.
func (l *instrumentedLab) CheckHealth(ctx context.Context) []LabHealth {
	if hc, ok := l.LabRunner.(LabHealthChecker); ok {
		return hc.CheckHealth(ctx)
	}
	return nil
}

// ---------------------------------------------------------------- backup marker

// kindOpsMarker holds installation-wide operational markers (global project).
const (
	kindOpsMarker  = "ops_marker"
	backupMarkerID = "backup"
)

type opsMarker struct {
	ID          string    `json:"id"`
	LastSuccess time.Time `json:"last_success"`
}

// RecordBackupSuccess records a completed metadata backup in the shared store, so the
// backup-age gauge (and its alert) agree across replicas and restarts. An older time never
// replaces a newer one.
func (s *Service) RecordBackupSuccess(ctx context.Context, at time.Time) error {
	at = at.UTC()
	var cur opsMarker
	err := s.Store.Update(ctx, kindOpsMarker, storage.GlobalProject, backupMarkerID, &cur, func() error {
		if at.After(cur.LastSuccess) {
			cur.LastSuccess = at
		}
		return nil
	})
	if errors.Is(err, storage.ErrNotFound) {
		err = s.Store.Create(ctx, kindOpsMarker, storage.GlobalProject, backupMarkerID, opsMarker{ID: backupMarkerID, LastSuccess: at})
		if errors.Is(err, storage.ErrConflict) {
			return s.RecordBackupSuccess(ctx, at)
		}
	}
	return err
}

func (s *Service) lastBackup(ctx context.Context) (time.Time, bool) {
	var m opsMarker
	if err := s.Store.Get(ctx, kindOpsMarker, storage.GlobalProject, backupMarkerID, &m); err != nil || m.LastSuccess.IsZero() {
		return time.Time{}, false
	}
	return m.LastSuccess, true
}

// ---------------------------------------------------------------- store-derived gauges

// EnableStateMetrics registers the collector of store-derived gauges (queue depth and lag,
// source freshness and gaps, unresolved identities, schedule budgets, backup age, clock skew,
// data-directory free space). Values are recomputed at most every ttl (0: every scrape).
func (s *Service) EnableStateMetrics(ttl time.Duration) error {
	return s.Metrics.Register(&stateCollector{s: s, ttl: ttl})
}

type stateCollector struct {
	s     *Service
	ttl   time.Duration
	mu    sync.Mutex
	at    time.Time
	cache []prometheus.Metric
}

// Describe sends nothing: the collector is unchecked because its label sets depend on the
// store's contents (every name and label is still validated against the catalogue).
func (c *stateCollector) Describe(chan<- *prometheus.Desc) {}

func (c *stateCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil || c.ttl <= 0 || time.Since(c.at) >= c.ttl {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		c.cache = c.s.stateMetrics(ctx)
		cancel()
		c.at = time.Now()
	}
	for _, m := range c.cache {
		ch <- m
	}
}

func (s *Service) stateMetrics(ctx context.Context) []prometheus.Metric {
	var out []prometheus.Metric
	ok := true
	g := func(name string, v float64, labels ...string) {
		if m, built := s.Metrics.StateGauge(name, v, labels...); built {
			out = append(out, m)
		}
	}
	now := s.Now()
	// Queue depth and lag.
	oldest := 0.0
	byJobState := map[string][]domain.Job{}
	for _, st := range []string{domain.JobQueued, domain.JobRunning} {
		var jobs []domain.Job
		if err := listAll(ctx, s.Store, storage.KJob, storage.GlobalProject, map[string]any{"state": st}, &jobs); err != nil {
			ok = false
		}
		byJobState[st] = jobs
		g(telemetry.MQueueDepth, float64(len(jobs)), st)
		if st == domain.JobQueued {
			for _, j := range jobs {
				if age := now.Sub(j.CreatedAt).Seconds(); age > oldest {
					oldest = age
				}
			}
		}
	}
	g(telemetry.MQueueOldest, oldest)
	// Quota usage (only quotas configured on this process).
	poolUse, prjRun, prjQueued := s.Jobs.quotaUsage(byJobState[domain.JobQueued], byJobState[domain.JobRunning])
	for pool, v := range poolUse {
		g(telemetry.MQuotaPoolUsage, v, pool)
	}
	for p, v := range prjRun {
		g(telemetry.MQuotaProjectUsage, v, p, "running")
	}
	for p, v := range prjQueued {
		g(telemetry.MQuotaProjectUsage, v, p, "queued")
	}
	// Sources: state counts, freshness lag and open gaps.
	var srcs []domain.Source
	if err := listAll(ctx, s.Store, storage.KSource, "*", nil, &srcs); err != nil {
		ok = false
	}
	byState := map[string]int{}
	for _, st := range telemetry.SourceStates {
		byState[st] = 0
	}
	open := map[[2]string]int{}
	for _, src := range srcs {
		if !src.Approved || src.Revoked {
			continue
		}
		byState[src.State]++
		open[[2]string{src.ProjectID, src.ID}] = 0
		if wm, err := time.Parse(time.RFC3339Nano, src.Watermark); err == nil {
			g(telemetry.MSourceLag, max(0, now.Sub(wm).Seconds()), src.ProjectID, src.ID)
		}
	}
	for st, n := range byState {
		g(telemetry.MSources, float64(n), st)
	}
	var gaps []domain.Gap
	if err := listAll(ctx, s.Store, storage.KGap, "*", map[string]any{"resolved": false}, &gaps); err != nil {
		ok = false
	}
	srcProject := map[string]string{}
	for k := range open {
		srcProject[k[1]] = k[0]
	}
	for _, gp := range gaps {
		if p, known := srcProject[gp.SourceID]; known && !gp.Resolved {
			open[[2]string{p, gp.SourceID}]++
		}
	}
	for k, n := range open {
		g(telemetry.MSourceOpenGaps, float64(n), k[0], k[1])
	}
	// Unresolved identities: match candidates awaiting review.
	var cands []domain.MatchCandidate
	if err := listAll(ctx, s.Store, storage.KCandidate, "*", map[string]any{"decision": "pending"}, &cands); err != nil {
		ok = false
	}
	pending := map[string]int{}
	for _, c := range cands {
		if c.Decision == "pending" {
			pending[c.ProjectID]++
		}
	}
	for p, n := range pending {
		g(telemetry.MUnresolved, float64(n), p)
	}
	// Schedule budget usage.
	var scheds []domain.Schedule
	if err := listAll(ctx, s.Store, storage.KSchedule, "*", map[string]any{"approved": true, "revoked": false}, &scheds); err != nil {
		ok = false
	}
	used, budget := map[string]int{}, map[string]int{}
	for _, sc := range scheds {
		if sc.Approved && !sc.Revoked {
			used[sc.ProjectID] += sc.RunsUsed
			budget[sc.ProjectID] += sc.BudgetRuns
		}
	}
	for p := range budget {
		g(telemetry.MScheduleRunsUsed, float64(used[p]), p)
		g(telemetry.MScheduleRunsBudget, float64(budget[p]), p)
	}
	// Project ingest quota usage (only quotas with a limit) and open confirmed mismatches per
	// project (invariant drift: an alert fires when the count keeps rising).
	var prjs []domain.Project
	if err := listAll(ctx, s.Store, storage.KProject, "*", nil, &prjs); err != nil {
		ok = false
	}
	confirmed := map[string]int{}
	for _, pr := range prjs {
		if pr.ID == "" || pr.ID == storage.GlobalProject {
			continue
		}
		confirmed[pr.ID] = 0
		lim := s.quotaLimitsOf(pr)
		if !lim.any() {
			continue
		}
		u, err := s.measureQuotaUsage(ctx, pr.ID)
		if err != nil {
			ok = false
			continue
		}
		for _, n := range IngestQuotaNames {
			if lim[n] > 0 {
				g(telemetry.MIngestQuotaUsage, float64(u.of(n))/float64(lim[n]), pr.ID, n)
			}
		}
	}
	if n, err := s.openConfirmedMismatches(ctx); err != nil {
		ok = false
	} else {
		for p, c := range n {
			if _, known := confirmed[p]; known {
				confirmed[p] = c
			}
		}
		for p, c := range confirmed {
			g(telemetry.MOpenConfirmed, float64(c), p)
		}
	}
	if t, found := s.lastBackup(ctx); found {
		g(telemetry.MBackupLastSuccess, float64(t.Unix()))
	}
	if ip, isInfo := s.Store.(storage.InfoProvider); isInfo {
		local := time.Now()
		if in, err := ip.Info(ctx); err == nil && in.Backend != "file" && !in.Now.IsZero() {
			rtt := time.Since(local)
			g(telemetry.MClockSkew, in.Now.Sub(local.Add(rtt/2)).Seconds())
		} else if err != nil {
			ok = false
		}
	}
	if s.Cfg.DataDir != "" {
		if free, total, err := telemetry.DiskUsage(s.Cfg.DataDir); err == nil {
			g(telemetry.MDataDirFree, float64(free))
			g(telemetry.MDataDirCapacity, float64(total))
		}
	}
	up := 0.0
	if ok {
		up = 1
	}
	g(telemetry.MStateUp, up)
	return out
}
