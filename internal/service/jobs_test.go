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

// lease ownership is per execution, not per worker id. Another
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
