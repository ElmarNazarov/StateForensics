package service

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// Worker pools separate job kinds by the access they need (spec §15 team profile): the core
// pool runs ingest and reconciliation and needs the metadata store and source egress; the lab
// pool runs rehearsals and cause-injection experiments and is the only pool that needs a route to the isolated lab network.
// A worker serves the pools it is started with (SF_WORKER_POOLS); a team deployment runs
// separate core and lab workers so core workers never reach the lab and lab workers never
// read sources.
const (
	PoolCore = "core"
	PoolLab  = "lab"
)

// KnownPools lists the pools a worker can serve.
var KnownPools = []string{PoolCore, PoolLab}

// Lab rehearsals and cause-injection experiments call the lab profile, so they run on lab workers.
var defaultPools = map[string]string{"rehearse": PoolLab, "experiment": PoolLab}

// PoolOf returns the pool of a job kind on this queue.
func (j *Jobs) PoolOf(kind string) string {
	if p, ok := j.pools[kind]; ok {
		return p
	}
	if p, ok := defaultPools[kind]; ok {
		return p
	}
	return PoolCore
}

// SetPool assigns a job kind to a pool (plugins and tests; built-in kinds have defaults).
func (j *Jobs) SetPool(kind, pool string) { j.pools[kind] = pool }

func (j *Jobs) jobPool(job domain.Job) string {
	if job.Pool != "" {
		return job.Pool
	}
	return j.PoolOf(job.Kind) // queued before pools existed
}

// Serves reports whether this worker runs jobs of the pool (no Pools = every pool).
func (j *Jobs) Serves(pool string) bool { return len(j.Pools) == 0 || slices.Contains(j.Pools, pool) }

// ParsePools parses SF_WORKER_POOLS ("core", "lab", "core,lab"; empty or "all" = every pool).
func ParsePools(s string) ([]string, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "all" {
		return nil, nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if !slices.Contains(KnownPools, p) {
			return nil, fmt.Errorf("unknown worker pool %q (known: %s)", p, strings.Join(KnownPools, ", "))
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// Quota bounds the queue per project and per pool across every worker sharing the metadata
// store. Running limits are enforced with lease-backed slots, so they hold cluster-wide and a
// crashed worker's slot is freed when its lease expires. Zero means unlimited.
type Quota struct {
	// ProjectRunning is the most jobs of one project running at once.
	ProjectRunning int `json:"project_running,omitempty"`
	// ProjectQueued is the most jobs of one project waiting in the queue; Submit refuses more
	// with RESOURCE_LIMIT.
	ProjectQueued int `json:"project_queued,omitempty"`
	// PoolRunning is the most jobs of one pool running at once (for example lab=2 bounds
	// concurrent rehearsals against the lab profiles).
	PoolRunning map[string]int `json:"pool_running,omitempty"`
}

// ParseQuota reads SF_QUOTA_PROJECT_RUNNING, SF_QUOTA_PROJECT_QUEUED and
// SF_QUOTA_POOL_RUNNING ("core=8,lab=2").
func ParseQuota(projectRunning, projectQueued, poolRunning string) (Quota, error) {
	var q Quota
	num := func(name, v string) (int, error) {
		if strings.TrimSpace(v) == "" {
			return 0, nil
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%s must be a non-negative integer, got %q", name, v)
		}
		return n, nil
	}
	var err error
	if q.ProjectRunning, err = num("SF_QUOTA_PROJECT_RUNNING", projectRunning); err != nil {
		return q, err
	}
	if q.ProjectQueued, err = num("SF_QUOTA_PROJECT_QUEUED", projectQueued); err != nil {
		return q, err
	}
	for _, kv := range strings.Split(poolRunning, ",") {
		if strings.TrimSpace(kv) == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		k = strings.TrimSpace(k)
		if !ok || !slices.Contains(KnownPools, k) {
			return q, fmt.Errorf("SF_QUOTA_POOL_RUNNING entry %q: want <pool>=<n> with pool one of %s", kv, strings.Join(KnownPools, ", "))
		}
		n, err := num("SF_QUOTA_POOL_RUNNING "+k, v)
		if err != nil {
			return q, err
		}
		if q.PoolRunning == nil {
			q.PoolRunning = map[string]int{}
		}
		q.PoolRunning[k] = n
	}
	return q, nil
}

// slotScope is one bounded resource: lease names quota:<scope>:<i> for i < limit.
type slotScope struct {
	scope string
	limit int
}

func (j *Jobs) scopes(job domain.Job) []slotScope {
	var out []slotScope
	if n := j.Quota.PoolRunning[j.jobPool(job)]; n > 0 {
		out = append(out, slotScope{"pool:" + j.jobPool(job), n})
	}
	if n := j.Quota.ProjectRunning; n > 0 {
		out = append(out, slotScope{"project:" + job.ProjectID, n})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].scope < out[b].scope }) // fixed order
	return out
}

// acquireSlots takes one free slot in every bounded scope of the job, or none. It returns the
// lease names held.
func (j *Jobs) acquireSlots(ctx context.Context, job domain.Job, owner string) ([]string, bool) {
	var held []string
	for _, sc := range j.scopes(job) {
		got := ""
		for i := 0; i < sc.limit && got == ""; i++ {
			name := fmt.Sprintf("quota:%s:%d", sc.scope, i)
			if ok, err := j.s.Store.AcquireLease(ctx, name, owner, j.LeaseTTL); err == nil && ok {
				got = name
			}
		}
		if got == "" {
			j.s.Metrics.Inc(telemetry.MQuotaDeferred, quotaName(sc.scope))
			j.releaseSlots(ctx, held, owner)
			return nil, false
		}
		held = append(held, got)
	}
	return held, true
}

// quotaName is the metric label of a slot scope: pool:<p> and project:<id> are the running
// quotas of a pool and of a project.
func quotaName(scope string) string {
	if strings.HasPrefix(scope, "pool:") {
		return "pool_running"
	}
	return "project_running"
}

// quotaUsage returns the store-derived quota usage gauges for the configured quotas: running
// jobs per pool and per project, and queued jobs per project, each divided by its limit.
func (j *Jobs) quotaUsage(queued, running []domain.Job) (pools map[string]float64, projectRunning, projectQueued map[string]float64) {
	pools, projectRunning, projectQueued = map[string]float64{}, map[string]float64{}, map[string]float64{}
	if j == nil {
		return
	}
	poolN, prjRun, prjQ := map[string]int{}, map[string]int{}, map[string]int{}
	for _, job := range running {
		poolN[j.jobPool(job)]++
		prjRun[job.ProjectID]++
	}
	for _, job := range queued {
		prjQ[job.ProjectID]++
	}
	for pool, limit := range j.Quota.PoolRunning {
		if limit > 0 {
			pools[pool] = float64(poolN[pool]) / float64(limit)
		}
	}
	if n := j.Quota.ProjectRunning; n > 0 {
		for p, c := range prjRun {
			projectRunning[p] = float64(c) / float64(n)
		}
	}
	if n := j.Quota.ProjectQueued; n > 0 {
		for p, c := range prjQ {
			projectQueued[p] = float64(c) / float64(n)
		}
	}
	return
}

func (j *Jobs) releaseSlots(ctx context.Context, held []string, owner string) {
	for _, name := range held {
		_ = j.s.Store.ReleaseLease(context.WithoutCancel(ctx), name, owner)
	}
}

// checkQueuedQuota refuses a submission when the project already has ProjectQueued jobs
// waiting. It is checked before the idempotency key is claimed, so a refused request leaves no
// key behind and can be retried unchanged. The count is not taken under a lock: submissions
// racing at the limit can overshoot it by the number of concurrent submitters; the running
// quotas are exact.
func (j *Jobs) checkQueuedQuota(ctx context.Context, project string) error {
	n := j.Quota.ProjectQueued
	if n <= 0 || j.Inline {
		return nil
	}
	var queued []domain.Job
	if _, err := j.s.Store.List(ctx, storage.KJob, storage.GlobalProject, storage.ListQuery{Where: map[string]any{"project_id": project, "state": domain.JobQueued}, Limit: n}, &queued); err != nil {
		return err
	}
	if len(queued) >= n {
		j.s.Metrics.Inc(telemetry.MQuotaRefused, "project_queued")
		return errf(CodeResourceLimit, 429, "project %s already has %d queued jobs (quota %d); retry when some finish", project, len(queued), n)
	}
	return nil
}

// queued lists jobs waiting for a pool this worker serves.
func (j *Jobs) queued(ctx context.Context) []domain.Job {
	if len(j.Pools) == 0 {
		var all []domain.Job
		_, _ = j.s.Store.List(ctx, storage.KJob, storage.GlobalProject, storage.ListQuery{Where: map[string]any{"state": domain.JobQueued}, Limit: 100}, &all)
		return all
	}
	seen := map[string]bool{}
	var out []domain.Job
	add := func(js []domain.Job, legacyOnly bool) {
		for _, q := range js {
			if seen[q.ID] || (legacyOnly && q.Pool != "") || !j.Serves(j.jobPool(q)) {
				continue
			}
			seen[q.ID] = true
			out = append(out, q)
		}
	}
	for _, p := range j.Pools {
		var js []domain.Job
		_, _ = j.s.Store.List(ctx, storage.KJob, storage.GlobalProject, storage.ListQuery{Where: map[string]any{"state": domain.JobQueued, "pool": p}, Limit: 100}, &js)
		add(js, false)
	}
	// Jobs queued before pools existed carry no pool field.
	var legacy []domain.Job
	_, _ = j.s.Store.List(ctx, storage.KJob, storage.GlobalProject, storage.ListQuery{Where: map[string]any{"state": domain.JobQueued}, Limit: 100}, &legacy)
	add(legacy, true)
	return out
}
