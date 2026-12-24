package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// newBareSvc builds a service without the engine for job-queue tests.
func newBareSvc(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(st, cas.FS{Root: dir + "/cas"}, engine.New(), Config{DataDir: dir})
}

// A worker that lost its lease must not overwrite the state written by the new owner.
func TestJobLostLeaseDoesNotOverwriteNewOwner(t *testing.T) {
	s := newBareSvc(t)
	s.Jobs.Register("test-lost-lease", func(ctx context.Context, job *domain.Job) (any, error) {
		// Simulate the reaper re-queuing the job and worker B claiming it meanwhile.
		var cur domain.Job
		if err := s.Store.Update(context.Background(), storage.KJob, storage.GlobalProject, job.ID, &cur, func() error {
			exp := s.Now().Add(time.Minute)
			cur.State, cur.LeaseOwner, cur.LeaseExpires = domain.JobRunning, "worker-b", &exp
			return nil
		}); err != nil {
			return nil, err
		}
		return nil, context.Canceled // A's heartbeat lost the lease and cancelled the handler
	})
	ctx := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user"})
	job, err := s.Jobs.Submit(ctx, "prj-x", "test-lost-lease", map[string]string{"a": "b"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Jobs.execute(context.Background(), job.ID, "worker-a") {
		t.Fatal("worker A should have claimed the job")
	}
	var got domain.Job
	if err := s.Store.Get(context.Background(), storage.KJob, storage.GlobalProject, job.ID, &got); err != nil {
		t.Fatal(err)
	}
	if got.State != domain.JobRunning || got.LeaseOwner != "worker-b" {
		t.Fatalf("stale worker overwrote the job: state=%s owner=%q", got.State, got.LeaseOwner)
	}
}

// In local (inline) mode, cancelling the caller's context (Ctrl-C) must stop the handler
// promptly and record the job as CANCELLED.
func TestInlineJobObservesCallerCancellation(t *testing.T) {
	s := newBareSvc(t)
	s.Jobs.Inline = true
	s.Jobs.Register("test-block", func(ctx context.Context, job *domain.Job) (any, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return "finished", nil
		}
	})
	base := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user"})
	ctx, cancel := context.WithCancel(base)
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	job, err := s.Jobs.Submit(ctx, "prj-x", "test-block", map[string]string{"a": "b"}, "")
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("inline job ignored cancellation for %s", d)
	}
	var got domain.Job
	if err := s.Store.Get(context.Background(), storage.KJob, storage.GlobalProject, job.ID, &got); err != nil {
		t.Fatal(err)
	}
	if got.State != domain.JobCancelled {
		t.Fatalf("job state = %s, want CANCELLED", got.State)
	}
}

// Lease ownership is per execution, not per worker id. Another
// execution in the same process (same owner id) can neither re-enter the running job's
// lease nor pass its final-write ownership check.
func TestJobLeaseIsPerExecution(t *testing.T) {
	s := newBareSvc(t)
	var reentered bool
	var recorded string
	s.Jobs.Register("test-exec-token", func(ctx context.Context, job *domain.Job) (any, error) {
		var cur domain.Job
		if err := s.Store.Get(context.Background(), storage.KJob, storage.GlobalProject, job.ID, &cur); err != nil {
			return nil, err
		}
		recorded = cur.LeaseOwner
		ok, err := s.Store.AcquireLease(context.Background(), "job:"+job.ID, "worker-a", time.Minute)
		reentered = ok && err == nil
		// Simulate the reaper re-queuing and a sibling goroutine of worker-a claiming it.
		if err := s.Store.Update(context.Background(), storage.KJob, storage.GlobalProject, job.ID, &cur, func() error {
			exp := s.Now().Add(time.Minute)
			cur.State, cur.LeaseOwner, cur.LeaseExpires = domain.JobRunning, "worker-a#sibling", &exp
			return nil
		}); err != nil {
			return nil, err
		}
		return "stale", nil
	})
	ctx := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user"})
	job, err := s.Jobs.Submit(ctx, "prj-x", "test-exec-token", map[string]string{"a": "c"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Jobs.execute(context.Background(), job.ID, "worker-a") {
		t.Fatal("worker A should have claimed the job")
	}
	if recorded == "worker-a" || recorded == "" {
		t.Fatalf("lease owner must be a per-execution token, got %q", recorded)
	}
	if reentered {
		t.Fatal("another execution with the same worker id re-entered the lease")
	}
	var got domain.Job
	if err := s.Store.Get(context.Background(), storage.KJob, storage.GlobalProject, job.ID, &got); err != nil {
		t.Fatal(err)
	}
	if got.State != domain.JobRunning || got.LeaseOwner != "worker-a#sibling" {
		t.Fatalf("stale execution overwrote the job: state=%s owner=%q", got.State, got.LeaseOwner)
	}
}

// TestReaperRequeuesExpiredLease (SF-FR-38): a worker that crashed mid-job stops renewing its
// lease. The reaper leaves the job alone while the lease is live, re-queues it once the lease
// expired, another worker then claims and finishes it, and a job whose attempts are exhausted
// is failed instead of re-queued.
func TestReaperRequeuesExpiredLease(t *testing.T) {
	s := newBareSvc(t)
	s.Jobs.LeaseTTL = 200 * time.Millisecond
	runs := 0
	s.Jobs.Register("test-reap", func(ctx context.Context, job *domain.Job) (any, error) {
		runs++
		return map[string]int{"attempt": job.Attempts}, nil
	})
	ctx := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user"})
	crash := func(id string) {
		t.Helper()
		// Worker A claimed the job (store lease + RUNNING with a lease expiry) and then died.
		owner := "worker-a#crashed"
		if ok, err := s.Store.AcquireLease(ctx, "job:"+id, owner, s.Jobs.LeaseTTL); err != nil || !ok {
			t.Fatalf("crashed worker lease: %v %v", ok, err)
		}
		var cur domain.Job
		if err := s.Store.Update(ctx, storage.KJob, storage.GlobalProject, id, &cur, func() error {
			exp := s.Now().Add(s.Jobs.LeaseTTL)
			cur.State, cur.LeaseOwner, cur.LeaseExpires, cur.Attempts = domain.JobRunning, owner, &exp, cur.Attempts+1
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(id string) domain.Job {
		t.Helper()
		var j domain.Job
		if err := s.Store.Get(ctx, storage.KJob, storage.GlobalProject, id, &j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	job, err := s.Jobs.Submit(ctx, "prj-x", "test-reap", map[string]string{"a": "b"}, "")
	if err != nil {
		t.Fatal(err)
	}
	crash(job.ID)
	if n := s.Jobs.Reap(ctx); n != 0 {
		t.Fatalf("reaper re-queued %d jobs whose lease is still live", n)
	}
	if s.Jobs.execute(ctx, job.ID, "worker-b") {
		t.Fatal("another worker must not claim a job whose lease is live")
	}
	time.Sleep(2 * s.Jobs.LeaseTTL)
	if n := s.Jobs.Reap(ctx); n != 1 {
		t.Fatalf("reaper re-queued %d jobs, want the one whose lease expired", n)
	}
	got := get(job.ID)
	if got.State != domain.JobQueued || got.LeaseOwner != "" || got.LeaseExpires != nil {
		t.Fatalf("after reap: state=%s owner=%q expires=%v", got.State, got.LeaseOwner, got.LeaseExpires)
	}
	if last := got.Events[len(got.Events)-1]; last.Type != "reaper" {
		t.Fatalf("reap must be recorded as a job event, last event %+v", last)
	}
	if !s.Jobs.execute(ctx, job.ID, "worker-b") {
		t.Fatal("worker B should claim the re-queued job")
	}
	got = get(job.ID)
	if got.State != domain.JobSucceeded || got.Attempts != 2 || runs != 1 {
		t.Fatalf("after re-run: state=%s attempts=%d runs=%d", got.State, got.Attempts, runs)
	}
	if n := s.Jobs.Reap(ctx); n != 0 {
		t.Fatalf("reaper touched a finished job (%d)", n)
	}

	// Attempts exhausted: the reaper fails the job instead of re-queuing it forever.
	s.Jobs.MaxAttempts = 1
	job2, err := s.Jobs.Submit(ctx, "prj-x", "test-reap", map[string]string{"a": "c"}, "")
	if err != nil {
		t.Fatal(err)
	}
	crash(job2.ID)
	time.Sleep(2 * s.Jobs.LeaseTTL)
	if n := s.Jobs.Reap(ctx); n != 1 {
		t.Fatalf("reap exhausted job: %d", n)
	}
	if got := get(job2.ID); got.State != domain.JobFailed || got.ErrorCode != CodeInternal {
		t.Fatalf("exhausted job: state=%s code=%s", got.State, got.ErrorCode)
	}
}
