// Command sfops measures the persistence and recovery targets that a single machine can
// measure (spec §5): SF-NFR-17 (a lost worker lease is recovered within 5 minutes, without a
// duplicated accepted effect) and SF-NFR-18 (backup reference RPO <= 15 min, RTO <= 2 h,
// restore checkpoint and compare result). It writes a measured artifact with the
// environment profile. Synthetic data only; no network, no real system.
//
//	go run ./benchmarks/sfops [-out benchmarks/results] [-trials 3] [-lease-ttl 30s] [-reap-interval 15s]
//	                          [-backup-interval 10m] [-docs 3000] [-audit 3000] [-objects 1000] [-object-bytes 4096]
//
// With -scales it runs only the SF-NFR-18 drill (drill.go) at fractions of a declared
// reference dataset, on the file store or PostgreSQL (-store pg -pg-dsn), with an FS or S3
// CAS (-cas s3) and a backup directory or S3 bucket (-backup-target s3 -s3-endpoint):
// seed, scheduled backup, restore into a fresh deployment, compare, and a fit that
// extrapolates to the reference size (labelled as such):
//
//	go run ./benchmarks/sfops -scales 0.1,0.25,0.5 -store pg -cas s3 -backup-target s3
//
// The lease and reaper defaults are the production values (Jobs.LeaseTTL, the worker's reaper
// period), so a trial waits for a real lease expiry. The backup interval is the scheduled
// backup period (SF_BACKUP_INTERVAL); the RPO bound is that interval plus the measured backup
// duration. Results hold for the dataset size and machine recorded in the artifact.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

type leaseTrial struct {
	RecoverySeconds float64 `json:"recovery_seconds"`
	Attempts        int     `json:"attempts"`
	HandlerRuns     int64   `json:"handler_runs"`
	ReaperEvent     bool    `json:"reaper_event"`
}

type backupResult struct {
	Docs               int     `json:"docs"`
	AuditEvents        int     `json:"audit_events"`
	Objects            int     `json:"objects"`
	ObjectBytes        int     `json:"object_bytes"`
	BackupSeconds      float64 `json:"backup_seconds"`
	BackupBytes        int     `json:"backup_metadata_bytes"`
	RestoreSeconds     float64 `json:"restore_seconds"`
	RestoredObjects    int     `json:"restored_objects"`
	DocsMatch          bool    `json:"docs_match"`
	ObjectsMatch       bool    `json:"objects_match"`
	AuditHeadMatch     bool    `json:"audit_head_match"`
	AuditTrailVerifies bool    `json:"audit_trail_verifies"`
}

type result struct {
	Kind        string            `json:"kind"`
	Measured    bool              `json:"measured"`
	Time        string            `json:"time"`
	Environment map[string]string `json:"environment"`
	Config      map[string]string `json:"config"`
	Lease       struct {
		Trials       []leaseTrial `json:"trials"`
		MaxSeconds   float64      `json:"max_recovery_seconds"`
		TargetSecond float64      `json:"target_seconds"`
		Pass         bool         `json:"pass"`
	} `json:"nfr17_lease_recovery"`
	Backup struct {
		backupResult
		IntervalSeconds  float64 `json:"backup_interval_seconds"`
		RPOBoundSeconds  float64 `json:"rpo_bound_seconds"`
		RPOTargetSeconds float64 `json:"rpo_target_seconds"`
		RTOSeconds       float64 `json:"rto_seconds"`
		RTOTargetSeconds float64 `json:"rto_target_seconds"`
		Pass             bool    `json:"pass"`
	} `json:"nfr18_backup_restore"`
}

func main() {
	out := flag.String("out", "benchmarks/results", "result directory")
	trials := flag.Int("trials", 3, "lease recovery trials")
	ttl := flag.Duration("lease-ttl", 30*time.Second, "job lease TTL (production default 30s)")
	reap := flag.Duration("reap-interval", 15*time.Second, "reaper period (worker default 15s)")
	interval := flag.Duration("backup-interval", service.DefaultBackupInterval, "scheduled backup period")
	docs := flag.Int("docs", 3000, "metadata documents in the reference dataset")
	audit := flag.Int("audit", 3000, "audit events in the reference dataset")
	objects := flag.Int("objects", 1000, "CAS objects in the reference dataset")
	objBytes := flag.Int("object-bytes", 4096, "bytes per CAS object")
	sf := registerScaleFlags()
	flag.Parse()

	if *sf.scales != "" {
		if !runDrill(sf, *interval, *out) {
			fmt.Println("a target was not met or the restored state differs; see the artifact")
			os.Exit(1)
		}
		return
	}

	var r result
	r.Kind, r.Measured, r.Time = "sfops", true, time.Now().UTC().Format(time.RFC3339)
	r.Environment = map[string]string{"go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "cpus": fmt.Sprint(runtime.NumCPU()), "store": "file", "cas": "fs"}
	r.Config = map[string]string{"lease_ttl": ttl.String(), "reap_interval": reap.String(), "backup_interval": interval.String(), "trials": fmt.Sprint(*trials)}

	r.Lease.TargetSecond = 300
	for i := 0; i < *trials; i++ {
		tr := leaseRecovery(*ttl, *reap)
		fmt.Printf("lease trial %d: recovered in %.1fs (attempts %d, handler runs %d)\n", i+1, tr.RecoverySeconds, tr.Attempts, tr.HandlerRuns)
		r.Lease.Trials = append(r.Lease.Trials, tr)
		r.Lease.MaxSeconds = max(r.Lease.MaxSeconds, tr.RecoverySeconds)
	}
	r.Lease.Pass = len(r.Lease.Trials) > 0 && r.Lease.MaxSeconds <= r.Lease.TargetSecond
	for _, tr := range r.Lease.Trials {
		if tr.HandlerRuns != 1 || !tr.ReaperEvent {
			r.Lease.Pass = false
		}
	}

	br := backupRestore(*docs, *audit, *objects, *objBytes)
	r.Backup.backupResult = br
	r.Backup.IntervalSeconds = interval.Seconds()
	r.Backup.RPOBoundSeconds = interval.Seconds() + br.BackupSeconds
	r.Backup.RPOTargetSeconds = 15 * 60
	r.Backup.RTOSeconds = br.RestoreSeconds
	r.Backup.RTOTargetSeconds = 2 * 3600
	r.Backup.Pass = r.Backup.RPOBoundSeconds <= r.Backup.RPOTargetSeconds && r.Backup.RTOSeconds <= r.Backup.RTOTargetSeconds &&
		br.DocsMatch && br.ObjectsMatch && br.AuditHeadMatch && br.AuditTrailVerifies
	fmt.Printf("backup %.2fs, restore %.2fs, compare docs=%v objects=%v audit=%v/%v\n", br.BackupSeconds, br.RestoreSeconds, br.DocsMatch, br.ObjectsMatch, br.AuditHeadMatch, br.AuditTrailVerifies)

	must(os.MkdirAll(*out, 0o755))
	stamp := time.Now().UTC().Format("20060102T150405Z")
	b, _ := json.MarshalIndent(r, "", "  ")
	must(os.WriteFile(filepath.Join(*out, "sfops-"+stamp+".json"), append(b, '\n'), 0o644))
	must(os.WriteFile(filepath.Join(*out, "sfops-"+stamp+".md"), []byte(markdown(r)), 0o644))
	if !r.Lease.Pass || !r.Backup.Pass {
		fmt.Println("a target was not met; see the artifact")
		os.Exit(1)
	}
}

func newService(dir string) *service.Service {
	st, err := storage.NewFileStore(filepath.Join(dir, "meta"))
	must(err)
	return service.New(st, cas.FS{Root: filepath.Join(dir, "cas")}, engine.New(), service.Config{DataDir: dir})
}

// leaseRecovery simulates a worker that claimed a job and crashed right after renewing its
// lease (the worst case: the full TTL remains), then runs a second worker the way the worker
// binary does (job loop plus reaper) and measures the time until the job has succeeded.
func leaseRecovery(ttl, reap time.Duration) leaseTrial {
	dir, err := os.MkdirTemp("", "sfops-lease-")
	must(err)
	defer os.RemoveAll(dir)
	svc := newService(dir)
	defer svc.Store.Close()
	svc.Jobs.LeaseTTL = ttl
	var runs atomic.Int64
	svc.Jobs.Register("bench-effect", func(ctx context.Context, job *domain.Job) (any, error) {
		runs.Add(1) // the accepted effect: must happen exactly once
		return map[string]string{"ok": "1"}, nil
	})
	ctx, cancel := context.WithCancel(auth.With(context.Background(), &auth.Principal{Subject: "bench", Kind: "user"}))
	defer cancel()
	job, err := svc.Jobs.Submit(ctx, "prj-bench", "bench-effect", map[string]string{"n": "1"}, "")
	must(err)
	owner := "worker-a#crashed"
	ok, err := svc.Store.AcquireLease(ctx, "job:"+job.ID, owner, ttl)
	if err != nil || !ok {
		panic(fmt.Sprintf("crashed worker lease: %v %v", ok, err))
	}
	var cur domain.Job
	must(svc.Store.Update(ctx, storage.KJob, storage.GlobalProject, job.ID, &cur, func() error {
		exp := svc.Now().Add(ttl)
		cur.State, cur.LeaseOwner, cur.LeaseExpires, cur.Attempts = domain.JobRunning, owner, &exp, 1
		return nil
	}))
	crashed := time.Now()
	go svc.Jobs.Run(ctx, "worker-b", 2)
	go func() {
		t := time.NewTicker(reap)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				svc.Jobs.Reap(ctx)
			}
		}
	}()
	deadline := crashed.Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		var j domain.Job
		if svc.Store.Get(ctx, storage.KJob, storage.GlobalProject, job.ID, &j) == nil && j.State == domain.JobSucceeded {
			tr := leaseTrial{RecoverySeconds: time.Since(crashed).Seconds(), Attempts: j.Attempts, HandlerRuns: runs.Load()}
			for _, e := range j.Events {
				if e.Type == "reaper" {
					tr.ReaperEvent = true
				}
			}
			return tr
		}
		time.Sleep(100 * time.Millisecond)
	}
	return leaseTrial{RecoverySeconds: time.Since(crashed).Seconds(), HandlerRuns: runs.Load()}
}

// backupRestore builds a synthetic reference dataset, takes a scheduled backup, restores it
// into an empty deployment and compares the restored state with the source.
func backupRestore(docs, audit, objects, objBytes int) backupResult {
	ctx := context.Background()
	admin := auth.With(ctx, &auth.Principal{Subject: "bench-admin", Kind: "user", Admin: true})
	srcDir, err := os.MkdirTemp("", "sfops-src-")
	must(err)
	defer os.RemoveAll(srcDir)
	src := newService(srcDir)
	src.Cfg.BackupDir = filepath.Join(srcDir, "backups")
	res := backupResult{Docs: docs, AuditEvents: audit, Objects: objects, ObjectBytes: objBytes}
	digests := make([]string, 0, objects)
	for i := 0; i < objects; i++ {
		b := []byte(strings.Repeat(fmt.Sprintf("synthetic-object-%08d;", i), objBytes/26+1)[:objBytes])
		d, err := src.CAS.Put(ctx, "sanitized", b)
		must(err)
		digests = append(digests, d)
	}
	now := time.Now().UTC()
	for i := 0; i < docs; i++ {
		a := domain.Artifact{ID: fmt.Sprintf("art-%08d", i), ProjectID: fmt.Sprintf("prj-%03d", i%50), Classification: "sanitized", Kind: "bench",
			CreatedAt: now, ExpiresAt: now.Add(30 * 24 * time.Hour)}
		if len(digests) > 0 {
			a.Digest = digests[i%len(digests)]
		}
		must(src.Store.Create(ctx, storage.KArtifact, a.ProjectID, a.ID, a))
	}
	for i := 0; i < audit; i++ {
		_, err := src.Store.AppendAudit(ctx, domain.AuditEvent{ProjectID: fmt.Sprintf("prj-%03d", i%50), Actor: "bench", Action: "bench.event",
			Detail: json.RawMessage(fmt.Sprintf(`{"i":%d,"note":"synthetic"}`, i)), Time: now})
		must(err)
	}
	head := lastAudit(ctx, src)

	t0 := time.Now()
	info, err := src.ScheduledBackup(ctx)
	must(err)
	res.BackupSeconds, res.BackupBytes = time.Since(t0).Seconds(), info.Bytes

	dstDir, err := os.MkdirTemp("", "sfops-dst-")
	must(err)
	defer os.RemoveAll(dstDir)
	t1 := time.Now()
	dst := newService(dstDir)
	n, err := dst.RestoreScheduledBackup(admin, info.Path)
	must(err)
	res.RestoreSeconds, res.RestoredObjects = time.Since(t1).Seconds(), n

	res.DocsMatch = countDocs(ctx, src) == countDocs(ctx, dst) && countDocs(ctx, dst) == docs
	res.ObjectsMatch = n == objects && countObjects(ctx, dst) == countObjects(ctx, src)
	// The restore appends one ops.restore event after the restored head.
	all := allAudit(ctx, dst)
	res.AuditHeadMatch = len(all) >= 2 && all[len(all)-2].Hash == head.Hash && all[len(all)-1].Action == "ops.restore"
	res.AuditTrailVerifies = dst.VerifyAuditTrail(ctx) == nil
	_ = src.Store.Close()
	_ = dst.Store.Close()
	return res
}

func allAudit(ctx context.Context, s *service.Service) []domain.AuditEvent {
	var out []domain.AuditEvent
	var after int64
	for {
		page, err := s.Store.ListAudit(ctx, "*", after, 1000)
		must(err)
		out = append(out, page...)
		if len(page) < 1000 {
			return out
		}
		after = page[len(page)-1].Seq
	}
}

func lastAudit(ctx context.Context, s *service.Service) domain.AuditEvent {
	all := allAudit(ctx, s)
	return all[len(all)-1]
}

func countDocs(ctx context.Context, s *service.Service) int {
	n := 0
	q := storage.ListQuery{Limit: 1000}
	for {
		var page []domain.Artifact
		next, err := s.Store.List(ctx, storage.KArtifact, "*", q, &page)
		must(err)
		n += len(page)
		if next == "" {
			return n
		}
		q.After = next
	}
}

func countObjects(ctx context.Context, s *service.Service) int {
	n := 0
	must(s.CAS.(cas.Lister).List(ctx, "sanitized", func(string) error { n++; return nil }))
	return n
}

func markdown(r result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# sfops — persistence and recovery (measured %s)\n\n", r.Time)
	keys := make([]string, 0, len(r.Environment))
	for k := range r.Environment {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b.WriteString("Environment:")
	for _, k := range keys {
		fmt.Fprintf(&b, " %s=%s", k, r.Environment[k])
	}
	b.WriteString("\n\n## SF-NFR-17 lost worker lease recovery (target <= 300 s)\n\n")
	fmt.Fprintf(&b, "Lease TTL %s, reaper every %s; worker crashed right after a renewal.\n\n| trial | recovery (s) | attempts | handler runs | reaper event |\n|---|---|---|---|---|\n", r.Config["lease_ttl"], r.Config["reap_interval"])
	for i, t := range r.Lease.Trials {
		fmt.Fprintf(&b, "| %d | %.1f | %d | %d | %v |\n", i+1, t.RecoverySeconds, t.Attempts, t.HandlerRuns, t.ReaperEvent)
	}
	fmt.Fprintf(&b, "\nMax %.1f s — **%s**.\n\n", r.Lease.MaxSeconds, passFail(r.Lease.Pass))
	bk := r.Backup
	b.WriteString("## SF-NFR-18 backup and restore (RPO <= 15 min, RTO <= 2 h)\n\n")
	fmt.Fprintf(&b, "Reference dataset: %d metadata documents, %d audit events, %d CAS objects x %d bytes (file store, FS CAS).\n\n", bk.Docs, bk.AuditEvents, bk.Objects, bk.ObjectBytes)
	fmt.Fprintf(&b, "| measure | value |\n|---|---|\n| scheduled backup | %.2f s (%d metadata bytes) |\n| restore into an empty deployment | %.2f s (%d objects) |\n| RPO bound (interval %.0f s + backup) | %.0f s |\n| compare: documents / objects / audit head / chain | %v / %v / %v / %v |\n",
		bk.BackupSeconds, bk.BackupBytes, bk.RestoreSeconds, bk.RestoredObjects, bk.IntervalSeconds, bk.RPOBoundSeconds, bk.DocsMatch, bk.ObjectsMatch, bk.AuditHeadMatch, bk.AuditTrailVerifies)
	fmt.Fprintf(&b, "\n**%s** for this dataset size on this machine. Larger datasets, PostgreSQL and S3 need their own runs; the RPO bound assumes the backup directory survives the failure (off-host copy is the operator's responsibility).\n", passFail(bk.Pass))
	return b.String()
}

func passFail(ok bool) string {
	if ok {
		return "PASS"
	}
	return "FAIL"
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
