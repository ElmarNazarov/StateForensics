package service

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

const (
	tPrj = "prj_01jabcdefghjkmnpqrstvwxyz0"
	tSrc = "src_01jabcdefghjkmnpqrstvwxyz0"
)

// SF-FR-34: the job stores the submitting request's traceparent and request id; the worker
// continues that trace (job span is a child of the request span) and keeps the request id
// on the handler context, from a context that has neither.
func TestQueuedJobContinuesSubmittersTraceAndRequestID(t *testing.T) {
	exp := telemetrytest.Install(t)
	s := newBareSvc(t)
	var gotTrace, gotReq string
	s.Jobs.Register("test-trace", func(ctx context.Context, job *domain.Job) (any, error) {
		gotTrace, gotReq = telemetry.TraceID(ctx), RequestID(ctx)
		return nil, nil
	})
	ctx := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user"})
	ctx, reqSpan := telemetry.Start(WithRequestID(ctx, "req_abc"), "POST /v1/test")
	job, err := s.Jobs.Submit(ctx, tPrj, "test-trace", map[string]string{}, "")
	reqSpan.End()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(job.Traceparent, telemetry.TraceID(ctx)) || job.RequestID != "req_abc" {
		t.Fatalf("job did not keep the trace: traceparent=%q request_id=%q", job.Traceparent, job.RequestID)
	}
	var stored domain.Job
	if err := s.Store.Get(context.Background(), storage.KJob, storage.GlobalProject, job.ID, &stored); err != nil || stored.Traceparent != job.Traceparent {
		t.Fatalf("traceparent not persisted: %v %q", err, stored.Traceparent)
	}
	if !s.Jobs.execute(context.Background(), job.ID, "worker-a") {
		t.Fatal("worker did not claim the job")
	}
	if gotTrace != telemetry.TraceID(ctx) || gotReq != "req_abc" {
		t.Fatalf("worker context trace=%q request=%q, want %q req_abc", gotTrace, gotReq, telemetry.TraceID(ctx))
	}
	var jobSpan bool
	for _, sp := range exp.GetSpans() {
		if sp.Name == "job test-trace" {
			jobSpan = true
			if sp.Parent.SpanID() != reqSpan.SpanContext().SpanID() {
				t.Fatalf("job span parent %s, want request span %s", sp.Parent.SpanID(), reqSpan.SpanContext().SpanID())
			}
			for _, a := range sp.Attributes {
				if strings.Contains(a.Value.String(), "{}") {
					t.Fatalf("job span must not carry the job input: %v", a)
				}
			}
		}
	}
	if !jobSpan {
		t.Fatal("no job span exported")
	}
}

// SF-FR-38: job submissions, outcomes (state + error code), durations, cancellations and
// reaped leases are counted per kind.
func TestJobMetricsCountOutcomesDurationsCancellationsAndReaps(t *testing.T) {
	s := newBareSvc(t)
	reg := s.Metrics.Registry()
	s.Jobs.Register("ingest", func(context.Context, *domain.Job) (any, error) { return nil, Invalid("bad input") })
	ctx := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user"})
	job, err := s.Jobs.Submit(ctx, tPrj, "ingest", map[string]string{"source_id": tSrc}, "")
	if err != nil {
		t.Fatal(err)
	}
	s.Jobs.execute(context.Background(), job.ID, "w")
	if v := telemetrytest.Value(t, reg, telemetry.MJobsSubmitted, map[string]string{"kind": "ingest"}); v != 1 {
		t.Fatalf("submitted = %v", v)
	}
	if v := telemetrytest.Value(t, reg, telemetry.MJobsFinished, map[string]string{"kind": "ingest", "state": "FAILED", "code": "INVALID_INPUT"}); v != 1 {
		t.Fatalf("finished FAILED/INVALID_INPUT = %v", v)
	}
	if v := telemetrytest.Value(t, reg, telemetry.MJobSeconds, map[string]string{"kind": "ingest", "state": "FAILED"}); v != 1 {
		t.Fatalf("duration samples = %v", v)
	}
	// A queued job cancelled before it runs.
	q, _ := s.Jobs.Submit(ctx, tPrj, "ingest", map[string]string{"n": "2"}, "")
	if err := auth.AddMember(context.Background(), s.Store, tPrj, "alice", domain.RoleOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelJob(ctx, q.ID); err != nil {
		t.Fatal(err)
	}
	if v := telemetrytest.Value(t, reg, telemetry.MJobCancellations, map[string]string{"kind": "ingest"}); v != 1 {
		t.Fatalf("cancellations = %v", v)
	}
	if v := telemetrytest.Value(t, reg, telemetry.MJobsFinished, map[string]string{"kind": "ingest", "state": "CANCELLED"}); v != 1 {
		t.Fatalf("finished CANCELLED = %v", v)
	}
	// A running job whose lease expired (worker lost) is reaped.
	lost, _ := s.Jobs.Submit(ctx, tPrj, "ingest", map[string]string{"n": "3"}, "")
	past := time.Now().Add(-time.Hour)
	var cur domain.Job
	_ = s.Store.Update(context.Background(), storage.KJob, storage.GlobalProject, lost.ID, &cur, func() error {
		cur.State, cur.LeaseOwner, cur.LeaseExpires, cur.Attempts = domain.JobRunning, "gone", &past, 1
		return nil
	})
	if n := s.Jobs.Reap(context.Background()); n != 1 {
		t.Fatalf("reaped %d", n)
	}
	if v := telemetrytest.Value(t, reg, telemetry.MJobLeaseExpired, map[string]string{"kind": "ingest"}); v != 1 {
		t.Fatalf("lease expired = %v", v)
	}
}

type fakeInfoStore struct {
	storage.Store
	info storage.Info
	// skew, when set, puts the store clock this far ahead of the wall clock at each call, so
	// the measured skew does not depend on how long the test took to get there.
	skew time.Duration
}

func (f fakeInfoStore) Info(context.Context) (storage.Info, error) {
	if f.skew != 0 {
		f.info.Now = time.Now().UTC().Add(f.skew)
	}
	return f.info, nil
}

// SF-FR-38 / §13: store-derived gauges: queue depth and lag, sources by state, freshness lag,
// open gaps, unresolved identities, schedule budget usage, backup age and clock skew.
func TestStateMetricsFromStore(t *testing.T) {
	s := newBareSvc(t)
	now := time.Now().UTC()
	s.Now = func() time.Time { return now }
	bg := context.Background()
	src := domain.Source{ID: tSrc, ProjectID: tPrj, State: domain.SrcStreaming, Approved: true, Watermark: now.Add(-90 * time.Second).Format(time.RFC3339Nano),
		Spec: domain.SourceSpec{SourceID: "erp-orders-CANARY"}}
	must(t, s.Store.Put(bg, storage.KSource, tPrj, src.ID, src))
	revoked := domain.Source{ID: "src_01jabcdefghjkmnpqrstvwxyz1", ProjectID: tPrj, State: domain.SrcFailed, Approved: true, Revoked: true}
	must(t, s.Store.Put(bg, storage.KSource, tPrj, revoked.ID, revoked))
	must(t, s.Store.Put(bg, storage.KGap, tPrj, "gap_1", domain.Gap{ID: "gap_1", SourceID: tSrc, Reason: "seq 7..9 missing"}))
	must(t, s.Store.Put(bg, storage.KGap, tPrj, "gap_2", domain.Gap{ID: "gap_2", SourceID: tSrc, Resolved: true}))
	must(t, s.Store.Put(bg, storage.KCandidate, tPrj, "mc-1", domain.MatchCandidate{ID: "mc-1", ProjectID: tPrj, ExternalID: "CUST-CANARY-77", Decision: "pending"}))
	must(t, s.Store.Put(bg, storage.KCandidate, tPrj, "mc-2", domain.MatchCandidate{ID: "mc-2", ProjectID: tPrj, Decision: "accepted"}))
	must(t, s.Store.Put(bg, storage.KSchedule, tPrj, "sch_1", domain.Schedule{ID: "sch_1", ProjectID: tPrj, Approved: true, BudgetRuns: 10, RunsUsed: 4}))
	old := domain.Job{ID: "job_old", ProjectID: tPrj, Kind: "ingest", State: domain.JobQueued, CreatedAt: now.Add(-5 * time.Minute)}
	must(t, s.Store.Create(bg, storage.KJob, storage.GlobalProject, old.ID, old))
	must(t, s.Store.Create(bg, storage.KJob, storage.GlobalProject, "job_new", domain.Job{ID: "job_new", Kind: "reconcile", State: domain.JobQueued, CreatedAt: now}))
	must(t, s.Store.Create(bg, storage.KJob, storage.GlobalProject, "job_run", domain.Job{ID: "job_run", Kind: "reconcile", State: domain.JobRunning, CreatedAt: now}))
	must(t, s.RecordBackupSuccess(bg, now.Add(-2*time.Hour)))
	s.Store = fakeInfoStore{Store: s.Store, info: storage.Info{Backend: "postgres"}, skew: 3 * time.Second}
	if err := s.EnableStateMetrics(0); err != nil {
		t.Fatal(err)
	}
	reg := s.Metrics.Registry()
	check := func(name string, labels map[string]string, want, tol float64) {
		t.Helper()
		if got := telemetrytest.Value(t, reg, name, labels); got < want-tol || got > want+tol {
			t.Errorf("%s%v = %v, want %v", name, labels, got, want)
		}
	}
	check(telemetry.MQueueDepth, map[string]string{"state": "QUEUED"}, 2, 0)
	check(telemetry.MQueueDepth, map[string]string{"state": "RUNNING"}, 1, 0)
	check(telemetry.MQueueOldest, nil, 300, 2)
	check(telemetry.MSources, map[string]string{"state": "STREAMING"}, 1, 0)
	check(telemetry.MSources, map[string]string{"state": "FAILED"}, 0, 0)
	check(telemetry.MSourceLag, map[string]string{"project": tPrj, "source": tSrc}, 90, 2)
	check(telemetry.MSourceOpenGaps, map[string]string{"project": tPrj, "source": tSrc}, 1, 0)
	check(telemetry.MUnresolved, map[string]string{"project": tPrj}, 1, 0)
	check(telemetry.MScheduleRunsUsed, map[string]string{"project": tPrj}, 4, 0)
	check(telemetry.MScheduleRunsBudget, map[string]string{"project": tPrj}, 10, 0)
	check(telemetry.MBackupLastSuccess, nil, float64(now.Add(-2*time.Hour).Unix()), 1)
	check(telemetry.MClockSkew, nil, 3, 0.5)
	check(telemetry.MStateUp, nil, 1, 0)
	if telemetrytest.Value(t, reg, telemetry.MDataDirCapacity, nil) <= 0 {
		t.Error("data dir capacity not measured")
	}
	var buf bytes.Buffer
	mfs, _ := reg.Gather()
	for _, mf := range mfs {
		buf.WriteString(mf.String())
	}
	for _, leak := range []string{"CANARY", "erp-orders", "seq 7..9"} {
		if strings.Contains(buf.String(), leak) {
			t.Fatalf("state metrics leaked %q", leak)
		}
	}
}

// The backup gauge is shared through the metadata store, so every replica reports the same
// last success, and an older record never replaces a newer one.
func TestRecordBackupSuccessKeepsNewest(t *testing.T) {
	s := newBareSvc(t)
	bg := context.Background()
	t1 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	must(t, s.RecordBackupSuccess(bg, t1))
	must(t, s.RecordBackupSuccess(bg, t1.Add(-time.Hour)))
	got, ok := s.lastBackup(bg)
	if !ok || !got.Equal(t1) {
		t.Fatalf("last backup %v %v", got, ok)
	}
}

// Every service enum that ends up in a metric label is in the telemetry value sets, so no
// real value is folded into "other".
func TestTelemetryEnumsCoverServiceEnums(t *testing.T) {
	c := newBareSvc(t).Capabilities(context.Background())
	for _, v := range c.Categories {
		if !slices.Contains(telemetry.Categories, v) {
			t.Errorf("category %s missing", v)
		}
	}
	for _, v := range c.Verdicts {
		if !slices.Contains(telemetry.Verdicts, v) {
			t.Errorf("verdict %s missing", v)
		}
	}
	for _, v := range append(c.ErrorCodes, CodeNotFound, CodeUnauthenticated) {
		if !slices.Contains(telemetry.ErrorCodes, v) {
			t.Errorf("error code %s missing", v)
		}
	}
	for _, v := range []string{domain.SrcCreated, domain.SrcValidating, domain.SrcSnapshotting, domain.SrcStreaming, domain.SrcPaused, domain.SrcGapDetected,
		domain.SrcQuarantined, domain.SrcStopping, domain.SrcStopped, domain.SrcFailed} {
		if !slices.Contains(telemetry.SourceStates, v) {
			t.Errorf("source state %s missing", v)
		}
	}
	for k := range NewJobs(newBareSvc(t)).handlers {
		if !slices.Contains(telemetry.JobKinds, k) {
			t.Errorf("job kind %s missing", k)
		}
	}
	if !slices.Equal(telemetry.Pools, KnownPools) {
		t.Errorf("metric pools %v differ from worker pools %v", telemetry.Pools, KnownPools)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil && !errors.Is(err, storage.ErrConflict) {
		t.Fatal(err)
	}
}
