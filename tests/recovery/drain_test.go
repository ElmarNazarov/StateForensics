package recovery_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func bareService(t *testing.T, st storage.Store) *service.Service {
	t.Helper()
	dir := t.TempDir()
	return service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir})
}

func jobState(t *testing.T, st storage.Store, id string) domain.Job {
	t.Helper()
	var j domain.Job
	if err := st.Get(context.Background(), storage.KJob, storage.GlobalProject, id, &j); err != nil {
		t.Fatal(err)
	}
	return j
}

// §17.3 / §17.4 graceful drain: a worker that receives the shutdown signal while a job runs
// lets that job finish (its handler is not cancelled, its result is written), does not
// return before it finished, and takes no queued job after the signal.
func TestGracefulDrainFinishesInFlightAndTakesNoNewJobs(t *testing.T) {
	st, _ := storage.NewFileStore("")
	svc := bareService(t, st)
	started, release := make(chan string, 8), make(chan struct{})
	var cancelled atomic.Bool
	svc.Jobs.Register("slow", func(ctx context.Context, job *domain.Job) (any, error) {
		started <- job.ID
		select {
		case <-release:
		case <-ctx.Done():
			cancelled.Store(true)
		}
		return map[string]bool{"done": true}, nil
	})
	ctx := principal("alice")
	inflight, err := svc.Jobs.Submit(ctx, "prj-drain", "slow", map[string]int{"n": 0}, "")
	if err != nil {
		t.Fatal(err)
	}
	wctx, signal := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { svc.Jobs.Run(wctx, "worker-drain", 4); close(done) }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker never started the job")
	}
	signal() // SIGTERM
	var queued []string
	for i := 1; i <= 3; i++ {
		j, err := svc.Jobs.Submit(ctx, "prj-drain", "slow", map[string]int{"n": i}, "")
		if err != nil {
			t.Fatal(err)
		}
		queued = append(queued, j.ID)
	}
	select {
	case <-done:
		t.Fatal("the worker returned while a job was still running")
	case <-time.After(1500 * time.Millisecond): // more than one poll interval
	}
	close(release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not return after the in-flight job finished")
	}
	if cancelled.Load() {
		t.Fatal("the shutdown signal cancelled the in-flight handler")
	}
	if j := jobState(t, st, inflight.ID); j.State != domain.JobSucceeded || j.LeaseOwner != "" {
		t.Fatalf("in-flight job after drain: %s owner %q", j.State, j.LeaseOwner)
	}
	for _, id := range queued {
		if j := jobState(t, st, id); j.State != domain.JobQueued || j.Attempts != 0 {
			t.Fatalf("job %s queued after the signal was taken: %s attempts %d", id, j.State, j.Attempts)
		}
	}
	// The released jobs are picked up by the next worker.
	ok, err := st.AcquireLease(context.Background(), "job:"+queued[0], "probe", time.Millisecond)
	if err != nil || !ok {
		t.Fatalf("the drained worker still holds a lease of a queued job: %v %v", ok, err)
	}
}

// signalOnPoll delivers the shutdown signal while the worker is reading the queue: the poll
// returns the queued jobs, but the signal is already there when the worker dispatches them.
type signalOnPoll struct {
	storage.Store
	once   sync.Once
	signal context.CancelFunc
}

func (s *signalOnPoll) List(ctx context.Context, kind, project string, q storage.ListQuery, out any) (string, error) {
	next, err := s.Store.List(ctx, kind, project, q, out)
	if kind == storage.KJob && q.Where["state"] == domain.JobQueued {
		s.once.Do(s.signal)
	}
	return next, err
}

// §17.4 graceful drain: a shutdown signal that arrives while the worker is between reading
// the queue and dispatching what it read stops the dispatch: none of the jobs of that poll
// is claimed or run, they all stay queued for the next worker.
func TestGracefulDrainSignalDuringPollDispatchesNothing(t *testing.T) {
	inner, _ := storage.NewFileStore("")
	wctx, signal := context.WithCancel(context.Background())
	st := &signalOnPoll{Store: inner, signal: signal}
	svc := bareService(t, st)
	var ran atomic.Int32
	svc.Jobs.Register("fast", func(context.Context, *domain.Job) (any, error) { ran.Add(1); return nil, nil })
	ctx := principal("alice")
	var ids []string
	for i := 0; i < 32; i++ {
		j, err := svc.Jobs.Submit(ctx, "prj-drain", "fast", map[string]int{"n": i}, "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, j.ID)
	}
	done := make(chan struct{})
	go func() { svc.Jobs.Run(wctx, "worker-drain", 64); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not stop after the signal")
	}
	if n := ran.Load(); n != 0 {
		t.Fatalf("%d jobs ran after the shutdown signal", n)
	}
	for _, id := range ids {
		if j := jobState(t, inner, id); j.State != domain.JobQueued {
			t.Fatalf("job %s claimed after the signal: %s", id, j.State)
		}
	}
}
