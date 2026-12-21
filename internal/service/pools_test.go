package service

import (
	"context"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func jobState(t *testing.T, s *Service, id string) domain.Job {
	t.Helper()
	var j domain.Job
	if err := s.Store.Get(context.Background(), storage.KJob, storage.GlobalProject, id, &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func alice() context.Context {
	return auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user"})
}

// Rehearsals belong to the lab pool, everything else to the core pool; the pool is recorded
// on the job when it is submitted.
func TestJobPoolRecordedAtSubmit(t *testing.T) {
	s := newBareSvc(t)
	if s.Jobs.PoolOf("rehearse") != PoolLab || s.Jobs.PoolOf("experiment") != PoolLab || s.Jobs.PoolOf("ingest") != PoolCore || s.Jobs.PoolOf("reconcile") != PoolCore {
		t.Fatal("built-in kinds must map rehearse to lab and ingest/reconcile to core")
	}
	s.Jobs.Register("t-lab", func(context.Context, *domain.Job) (any, error) { return nil, nil })
	s.Jobs.SetPool("t-lab", PoolLab)
	job, err := s.Jobs.Submit(alice(), "prj-a", "t-lab", map[string]int{"n": 1}, "")
	if err != nil {
		t.Fatal(err)
	}
	if job.Pool != PoolLab || jobState(t, s, job.ID).Pool != PoolLab {
		t.Fatalf("pool not recorded: %q", job.Pool)
	}
}

// A core worker never claims a lab job and a lab worker never claims a core job; each runs
// only its own pool.
func TestWorkerRunsOnlyItsPools(t *testing.T) {
	s := newBareSvc(t)
	ran := map[string]string{}
	for _, k := range []string{"t-lab", "t-core"} {
		s.Jobs.Register(k, func(_ context.Context, job *domain.Job) (any, error) { ran[job.Kind] = job.LeaseOwner; return nil, nil })
	}
	s.Jobs.SetPool("t-lab", PoolLab)
	lab, _ := s.Jobs.Submit(alice(), "prj-a", "t-lab", map[string]int{"n": 1}, "")
	core, _ := s.Jobs.Submit(alice(), "prj-a", "t-core", map[string]int{"n": 1}, "")

	s.Jobs.Pools = []string{PoolCore}
	if s.Jobs.execute(context.Background(), lab.ID, "core-1") {
		t.Fatal("core worker claimed a lab job")
	}
	if got := jobState(t, s, lab.ID); got.State != domain.JobQueued || got.Attempts != 0 {
		t.Fatalf("lab job must stay queued and untouched, got %s/%d", got.State, got.Attempts)
	}
	if !s.Jobs.execute(context.Background(), core.ID, "core-1") || jobState(t, s, core.ID).State != domain.JobSucceeded {
		t.Fatal("core worker must run the core job")
	}
	if q := s.Jobs.queued(context.Background()); len(q) != 0 {
		t.Fatalf("core worker must not list lab jobs, got %d", len(q))
	}

	s.Jobs.Pools = []string{PoolLab}
	if q := s.Jobs.queued(context.Background()); len(q) != 1 || q[0].ID != lab.ID {
		t.Fatalf("lab worker must list exactly the lab job, got %v", q)
	}
	if !s.Jobs.execute(context.Background(), lab.ID, "lab-1") || jobState(t, s, lab.ID).State != domain.JobSucceeded {
		t.Fatal("lab worker must run the lab job")
	}
}

// A job queued before pools existed (no pool field) is served by the pool of its kind.
func TestLegacyJobWithoutPoolIsServedByItsKindPool(t *testing.T) {
	s := newBareSvc(t)
	s.Jobs.Register("t-core", func(context.Context, *domain.Job) (any, error) { return nil, nil })
	job, _ := s.Jobs.Submit(alice(), "prj-a", "t-core", map[string]int{"n": 1}, "")
	var cur domain.Job
	_ = s.Store.Update(context.Background(), storage.KJob, storage.GlobalProject, job.ID, &cur, func() error { cur.Pool = ""; return nil })
	s.Jobs.Pools = []string{PoolLab}
	if len(s.Jobs.queued(context.Background())) != 0 {
		t.Fatal("lab worker must not list a legacy core job")
	}
	s.Jobs.Pools = []string{PoolCore}
	if q := s.Jobs.queued(context.Background()); len(q) != 1 {
		t.Fatalf("core worker must list the legacy core job, got %d", len(q))
	}
}

// blockingKind registers a job kind whose handler waits for release; started reports each run.
func blockingKind(s *Service, kind string) (started chan string, release chan struct{}) {
	started, release = make(chan string, 8), make(chan struct{})
	s.Jobs.Register(kind, func(_ context.Context, job *domain.Job) (any, error) {
		started <- job.ID
		<-release
		return nil, nil
	})
	return started, release
}

// The per-project running quota holds across workers: while one job of the project runs, a
// second one stays queued, and another project is unaffected. The slot frees when the job ends.
func TestProjectRunningQuota(t *testing.T) {
	s := newBareSvc(t)
	s.Jobs.Quota = Quota{ProjectRunning: 1}
	started, release := blockingKind(s, "t-block")
	s.Jobs.Register("t-quick", func(context.Context, *domain.Job) (any, error) { return nil, nil })
	a1, _ := s.Jobs.Submit(alice(), "prj-a", "t-block", map[string]int{"n": 1}, "")
	a2, _ := s.Jobs.Submit(alice(), "prj-a", "t-quick", map[string]int{"n": 2}, "")
	b1, _ := s.Jobs.Submit(alice(), "prj-b", "t-quick", map[string]int{"n": 3}, "")
	done := make(chan bool)
	go func() { done <- s.Jobs.execute(context.Background(), a1.ID, "worker-a") }()
	<-started
	if s.Jobs.execute(context.Background(), a2.ID, "worker-b") {
		t.Fatal("second job of prj-a ran past the project quota")
	}
	if jobState(t, s, a2.ID).State != domain.JobQueued {
		t.Fatal("job refused by quota must stay queued")
	}
	if !s.Jobs.execute(context.Background(), b1.ID, "worker-b") {
		t.Fatal("another project must not be limited by prj-a's quota")
	}
	close(release)
	if !<-done {
		t.Fatal("first job did not run")
	}
	if !s.Jobs.execute(context.Background(), a2.ID, "worker-b") || jobState(t, s, a2.ID).State != domain.JobSucceeded {
		t.Fatal("quota slot must be free once the first job ended")
	}
}

// The per-pool running quota bounds concurrent lab rehearsals across workers.
func TestPoolRunningQuota(t *testing.T) {
	s := newBareSvc(t)
	s.Jobs.Quota = Quota{PoolRunning: map[string]int{PoolLab: 1}}
	started, release := blockingKind(s, "t-lab")
	s.Jobs.SetPool("t-lab", PoolLab)
	s.Jobs.Register("t-core", func(context.Context, *domain.Job) (any, error) { return nil, nil })
	l1, _ := s.Jobs.Submit(alice(), "prj-a", "t-lab", map[string]int{"n": 1}, "")
	l2, _ := s.Jobs.Submit(alice(), "prj-b", "t-lab", map[string]int{"n": 2}, "")
	c1, _ := s.Jobs.Submit(alice(), "prj-b", "t-core", map[string]int{"n": 3}, "")
	done := make(chan struct{})
	go func() { defer close(done); s.Jobs.execute(context.Background(), l1.ID, "lab-1") }()
	<-started
	if s.Jobs.execute(context.Background(), l2.ID, "lab-2") {
		t.Fatal("second lab job ran past the lab pool quota")
	}
	if !s.Jobs.execute(context.Background(), c1.ID, "core-1") {
		t.Fatal("the core pool must not be limited by the lab quota")
	}
	close(release)
	<-done // the first job finishes writing before the test directory is removed
}

// A crashed worker's quota slot is a lease: it frees itself after the lease TTL.
func TestQuotaSlotOfCrashedWorkerExpires(t *testing.T) {
	s := newBareSvc(t)
	s.Jobs.LeaseTTL = 300 * time.Millisecond
	s.Jobs.Quota = Quota{ProjectRunning: 1}
	s.Jobs.Register("t-quick", func(context.Context, *domain.Job) (any, error) { return nil, nil })
	job, _ := s.Jobs.Submit(alice(), "prj-a", "t-quick", map[string]int{"n": 1}, "")
	if ok, _ := s.Store.AcquireLease(context.Background(), "quota:project:prj-a:0", "crashed#exe", s.Jobs.LeaseTTL); !ok {
		t.Fatal("setup: could not take the slot")
	}
	if s.Jobs.execute(context.Background(), job.ID, "worker-a") {
		t.Fatal("slot held by the crashed worker must block until it expires")
	}
	time.Sleep(400 * time.Millisecond)
	if !s.Jobs.execute(context.Background(), job.ID, "worker-a") {
		t.Fatal("expired slot must be reusable")
	}
}

// The queued quota refuses a submission beyond the limit with RESOURCE_LIMIT (HTTP 429) and
// leaves the idempotency key unclaimed, so the same request succeeds once the queue drains.
func TestProjectQueuedQuotaRefusesSubmit(t *testing.T) {
	s := newBareSvc(t)
	s.Jobs.Quota = Quota{ProjectQueued: 2}
	s.Jobs.Register("t-quick", func(context.Context, *domain.Job) (any, error) { return nil, nil })
	first, _ := s.Jobs.Submit(alice(), "prj-a", "t-quick", map[string]int{"n": 1}, "")
	if _, err := s.Jobs.Submit(alice(), "prj-a", "t-quick", map[string]int{"n": 2}, ""); err != nil {
		t.Fatal(err)
	}
	_, err := s.Jobs.Submit(alice(), "prj-a", "t-quick", map[string]int{"n": 3}, "k3")
	if e := AsError(err); err == nil || e.Code != CodeResourceLimit || e.Status != 429 {
		t.Fatalf("third queued job must be refused with RESOURCE_LIMIT/429, got %v", err)
	}
	if _, err := s.Jobs.Submit(alice(), "prj-b", "t-quick", map[string]int{"n": 3}, ""); err != nil {
		t.Fatalf("another project has its own queue quota: %v", err)
	}
	if !s.Jobs.execute(context.Background(), first.ID, "worker-a") {
		t.Fatal("run one job to make room")
	}
	if _, err := s.Jobs.Submit(alice(), "prj-a", "t-quick", map[string]int{"n": 3}, "k3"); err != nil {
		t.Fatalf("the refused request must succeed unchanged once there is room: %v", err)
	}
}

func TestParsePoolsAndQuota(t *testing.T) {
	if p, err := ParsePools(""); err != nil || p != nil {
		t.Fatal("empty pools means every pool")
	}
	if p, err := ParsePools("all"); err != nil || p != nil {
		t.Fatal("all means every pool")
	}
	if p, err := ParsePools(" lab , core,lab"); err != nil || len(p) != 2 || p[0] != PoolLab || p[1] != PoolCore {
		t.Fatalf("got %v %v", p, err)
	}
	if _, err := ParsePools("gpu"); err == nil {
		t.Fatal("unknown pool must be refused")
	}
	q, err := ParseQuota("4", "100", "core=8, lab=2")
	if err != nil || q.ProjectRunning != 4 || q.ProjectQueued != 100 || q.PoolRunning[PoolCore] != 8 || q.PoolRunning[PoolLab] != 2 {
		t.Fatalf("got %+v %v", q, err)
	}
	for _, bad := range [][3]string{{"-1", "", ""}, {"x", "", ""}, {"", "", "gpu=1"}, {"", "", "lab"}, {"", "", "lab=-2"}} {
		if _, err := ParseQuota(bad[0], bad[1], bad[2]); err == nil {
			t.Fatalf("%v must be refused", bad)
		}
	}
	if q, err := ParseQuota("", "", ""); err != nil || q.ProjectRunning != 0 || q.PoolRunning != nil {
		t.Fatal("empty quota means unlimited")
	}
}
