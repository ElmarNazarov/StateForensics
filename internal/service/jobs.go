package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// Handler runs one job kind. Handlers must be idempotent for their logical input because a
// job whose lease expires is re-queued (at-least-once, §17.3).
type Handler func(ctx context.Context, job *domain.Job) (any, error)

// Jobs is a durable job queue on the metadata store with leases, cancellation, idempotency
// keys and an orphan reaper. Job state is separate from verdicts (§17.1).
type Jobs struct {
	s        *Service
	handlers map[string]Handler
	// Inline runs jobs synchronously on Submit (local CLI mode, no worker process).
	Inline      bool
	LeaseTTL    time.Duration
	MaxAttempts int
	// Pools this worker serves (empty: every pool). See pools.go.
	Pools []string
	// Quota bounds queued and running jobs per project and per pool, cluster-wide.
	Quota   Quota
	pools   map[string]string
	wake    chan struct{}
	mu      sync.Mutex
	cancels map[string]context.CancelFunc
	log     *slog.Logger
}

func NewJobs(s *Service) *Jobs {
	j := &Jobs{s: s, handlers: map[string]Handler{}, pools: map[string]string{}, LeaseTTL: 30 * time.Second, MaxAttempts: 3, wake: make(chan struct{}, 1), cancels: map[string]context.CancelFunc{}, log: slog.Default()}
	j.handlers["reconcile"] = func(ctx context.Context, job *domain.Job) (any, error) {
		var req ReconcileRequest
		if err := json.Unmarshal(job.Input, &req); err != nil {
			return nil, err
		}
		if req.ScheduleID != "" {
			return s.runScheduledReconciliation(ctx, job, req)
		}
		return s.runReconciliation(ctx, job, req)
	}
	j.handlers["ingest"] = func(ctx context.Context, job *domain.Job) (any, error) {
		var req struct {
			SourceID string `json:"source_id"`
			MaxPages int    `json:"max_pages"`
		}
		if err := json.Unmarshal(job.Input, &req); err != nil {
			return nil, err
		}
		return s.Ingest(s.systemCtx(ctx, job), job.ProjectID, req.SourceID, req.MaxPages)
	}
	j.handlers["rehearse"] = func(ctx context.Context, job *domain.Job) (any, error) {
		var req RehearseRequest
		if err := json.Unmarshal(job.Input, &req); err != nil {
			return nil, err
		}
		return s.runRehearsal(ctx, job, req)
	}
	j.handlers["experiment"] = func(ctx context.Context, job *domain.Job) (any, error) {
		var req experimentJob
		if err := json.Unmarshal(job.Input, &req); err != nil {
			return nil, err
		}
		return s.runExperiment(ctx, job, req)
	}
	return j
}

func (j *Jobs) Register(kind string, h Handler) { j.handlers[kind] = h }

// systemCtx re-creates the submitting principal for handlers that call authorized methods.
func (s *Service) systemCtx(ctx context.Context, job *domain.Job) context.Context {
	if auth.From(ctx) != nil {
		return ctx
	}
	return auth.With(ctx, &auth.Principal{Subject: job.CreatedBy, Kind: "user"})
}

// Submit creates a job. With an idempotency key, the same input returns the same logical
// job and a different input under the same key is a CONFLICT (§17.1).
func (j *Jobs) Submit(ctx context.Context, project, kind string, input any, idemKey string) (domain.Job, error) {
	if _, ok := j.handlers[kind]; !ok {
		return domain.Job{}, errf(CodeUnsupported, 400, "unknown job kind %q", kind)
	}
	in, err := json.Marshal(input)
	if err != nil {
		return domain.Job{}, Invalid("input: %v", err)
	}
	if err := j.checkQueuedQuota(ctx, project); err != nil {
		return domain.Job{}, err
	}
	actor := subject(ctx)
	h := hashJSON(map[string]any{"kind": kind, "project": project, "input": json.RawMessage(in)})
	job := domain.Job{ID: domain.NewID("job"), ProjectID: project, Kind: kind, Pool: j.PoolOf(kind), State: domain.JobQueued, IdempotencyKey: idemKey, InputHash: h, Input: in,
		CreatedBy: actor, CreatedAt: j.s.Now(), UpdatedAt: j.s.Now(), Traceparent: telemetry.Traceparent(ctx), RequestID: RequestID(ctx)}
	if idemKey != "" {
		scope := project + "|" + kind + "|" + actor
		got, err := j.s.Store.ClaimIdempotency(ctx, scope, idemKey, h, job.ID)
		if errors.Is(err, storage.ErrConflict) {
			return domain.Job{}, Conflict("idempotency key reused with a different request")
		}
		if err != nil {
			return domain.Job{}, err
		}
		if got != job.ID {
			var existing domain.Job
			if err := j.s.Store.Get(ctx, storage.KJob, storage.GlobalProject, got, &existing); err != nil {
				return domain.Job{}, err
			}
			return existing, nil
		}
	}
	job.Events = []domain.JobEvent{{Seq: 1, Time: j.s.Now(), Type: "state", Message: domain.JobQueued}}
	if err := j.s.Store.Create(ctx, storage.KJob, storage.GlobalProject, job.ID, job); err != nil {
		if idemKey != "" {
			// Release the claim: a retry with the same key must be able to create the job.
			_, _ = j.s.Store.DeleteIdempotency(context.WithoutCancel(ctx), []string{job.ID})
		}
		return domain.Job{}, err
	}
	j.s.audit(ctx, project, "job.submit", job.ID, map[string]string{"kind": kind, "input_hash": h})
	j.s.Metrics.Inc(telemetry.MJobsSubmitted, kind)
	if j.Inline {
		j.execute(ctx, job.ID, "inline")
		_ = j.s.Store.Get(ctx, storage.KJob, storage.GlobalProject, job.ID, &job)
		return job, nil
	}
	select {
	case j.wake <- struct{}{}:
	default:
	}
	return job, nil
}

func (j *Jobs) Event(ctx context.Context, job *domain.Job, typ, msg string) {
	var cur domain.Job
	_ = j.s.Store.Update(context.WithoutCancel(ctx), storage.KJob, storage.GlobalProject, job.ID, &cur, func() error {
		cur.Events = append(cur.Events, domain.JobEvent{Seq: len(cur.Events) + 1, Time: j.s.Now(), Type: typ, Message: msg})
		cur.UpdatedAt = j.s.Now()
		return nil
	})
}

// execute claims and runs one job; returns false when the lease is held elsewhere.
// worker is the process-level worker id; the lease, the job's LeaseOwner, the heartbeat and
// the final-write check use a per-execution token (worker#attempt id), so two executions that
// share a worker id (goroutines of one process, co-located workers) are told apart.
func (j *Jobs) execute(parent context.Context, id, worker string) bool {
	owner := worker + "#" + domain.NewID("exe")
	if worker != "inline" && parent.Err() != nil {
		return false // the worker is draining: a queued job is left for the next worker
	}
	ok, err := j.s.Store.AcquireLease(parent, "job:"+id, owner, j.LeaseTTL)
	if err != nil || !ok {
		return false
	}
	// A failed release is harmless: the lease expires after LeaseTTL and the reaper re-queues.
	defer func() { _ = j.s.Store.ReleaseLease(context.WithoutCancel(parent), "job:"+id, owner) }()
	var job domain.Job
	// Pool and quota gate (queued workers only; inline local jobs run for their caller).
	var slots []string
	if worker != "inline" {
		if err := j.s.Store.Get(parent, storage.KJob, storage.GlobalProject, id, &job); err != nil || job.State != domain.JobQueued || !j.Serves(j.jobPool(job)) {
			return false
		}
		var ok bool
		if slots, ok = j.acquireSlots(parent, job, owner); !ok {
			return false // at quota: the job stays queued for a later poll
		}
		defer j.releaseSlots(parent, slots, owner)
	}
	claimed := false
	err = j.s.Store.Update(parent, storage.KJob, storage.GlobalProject, id, &job, func() error {
		if job.State != domain.JobQueued {
			return nil
		}
		if job.CancelRequested {
			job.State = domain.JobCancelled
			job.Events = append(job.Events, domain.JobEvent{Seq: len(job.Events) + 1, Time: j.s.Now(), Type: "state", Message: domain.JobCancelled})
			return nil
		}
		exp := j.s.Now().Add(j.LeaseTTL)
		job.State, job.LeaseOwner, job.LeaseExpires, job.Attempts, job.UpdatedAt = domain.JobRunning, owner, &exp, job.Attempts+1, j.s.Now()
		job.Events = append(job.Events, domain.JobEvent{Seq: len(job.Events) + 1, Time: j.s.Now(), Type: "state", Message: fmt.Sprintf("%s (attempt %d)", domain.JobRunning, job.Attempts)})
		claimed = true
		return nil
	})
	if err != nil || !claimed {
		return false
	}
	// Queued workers outlive the submitting request, so their handlers ignore its
	// cancellation. Inline jobs (local CLI, MCP) are bound to the caller: Ctrl-C cancels the
	// handler and its engine calls instead of waiting for the job to finish.
	hparent := context.WithoutCancel(parent)
	if worker == "inline" {
		hparent = parent
	}
	// The job continues the submitting request's trace and keeps its request id, so the
	// worker's spans, logs, engine call and lab calls correlate with it (SF-FR-34).
	hparent, span := jobSpan(hparent, &job, worker)
	started := time.Now()
	ctx, cancel := context.WithCancel(hparent)
	defer cancel()
	j.mu.Lock()
	j.cancels[id] = cancel
	j.mu.Unlock()
	defer func() { j.mu.Lock(); delete(j.cancels, id); j.mu.Unlock() }()
	done := make(chan struct{})
	go j.heartbeat(ctx, id, job.Kind, owner, slots, cancel, done)
	var result any
	var runErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				runErr = fmt.Errorf("handler panic: %v", r)
			}
		}()
		hctx := ctx
		if auth.From(parent) != nil {
			hctx = auth.With(ctx, auth.From(parent))
		}
		result, runErr = j.handlers[job.Kind](hctx, &job)
	}()
	close(done)
	res, _ := json.Marshal(result)
	stale := false
	_ = j.s.Store.Update(context.WithoutCancel(parent), storage.KJob, storage.GlobalProject, id, &job, func() error {
		if job.State != domain.JobRunning || job.LeaseOwner != owner {
			// The lease was lost (reaped and claimed by another worker): the new owner
			// decides the outcome, this worker drops its result.
			stale = true
			return nil
		}
		job.LeaseOwner, job.LeaseExpires, job.UpdatedAt = "", nil, j.s.Now()
		switch {
		case runErr == nil:
			job.State, job.Result = domain.JobSucceeded, res
		case job.CancelRequested || errors.Is(runErr, context.Canceled):
			job.State, job.Error, job.ErrorCode = domain.JobCancelled, "cancelled", CodeInconclusive
		default:
			e := AsError(runErr)
			job.State, job.Error, job.ErrorCode = domain.JobFailed, e.Message, e.Code
			if e.Code == CodeApprovalRequired || e.Code == CodePolicyDenied {
				job.State = domain.JobBlocked
			}
		}
		job.Events = append(job.Events, domain.JobEvent{Seq: len(job.Events) + 1, Time: j.s.Now(), Type: "state", Message: job.State})
		return nil
	})
	if stale {
		j.log.WarnContext(ctx, "job lease lost; result dropped", "job", id, "owner", owner)
	} else {
		j.s.observeJob(&job, result, runErr, time.Since(started))
	}
	endJobSpan(span, job.State, job.ErrorCode)
	return true
}

func (j *Jobs) heartbeat(ctx context.Context, id, kind, owner string, slots []string, cancel context.CancelFunc, done chan struct{}) {
	t := time.NewTicker(j.LeaseTTL / 3)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			for _, name := range slots {
				_, _ = j.s.Store.AcquireLease(ctx, name, owner, j.LeaseTTL) // keep quota slots
			}
			ok, err := j.s.Store.AcquireLease(ctx, "job:"+id, owner, j.LeaseTTL)
			var job domain.Job
			if err == nil && ok && j.s.Store.Get(ctx, storage.KJob, storage.GlobalProject, id, &job) == nil {
				if job.CancelRequested {
					cancel()
				}
				exp := j.s.Now().Add(j.LeaseTTL)
				_ = j.s.Store.Update(ctx, storage.KJob, storage.GlobalProject, id, &job, func() error {
					if job.State == domain.JobRunning && job.LeaseOwner == owner {
						job.LeaseExpires = &exp // only the current owner extends its lease
					}
					return nil
				})
			}
			switch {
			case err != nil && ctx.Err() == nil:
				j.s.Metrics.Inc(telemetry.MJobLeaseRenewFailures, kind, "error")
			case err == nil && !ok:
				j.s.Metrics.Inc(telemetry.MJobLeaseRenewFailures, kind, "lost")
				cancel() // lost the lease: another worker owns the job now
			}
		}
	}
}

// Run polls for queued jobs until ctx ends. Several workers may run concurrently.
func (j *Jobs) Run(ctx context.Context, owner string, concurrency int) {
	if concurrency <= 0 {
		concurrency = 2
	}
	sem := make(chan struct{}, concurrency)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	reap := time.NewTicker(j.LeaseTTL)
	defer reap.Stop()
	for {
		select {
		case <-ctx.Done():
			for i := 0; i < cap(sem); i++ {
				sem <- struct{}{} // graceful drain
			}
			return
		case <-reap.C:
			j.Reap(ctx)
			continue
		case <-tick.C:
		case <-j.wake:
		}
		for _, q := range j.queued(ctx) {
			// A shutdown signal stops dispatch at once, also between reading the queue and
			// claiming what it returned: the remaining jobs stay queued (graceful drain).
			if ctx.Err() != nil {
				break
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				continue
			}
			if ctx.Err() != nil {
				<-sem
				break
			}
			go func(id string) {
				defer func() { <-sem }()
				j.execute(ctx, id, owner)
			}(q.ID)
		}
	}
}

// Reap re-queues RUNNING jobs whose lease expired (worker crash) or fails them after MaxAttempts.
func (j *Jobs) Reap(ctx context.Context) int {
	var running []domain.Job
	_, _ = j.s.Store.List(ctx, storage.KJob, storage.GlobalProject, storage.ListQuery{Where: map[string]any{"state": domain.JobRunning}, Limit: 1000}, &running)
	n := 0
	for _, r := range running {
		if r.LeaseExpires == nil || r.LeaseExpires.After(j.s.Now()) {
			continue
		}
		var job domain.Job
		reaped := false
		err := j.s.Store.Update(ctx, storage.KJob, storage.GlobalProject, r.ID, &job, func() error {
			if job.State != domain.JobRunning || job.LeaseExpires == nil || job.LeaseExpires.After(j.s.Now()) {
				return nil
			}
			if job.Attempts >= j.MaxAttempts {
				job.State, job.Error, job.ErrorCode = domain.JobFailed, "lease expired; attempts exhausted", CodeInternal
			} else {
				job.State = domain.JobQueued
			}
			job.LeaseOwner, job.LeaseExpires = "", nil
			job.Events = append(job.Events, domain.JobEvent{Seq: len(job.Events) + 1, Time: j.s.Now(), Type: "reaper", Message: "lease expired → " + job.State})
			n++
			reaped = true
			return nil
		})
		if reaped && err == nil {
			j.s.Metrics.Inc(telemetry.MJobLeaseExpired, job.Kind)
			if job.State == domain.JobFailed {
				j.s.Metrics.Inc(telemetry.MJobsFinished, job.Kind, job.State, job.ErrorCode)
			}
		}
	}
	return n
}

// GetJob returns a job of a project the caller can read; any other job is not found. Job
// results summarise evidence (reconciliation counts, lab verdicts), so they are withheld
// from callers without evidence.read, except ingest results (operational counts). A
// source-restricted principal sees only ingest jobs of its own sources.
func (s *Service) GetJob(ctx context.Context, id string) (domain.Job, error) {
	var job domain.Job
	if err := s.Store.Get(ctx, storage.KJob, storage.GlobalProject, id, &job); err != nil {
		return job, err
	}
	p, err := s.authorize(ctx, job.ProjectID, auth.ProjectRead)
	if err != nil {
		return domain.Job{}, storage.ErrNotFound
	}
	evidence := s.Authz.Authorize(ctx, p, job.ProjectID, auth.EvidenceRead) == nil
	if !jobVisible(p, &job, evidence) {
		return domain.Job{}, storage.ErrNotFound
	}
	return job, nil
}

// jobVisible applies the job read rules of GetJob to a job of a project the caller can read:
// it reports whether a source-restricted principal may see the job at all, and withholds the
// result of a non-ingest job from a caller without evidence.read.
func jobVisible(p *auth.Principal, job *domain.Job, evidence bool) bool {
	if p != nil && len(p.Sources) > 0 {
		var in struct {
			SourceID string `json:"source_id"`
		}
		_ = json.Unmarshal(job.Input, &in)
		if job.Kind != "ingest" || !slices.Contains(p.Sources, in.SourceID) {
			return false
		}
	}
	if job.Kind != "ingest" && !evidence {
		job.Result = nil
	}
	return true
}

// ListJobs lists the jobs of a project under the same rules as GetJob: results of
// non-ingest jobs need evidence.read, and a source-restricted principal sees only the
// ingest jobs of its own sources. Events are left out (GET /v1/jobs/{id} has them).
func (s *Service) ListJobs(ctx context.Context, project string) ([]domain.Job, error) {
	p, err := s.authorize(ctx, project, auth.ProjectRead)
	if err != nil {
		return nil, err
	}
	evidence := s.Authz.Authorize(ctx, p, project, auth.EvidenceRead) == nil
	all := []domain.Job{}
	if err := listAll(ctx, s.Store, storage.KJob, storage.GlobalProject, map[string]any{"project_id": project}, &all); err != nil {
		return nil, err
	}
	out := make([]domain.Job, 0, len(all))
	for _, j := range all {
		j.Events = nil
		if jobVisible(p, &j, evidence) {
			out = append(out, j)
		}
	}
	return out, nil
}

// CancelJob is idempotent; a running job observes the request at its next heartbeat.
func (s *Service) CancelJob(ctx context.Context, id string) (domain.Job, error) {
	job, err := s.GetJob(ctx, id)
	if err != nil {
		return job, err
	}
	if _, err := s.authorize(ctx, job.ProjectID, auth.ReconcileRun); err != nil {
		if _, err2 := s.authorize(ctx, job.ProjectID, auth.LabRehearse); err2 != nil {
			return domain.Job{}, err
		}
	}
	return s.cancelJob(ctx, id, job)
}

// cancelJob requests cancellation of a job the caller was authorized to cancel.
func (s *Service) cancelJob(ctx context.Context, id string, job domain.Job) (domain.Job, error) {
	requested, cancelledQueued := false, false
	err := s.Store.Update(ctx, storage.KJob, storage.GlobalProject, id, &job, func() error {
		if job.State == domain.JobSucceeded || job.State == domain.JobFailed || job.State == domain.JobCancelled {
			return nil
		}
		if !job.CancelRequested {
			job.CancelRequested = true
			job.Events = append(job.Events, domain.JobEvent{Seq: len(job.Events) + 1, Time: s.Now(), Type: "cancel", Message: "cancel requested by " + subject(ctx)})
			requested = true
		}
		if job.State == domain.JobQueued {
			job.State = domain.JobCancelled
			cancelledQueued = true
		}
		return nil
	})
	if err == nil && requested {
		s.Metrics.Inc(telemetry.MJobCancellations, job.Kind)
	}
	if err == nil && cancelledQueued {
		s.Metrics.Inc(telemetry.MJobsFinished, job.Kind, domain.JobCancelled, "none")
	}
	s.Jobs.mu.Lock()
	if c, ok := s.Jobs.cancels[id]; ok {
		c()
	}
	s.Jobs.mu.Unlock()
	if err == nil {
		s.audit(ctx, job.ProjectID, "job.cancel", id, nil)
	}
	return job, err
}

// WaitJob blocks until the job reaches a terminal state (CLI remote/local convenience).
func (s *Service) WaitJob(ctx context.Context, id string, poll time.Duration) (domain.Job, error) {
	for {
		job, err := s.GetJob(ctx, id)
		if err != nil {
			return job, err
		}
		switch job.State {
		case domain.JobSucceeded, domain.JobFailed, domain.JobCancelled, domain.JobBlocked:
			return job, nil
		}
		select {
		case <-ctx.Done():
			return job, ctx.Err()
		case <-time.After(poll):
		}
	}
}
