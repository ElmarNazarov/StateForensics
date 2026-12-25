package recovery_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/tests/internal/harness"
)

var errDead = errors.New("worker process is gone")

// dyingStore is the metadata store as one worker process sees it: once armed and the
// trigger has happened, every further call of that process hangs until the test ends (the
// process froze or died: no heartbeat, no checkpoint, no final job write).
type dyingStore struct {
	storage.Store
	armed atomic.Bool
	dead  atomic.Bool
	gone  chan struct{}
	once  sync.Once
	died  chan struct{}
}

func newDyingStore(st storage.Store) *dyingStore {
	return &dyingStore{Store: st, gone: make(chan struct{}), died: make(chan struct{})}
}

func (d *dyingStore) wait() error {
	if d.dead.Load() {
		<-d.gone
		return errDead
	}
	return nil
}

func (d *dyingStore) release() { close(d.gone) }

func (d *dyingStore) AppendEvents(ctx context.Context, project string, evs []domain.LedgerEvent) (storage.LedgerResult, error) {
	if err := d.wait(); err != nil {
		return storage.LedgerResult{}, err
	}
	r, err := d.Store.AppendEvents(ctx, project, evs)
	if err == nil && d.armed.Load() && len(r.Inserted) > 0 {
		// The records are durably accepted; the process dies right after.
		d.dead.Store(true)
		d.once.Do(func() { close(d.died) })
	}
	return r, err
}

func (d *dyingStore) Create(ctx context.Context, kind, project, id string, v any) error {
	if err := d.wait(); err != nil {
		return err
	}
	return d.Store.Create(ctx, kind, project, id, v)
}

func (d *dyingStore) Put(ctx context.Context, kind, project, id string, v any) error {
	if err := d.wait(); err != nil {
		return err
	}
	return d.Store.Put(ctx, kind, project, id, v)
}

func (d *dyingStore) Update(ctx context.Context, kind, project, id string, out any, fn func() error) error {
	if err := d.wait(); err != nil {
		return err
	}
	return d.Store.Update(ctx, kind, project, id, out, fn)
}

func (d *dyingStore) Get(ctx context.Context, kind, project, id string, out any) error {
	if err := d.wait(); err != nil {
		return err
	}
	return d.Store.Get(ctx, kind, project, id, out)
}

func (d *dyingStore) List(ctx context.Context, kind, project string, q storage.ListQuery, out any) (string, error) {
	if err := d.wait(); err != nil {
		return "", err
	}
	return d.Store.List(ctx, kind, project, q, out)
}

func (d *dyingStore) CommitCheckpoint(ctx context.Context, project string, cp domain.Checkpoint, expected int64) error {
	if err := d.wait(); err != nil {
		return err
	}
	return d.Store.CommitCheckpoint(ctx, project, cp, expected)
}

func (d *dyingStore) AcquireLease(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	if err := d.wait(); err != nil {
		return false, err
	}
	return d.Store.AcquireLease(ctx, name, owner, ttl)
}

func (d *dyingStore) ReleaseLease(ctx context.Context, name, owner string) error {
	if err := d.wait(); err != nil {
		return err
	}
	return d.Store.ReleaseLease(ctx, name, owner)
}

func (d *dyingStore) AppendAudit(ctx context.Context, e domain.AuditEvent) (domain.AuditEvent, error) {
	if err := d.wait(); err != nil {
		return domain.AuditEvent{}, err
	}
	return d.Store.AppendAudit(ctx, e)
}

// worker is a separate worker process: its own service instance on the shared store.
func worker(t *testing.T, w *harness.World, st storage.Store, ttl time.Duration) *service.Service {
	svc := service.New(st, cas.FS{Root: w.Dir + "/cas"}, engine.New(), service.Config{DataDir: w.Dir, ImportRoot: harness.ExampleDir(t)})
	svc.Jobs.LeaseTTL = ttl
	return svc
}

func principal(subject string) context.Context {
	return auth.With(context.Background(), &auth.Principal{Subject: subject, Kind: "user"})
}

// onboard creates a project with both example sources validated and approved (four-eyes)
// but not yet ingested.
func onboard(t *testing.T, w *harness.World) (project string, sources []string) {
	t.Helper()
	alice, carol := w.Client(t, "alice"), w.Client(t, "carol")
	project = alice.Do("POST", "/v1/projects", map[string]any{"name": "recovery"}, 201)["id"].(string)
	p := "/v1/projects/" + project
	alice.Do("POST", p+"/members", map[string]any{"subject": "carol", "role": domain.RoleAdmin}, 201)
	for _, f := range []string{"erp.source.yaml", "warehouse.source.yaml"} {
		sid := alice.Do("POST", p+"/sources", harness.SourceSpec(t, f), 201)["id"].(string)
		alice.Do("POST", p+"/sources/"+sid+"/validate", nil, 200)
		carol.Do("POST", p+"/sources/"+sid+"/approve", nil, 200)
		sources = append(sources, sid)
	}
	return project, sources
}

// SF-T-33 / SF-FR-38: a worker process dies in the middle of an ingest job, right after the
// ledger accepted the records and before it could commit the checkpoint or finish the job.
// Its lease is not renewed; another worker process reaps the job once the lease expired,
// retries it and finishes it. The ledger holds every record exactly once (the retry's
// records are recognised as duplicates, nothing is accepted twice), the job records the
// lease expiry and the second attempt, and a further ingest of the same source accepts
// nothing new.
func TestWorkerLossMidJobRetriesWithoutDuplicates(t *testing.T) {
	w := harness.New(t)
	project, sources := onboard(t, w)
	// Worker A's lease is short so that it expires soon after A dies. Worker B, the healthy
	// one, gets a lease long enough that a slow runner cannot miss its heartbeats: with the
	// same 300 ms lease, B sometimes lost its own lease on Windows CI, the job was reaped
	// again and the test saw a third attempt.
	const ttl = 300 * time.Millisecond
	const healthyTTL = 3 * time.Second
	dying := newDyingStore(w.Store)
	a, b := worker(t, w, dying, ttl), worker(t, w, w.Store, healthyTTL)
	ctx := principal("alice")

	for _, sid := range sources[1:] { // the warehouse source: JSONL events with ids
		dying.armed.Store(true)
		job, err := b.Jobs.Submit(ctx, project, "ingest", map[string]any{"source_id": sid}, "")
		if err != nil {
			t.Fatal(err)
		}
		actx, stopA := context.WithCancel(context.Background())
		aDone := make(chan struct{})
		go func() { a.Jobs.Run(actx, "worker-a", 1); close(aDone) }()
		select {
		case <-dying.died:
		case <-time.After(20 * time.Second):
			t.Fatal("worker A never accepted records")
		}
		accepted, err := w.Store.ListEvents(context.Background(), project, storage.EventFilter{})
		if err != nil || len(accepted) == 0 {
			t.Fatalf("records accepted before the crash: %d %v", len(accepted), err)
		}
		var mid domain.Job
		_ = w.Store.Get(context.Background(), storage.KJob, storage.GlobalProject, job.ID, &mid)
		if mid.State != domain.JobRunning || mid.Attempts != 1 {
			t.Fatalf("job after the crash: %s attempt %d", mid.State, mid.Attempts)
		}

		bctx, stopB := context.WithCancel(context.Background())
		bDone := make(chan struct{})
		go func() { b.Jobs.Run(bctx, "worker-b", 1); close(bDone) }()
		var got domain.Job
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			_ = w.Store.Get(context.Background(), storage.KJob, storage.GlobalProject, job.ID, &got)
			if got.State == domain.JobSucceeded || got.State == domain.JobFailed {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		stopB()
		<-bDone
		if got.State != domain.JobSucceeded || got.Attempts != 2 {
			t.Fatalf("retried job: %s attempts %d error %q", got.State, got.Attempts, got.Error)
		}
		reaped := false
		for _, e := range got.Events {
			if e.Type == "reaper" {
				reaped = true
			}
		}
		if !reaped {
			t.Fatalf("lease expiry not recorded: %+v", got.Events)
		}
		after, _ := w.Store.ListEvents(context.Background(), project, storage.EventFilter{})
		if len(after) != len(accepted) {
			t.Fatalf("ledger after the retry has %d events, %d were accepted before the crash: records duplicated or lost", len(after), len(accepted))
		}
		seen := map[string]bool{}
		for _, e := range after {
			k := e.Source + "|" + e.EventID
			if seen[k] {
				t.Fatalf("event %s accepted twice", k)
			}
			seen[k] = true
		}
		// A further run of the same source accepts nothing new.
		next, err := b.Ingest(ctx, project, sid, 0)
		if err != nil {
			t.Fatal(err)
		}
		if final, _ := w.Store.ListEvents(context.Background(), project, storage.EventFilter{}); len(final) != len(accepted) {
			t.Fatalf("re-ingest after recovery added events: %d -> %d (%+v)", len(accepted), len(final), next.Batch)
		}
		dying.release()
		stopA()
		<-aDone
	}
}
