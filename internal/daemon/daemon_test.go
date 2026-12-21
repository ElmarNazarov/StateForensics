package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func newSvc(t *testing.T) *service.Service {
	t.Helper()
	st, err := storage.NewFileStore("")
	if err != nil {
		t.Fatal(err)
	}
	return service.New(st, cas.FS{Root: t.TempDir()}, engine.New(), service.Config{DataDir: t.TempDir()})
}

// TestConnectorPollsEveryStreamingSource: the poller must page past the store's 1000-item
// list limit, otherwise sources sorted later are silently never polled.
func TestConnectorPollsEveryStreamingSource(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	for i := 0; i < 1002; i++ {
		src := domain.Source{ID: fmt.Sprintf("src_%04d", i), ProjectID: fmt.Sprintf("p%d", i%3), State: domain.SrcStreaming, Approved: true}
		if i == 0 {
			src.State = domain.SrcStopped
		}
		if err := svc.Store.Put(ctx, storage.KSource, src.ProjectID, src.ID, src); err != nil {
			t.Fatal(err)
		}
	}
	polled := pollStreaming(ctx, svc, time.Minute)
	if len(polled) != 1001 {
		t.Fatalf("streaming source beyond the first page was not polled: %d of 1001", len(polled))
	}
}

// A source whose last ingest job has not finished is not polled again, so two jobs never
// read the same stream concurrently; it is polled once that job ends.
func TestConnectorSkipsSourceWithIngestInFlight(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	for _, id := range []string{"src_a", "src_b"} {
		if err := svc.Store.Put(ctx, storage.KSource, "p1", id, domain.Source{ID: id, ProjectID: "p1", State: domain.SrcStreaming, Approved: true}); err != nil {
			t.Fatal(err)
		}
	}
	job := domain.Job{ID: "job_1", ProjectID: "p1", Kind: "ingest", State: domain.JobRunning, Input: []byte(`{"source_id":"src_a","max_pages":16}`)}
	if err := svc.Store.Put(ctx, storage.KJob, storage.GlobalProject, job.ID, job); err != nil {
		t.Fatal(err)
	}
	polled := pollStreaming(ctx, svc, time.Minute)
	if len(polled) != 1 || polled[0] != "src_b" {
		t.Fatalf("source with a running ingest must be skipped, polled %v", polled)
	}
	job.State = domain.JobSucceeded
	_ = svc.Store.Put(ctx, storage.KJob, storage.GlobalProject, job.ID, job)
	// src_b now has the job queued by the first poll; src_a's job has finished.
	if polled = pollStreaming(ctx, svc, 2*time.Minute); len(polled) != 1 || polled[0] != "src_a" {
		t.Fatalf("finished ingest must not block the source and a queued one must, polled %v", polled)
	}
}

// TestBootstrapAdminIssuesOnlyOnce: pods with their own (emptyDir) data directory share one
// metadata store; restarts and replicas must not each mint another 90-day admin token.
func TestBootstrapAdminIssuesOnlyOnce(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	pod1, pod2 := t.TempDir(), t.TempDir()
	for _, dir := range []string{pod1, pod2, pod1} {
		if err := BootstrapAdmin(ctx, svc, dir, "admin"); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(pod1, "bootstrap-admin.token")) // emptyDir lost on restart
	}
	var toks []domain.APIToken
	if _, err := svc.Store.List(ctx, storage.KToken, storage.GlobalProject, storage.ListQuery{}, &toks); err != nil {
		t.Fatal(err)
	}
	if len(toks) != 1 {
		t.Fatalf("bootstrap must issue exactly one admin token, got %d", len(toks))
	}
	if _, err := os.Stat(filepath.Join(pod2, "bootstrap-admin.token")); err == nil {
		t.Fatal("a pod that did not issue the token must not write a token file")
	}
}

// A streaming adapter whose last read failed or found a
// gap is still polled, so a transient error or a quarantined record does not end ingestion.
// Snapshot sources in those states, and unapproved or revoked sources, are not polled.
func TestConnectorKeepsPollingFailedStreamingSources(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	srcs := []domain.Source{
		{ID: "src_failed_kafka", ProjectID: "p", State: domain.SrcFailed, Approved: true, Spec: domain.SourceSpec{Adapter: "kafka-v1"}},
		{ID: "src_gap_debezium", ProjectID: "p", State: domain.SrcGapDetected, Approved: true, Spec: domain.SourceSpec{Adapter: "debezium-postgres-v1"}},
		{ID: "src_failed_csv", ProjectID: "p", State: domain.SrcFailed, Approved: true, Spec: domain.SourceSpec{Adapter: "csv-v1"}},
		{ID: "src_failed_revoked", ProjectID: "p", State: domain.SrcFailed, Approved: true, Revoked: true, Spec: domain.SourceSpec{Adapter: "kafka-v1"}},
		{ID: "src_paused_kafka", ProjectID: "p", State: domain.SrcPaused, Approved: true, Spec: domain.SourceSpec{Adapter: "kafka-v1"}},
	}
	for _, src := range srcs {
		if err := svc.Store.Put(ctx, storage.KSource, src.ProjectID, src.ID, src); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]bool{}
	for _, id := range pollStreaming(ctx, svc, time.Minute) {
		got[id] = true
	}
	if !got["src_failed_kafka"] || !got["src_gap_debezium"] || len(got) != 2 {
		t.Fatalf("polled %v, want exactly the failed kafka and gap debezium sources", got)
	}
}

// A streaming source whose reads keep failing is polled with exponential backoff, capped,
// and polled every interval again once a read succeeds (the failure count is reset).
func TestStreamBackoff(t *testing.T) {
	cases := []struct {
		interval time.Duration
		failures int
		want     time.Duration
	}{
		{time.Minute, 0, 0}, {time.Minute, 1, time.Minute}, {time.Minute, 2, 2 * time.Minute}, {time.Minute, 3, 4 * time.Minute},
		{time.Minute, 10, maxStreamBackoff}, {time.Minute, 1000, maxStreamBackoff}, {time.Hour, 5, time.Hour},
	}
	for _, c := range cases {
		if got := StreamBackoff(c.interval, c.failures); got != c.want {
			t.Errorf("StreamBackoff(%s, %d) = %s, want %s", c.interval, c.failures, got, c.want)
		}
	}
}

func TestConnectorBacksOffFailingStreamingSources(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	svc.Now = func() time.Time { return now }
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	srcs := []domain.Source{
		// Third failure in a row one minute ago: the next poll waits 4 minutes.
		{ID: "src_backing_off", ProjectID: "p", State: domain.SrcStreaming, Approved: true, Spec: domain.SourceSpec{Adapter: "kafka-v1"}, ConsecutiveFailures: 3, LastFailedAt: ago(time.Minute)},
		// Same failures, but the backoff has elapsed.
		{ID: "src_backoff_elapsed", ProjectID: "p", State: domain.SrcFailed, Approved: true, Spec: domain.SourceSpec{Adapter: "kafka-v1"}, ConsecutiveFailures: 3, LastFailedAt: ago(5 * time.Minute)},
		// One failure: polled at the normal interval.
		{ID: "src_one_failure", ProjectID: "p", State: domain.SrcStreaming, Approved: true, Spec: domain.SourceSpec{Adapter: "kafka-v1"}, ConsecutiveFailures: 1, LastFailedAt: ago(time.Minute)},
		{ID: "src_healthy", ProjectID: "p", State: domain.SrcStreaming, Approved: true, Spec: domain.SourceSpec{Adapter: "kafka-v1"}},
	}
	for _, src := range srcs {
		if err := svc.Store.Put(ctx, storage.KSource, src.ProjectID, src.ID, src); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]bool{}
	for _, id := range pollStreaming(ctx, svc, time.Minute) {
		got[id] = true
	}
	if got["src_backing_off"] || !got["src_backoff_elapsed"] || !got["src_one_failure"] || !got["src_healthy"] || len(got) != 3 {
		t.Fatalf("polled %v, want all but the source still backing off", got)
	}
}

// SF-FR-38: the connector counts its polls, so a connector that stops submitting is visible.
func TestConnectorCountsPolls(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	src := domain.Source{ID: "src_01jabcdefghjkmnpqrstvwxyz0", ProjectID: "prj_01jabcdefghjkmnpqrstvwxyz0", State: domain.SrcStreaming, Approved: true}
	if err := svc.Store.Put(ctx, storage.KSource, src.ProjectID, src.ID, src); err != nil {
		t.Fatal(err)
	}
	pollStreaming(ctx, svc, time.Minute)
	mfs, err := svc.Metrics.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	var submitted float64
	for _, mf := range mfs {
		if mf.GetName() == "sf_connector_polls_total" {
			for _, m := range mf.GetMetric() {
				if m.GetLabel()[0].GetValue() == "submitted" {
					submitted = m.GetCounter().GetValue()
				}
			}
		}
	}
	if submitted != 1 {
		t.Fatalf("connector polls submitted = %v, want 1", submitted)
	}
}
