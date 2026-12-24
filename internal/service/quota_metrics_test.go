package service

import (
	"context"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

// §13 alerts on quotas: a submission refused by the queued quota and a queued job held back
// by a full running quota are counted, by quota, so an operator can alert on them.
func TestQuotaRefusalsAndDeferralsAreCounted(t *testing.T) {
	s := newBareSvc(t)
	reg := s.Metrics.Registry()
	s.Jobs.Quota = Quota{ProjectQueued: 1}
	s.Jobs.Register("t-quick", func(context.Context, *domain.Job) (any, error) { return nil, nil })
	if _, err := s.Jobs.Submit(alice(), tPrj, "t-quick", map[string]int{"n": 1}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Jobs.Submit(alice(), tPrj, "t-quick", map[string]int{"n": 2}, ""); err == nil {
		t.Fatal("second queued job must be refused")
	}
	if v := telemetrytest.Value(t, reg, telemetry.MQuotaRefused, map[string]string{"quota": "project_queued"}); v != 1 {
		t.Fatalf("refused project_queued = %v, want 1", v)
	}

	s2 := newBareSvc(t)
	reg2 := s2.Metrics.Registry()
	s2.Jobs.Quota = Quota{ProjectRunning: 1, PoolRunning: map[string]int{PoolLab: 1}}
	started, release := blockingKind(s2, "t-block")
	s2.Jobs.Register("t-quick", func(context.Context, *domain.Job) (any, error) { return nil, nil })
	a1, _ := s2.Jobs.Submit(alice(), tPrj, "t-block", map[string]int{"n": 1}, "")
	a2, _ := s2.Jobs.Submit(alice(), tPrj, "t-quick", map[string]int{"n": 2}, "")
	done := make(chan struct{})
	go func() { defer close(done); s2.Jobs.execute(context.Background(), a1.ID, "worker-a") }()
	<-started
	if s2.Jobs.execute(context.Background(), a2.ID, "worker-b") {
		t.Fatal("second job ran past the project running quota")
	}
	if v := telemetrytest.Value(t, reg2, telemetry.MQuotaDeferred, map[string]string{"quota": "project_running"}); v != 1 {
		t.Errorf("deferred project_running = %v, want 1", v)
	}
	if v := telemetrytest.Value(t, reg2, telemetry.MQuotaDeferred, map[string]string{"quota": "pool_running"}); v != 0 {
		t.Errorf("deferred pool_running = %v, want 0 (the core pool has no quota)", v)
	}
	close(release)
	<-done
}

// §13: store-derived quota usage gauges (running jobs per pool and per project, queued jobs
// per project, each divided by its configured limit) let an alert fire before a quota is full.
// No gauge is reported for a quota that is not configured.
func TestQuotaUsageGauges(t *testing.T) {
	s := newBareSvc(t)
	now := time.Now().UTC()
	s.Now = func() time.Time { return now }
	bg := context.Background()
	s.Jobs.Quota = Quota{ProjectRunning: 4, ProjectQueued: 10, PoolRunning: map[string]int{PoolLab: 2}}
	put := func(id, kind, pool, state string) {
		t.Helper()
		must(t, s.Store.Create(bg, storage.KJob, storage.GlobalProject, id, domain.Job{ID: id, ProjectID: tPrj, Kind: kind, Pool: pool, State: state, CreatedAt: now}))
	}
	put("job_r1", "rehearse", PoolLab, domain.JobRunning)
	put("job_r2", "reconcile", PoolCore, domain.JobRunning)
	put("job_r3", "reconcile", PoolCore, domain.JobRunning)
	put("job_q1", "reconcile", PoolCore, domain.JobQueued)
	put("job_q2", "ingest", PoolCore, domain.JobQueued)
	if err := s.EnableStateMetrics(0); err != nil {
		t.Fatal(err)
	}
	reg := s.Metrics.Registry()
	check := func(name string, labels map[string]string, want float64) {
		t.Helper()
		if got := telemetrytest.Value(t, reg, name, labels); got < want-1e-9 || got > want+1e-9 {
			t.Errorf("%s%v = %v, want %v", name, labels, got, want)
		}
	}
	check(telemetry.MQuotaPoolUsage, map[string]string{"pool": "lab"}, 0.5)
	check(telemetry.MQuotaProjectUsage, map[string]string{"project": tPrj, "quota": "running"}, 0.75)
	check(telemetry.MQuotaProjectUsage, map[string]string{"project": tPrj, "quota": "queued"}, 0.2)
	mfs, _ := reg.Gather()
	for _, mf := range mfs {
		if mf.GetName() != telemetry.MQuotaPoolUsage {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "pool" && l.GetValue() == "core" {
					t.Error("no usage gauge for the core pool, which has no quota")
				}
			}
		}
	}
}

// §13 alerts on leases: a heartbeat that finds its job lease taken by another owner counts a
// renewal failure (reason lost) and cancels the handler.
func TestLeaseRenewFailureIsCounted(t *testing.T) {
	s := newBareSvc(t)
	reg := s.Metrics.Registry()
	s.Jobs.LeaseTTL = 150 * time.Millisecond
	running := make(chan string, 1)
	s.Jobs.Register("ingest", func(ctx context.Context, job *domain.Job) (any, error) {
		running <- job.LeaseOwner
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return nil, nil
		}
	})
	job, err := s.Jobs.Submit(alice(), tPrj, "ingest", map[string]int{"n": 1}, "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); s.Jobs.execute(context.Background(), job.ID, "worker-a") }()
	owner := <-running
	bg := context.Background()
	// The worker's heartbeat re-acquires its lease, so it can win the gap between the release
	// and the intruder's acquire (likelier with a coarse timer, as on Windows): retry until the
	// intruder holds it.
	taken := false
	for i := 0; i < 50 && !taken; i++ {
		must(t, s.Store.ReleaseLease(bg, "job:"+job.ID, owner))
		ok, err := s.Store.AcquireLease(bg, "job:"+job.ID, "intruder#exe", time.Minute)
		if err != nil {
			t.Fatalf("setup: could not take the lease: %v", err)
		}
		taken = ok
	}
	if !taken {
		t.Fatal("setup: the worker kept re-taking its lease")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the handler was not cancelled after the lease was lost")
	}
	if v := telemetrytest.Value(t, reg, telemetry.MJobLeaseRenewFailures, map[string]string{"kind": "ingest", "reason": "lost"}); v < 1 {
		t.Fatalf("lease renew failures (lost) = %v, want >= 1", v)
	}
}
