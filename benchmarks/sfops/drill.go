package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"hash"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/backupstore"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// The reference dataset of the SF-NFR-18 drill. The specification gives no size for the
// backup reference, so it is declared here from the SF-NFR-01 local reference workload: one
// deployment that ingested 1,000,000 synthetic rows per side from two sources. It holds
// 2,000,000 ledger events (one per row, about 150-byte payloads), the two source files as
// CAS evidence (286 MB: 2 x the measured 1M-row input of 143 MB per side) in 256 KiB objects,
// 10,000 metadata documents and 100,000 audit events.
const (
	refLedgerEvents = 2_000_000
	refCASBytes     = 286_000_000
	refObjectBytes  = 256 << 10
	refDocs         = 10_000
	refAudit        = 100_000
	refProjects     = 20
)

type scaleFlags struct {
	scales    *string
	store     *string
	pgDSN     *string
	casKind   *string
	target    *string
	s3        *string
	s3Access  *string
	s3Secret  *string
	keep      *int
	outPrefix *string
}

func registerScaleFlags() scaleFlags {
	return scaleFlags{
		scales:    flag.String("scales", "", "SF-NFR-18 drill: comma-separated fractions of the reference dataset (e.g. 0.1,0.25,0.5); empty runs the small file-store check"),
		store:     flag.String("store", "file", "drill metadata store: file or pg"),
		pgDSN:     flag.String("pg-dsn", os.Getenv("SF_BENCH_PG_DSN"), "PostgreSQL admin URL (the drill creates and drops its own databases)"),
		casKind:   flag.String("cas", "fs", "drill CAS: fs or s3"),
		target:    flag.String("backup-target", "dir", "drill backup target: dir or s3"),
		s3:        flag.String("s3-endpoint", os.Getenv("SF_BENCH_S3_ENDPOINT"), "S3-compatible endpoint for the CAS and backup buckets (the drill creates and removes its own buckets)"),
		s3Access:  flag.String("s3-access-key", os.Getenv("SF_BENCH_S3_ACCESS_KEY"), "S3 access key"),
		s3Secret:  flag.String("s3-secret-key", os.Getenv("SF_BENCH_S3_SECRET_KEY"), "S3 secret key"),
		keep:      flag.Int("backup-keep", service.DefaultBackupKeep, "scheduled backups kept"),
		outPrefix: flag.String("drill-name", "nfr18-backup", "artifact name prefix of the drill"),
	}
}

type scalePoint struct {
	Scale           float64 `json:"scale"`
	LedgerEvents    int     `json:"ledger_events"`
	Docs            int     `json:"docs"`
	AuditEvents     int     `json:"audit_events"`
	Objects         int     `json:"cas_objects"`
	CASBytes        int64   `json:"cas_bytes"`
	SeedSeconds     float64 `json:"seed_seconds"`
	SourceDBBytes   int64   `json:"source_db_bytes,omitempty"`
	RestoredDBBytes int64   `json:"restored_db_bytes,omitempty"`
	BackupSeconds   float64 `json:"backup_seconds"`
	BackupMetaBytes int     `json:"backup_metadata_bytes"`
	BackupObjects   int     `json:"backup_objects_copied"`
	BackupLocation  string  `json:"backup_location"`
	// RTO: a fresh deployment is created (database, migrations, empty CAS) and the scheduled
	// backup restored from the target; the clock stops when the restore returns.
	RestoreSeconds  float64 `json:"restore_seconds"`
	RestoredObjects int     `json:"restored_objects"`
	VerifySeconds   float64 `json:"verify_seconds"`
	PeakHeapBytes   uint64  `json:"peak_heap_bytes"`
	RPOBoundSeconds float64 `json:"rpo_bound_seconds"`
	Compare         struct {
		LedgerDigest  bool `json:"ledger_digest_equal"`
		DocsDigest    bool `json:"documents_digest_equal"`
		CASDigest     bool `json:"cas_digest_equal"`
		AuditHead     bool `json:"audit_head_restored"`
		AuditVerified bool `json:"audit_chain_verified"`
		Anchors       int  `json:"trusted_anchors"`
	} `json:"compare"`
	Pass bool `json:"pass"`
}

type fit struct {
	Intercept float64 `json:"intercept"`
	Slope     float64 `json:"per_reference"`
	AtRef     float64 `json:"at_reference"`
	// Exponent and PowerAtRef are a power-law fit y = c * scale^k through the same points (log-log
	// least squares); it follows superlinear growth that the line underestimates.
	Exponent   float64 `json:"power_exponent"`
	PowerAtRef float64 `json:"power_at_reference"`
}

// worst is the larger of the linear and the power-law estimate at the reference size.
func (f fit) worst() float64 { return max(f.AtRef, f.PowerAtRef) }

type drillResult struct {
	Kind        string            `json:"kind"`
	Requirement string            `json:"requirement"`
	Measured    bool              `json:"measured"`
	Time        string            `json:"time"`
	Environment map[string]string `json:"environment"`
	Config      map[string]string `json:"config"`
	Reference   map[string]any    `json:"reference_dataset"`
	Points      []scalePoint      `json:"points"`
	// Extrapolation is a least-squares line through the measured points, evaluated at the
	// reference size (scale 1). It is not a measurement.
	Extrapolation struct {
		Label           string  `json:"label"`
		Backup          fit     `json:"backup"`
		Restore         fit     `json:"restore"`
		MetaBytesAtRef  float64 `json:"backup_metadata_bytes_at_reference"`
		PeakHeapAtRef   float64 `json:"peak_heap_bytes_at_reference"`
		RPOBoundAtRef   float64 `json:"rpo_bound_seconds_at_reference"`
		RTOAtRef        float64 `json:"rto_seconds_at_reference"`
		WithinTargetRef bool    `json:"within_targets_at_reference"`
	} `json:"extrapolation"`
	IntervalSeconds  float64 `json:"backup_interval_seconds"`
	RPOTargetSeconds float64 `json:"rpo_target_seconds"`
	RTOTargetSeconds float64 `json:"rto_target_seconds"`
	Pass             bool    `json:"pass"`
}

type drill struct {
	f        scaleFlags
	interval time.Duration
	seed     string
	run      string
	s3host   string
	s3secure bool
	mc       *minio.Client
	dropDBs  []string
	buckets  []string
}

func runDrill(f scaleFlags, interval time.Duration, out string) bool {
	var scales []float64
	for _, s := range strings.Split(*f.scales, ",") {
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || v <= 0 || v > 1 {
			panic(fmt.Sprintf("-scales: %q is not a fraction in (0, 1]", s))
		}
		scales = append(scales, v)
	}
	sort.Float64s(scales)
	_, sk, err := ed25519.GenerateKey(rand.Reader) // ephemeral synthetic deployment key
	must(err)
	d := &drill{f: f, interval: interval, seed: base64.StdEncoding.EncodeToString(sk.Seed()), run: fmt.Sprint(time.Now().UnixNano())}
	if *f.casKind == "s3" || *f.target == "s3" {
		host, secure, err := cas.ParseS3Endpoint(*f.s3, false)
		must(err)
		d.s3host, d.s3secure = host, secure
		d.mc, err = minio.New(host, &minio.Options{Creds: credentials.NewStaticV4(*f.s3Access, *f.s3Secret, ""), Secure: secure})
		must(err)
	}
	if *f.store == "pg" && *f.pgDSN == "" {
		panic("-store pg needs -pg-dsn (or SF_BENCH_PG_DSN)")
	}

	var r drillResult
	r.Kind, r.Requirement, r.Measured, r.Time = "nfr18-backup-drill", "SF-NFR-18", true, time.Now().UTC().Format(time.RFC3339)
	r.Environment = map[string]string{"go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "cpus": fmt.Sprint(runtime.NumCPU()),
		"store": *f.store, "cas": *f.casKind, "backup_target": *f.target}
	for _, k := range []string{"SF_BENCH_PG_IMAGE", "SF_BENCH_MINIO_IMAGE", "SF_BENCH_HOST"} {
		if v := os.Getenv(k); v != "" {
			r.Environment[strings.ToLower(strings.TrimPrefix(k, "SF_BENCH_"))] = v
		}
	}
	r.Config = map[string]string{"backup_interval": interval.String(), "backup_keep": fmt.Sprint(*f.keep), "scales": *f.scales}
	r.Reference = map[string]any{"basis": "SF-NFR-01 local reference workload (1,000,000 synthetic rows per side, two sources) held by one deployment; the specification states no backup dataset size",
		"ledger_events": refLedgerEvents, "cas_bytes": refCASBytes, "cas_object_bytes": refObjectBytes, "documents": refDocs, "audit_events": refAudit, "projects": refProjects}
	r.IntervalSeconds, r.RPOTargetSeconds, r.RTOTargetSeconds = interval.Seconds(), 15*60, 2*3600
	r.Pass = true
	for _, sc := range scales {
		p := d.point(sc)
		r.Points = append(r.Points, p)
		r.Pass = r.Pass && p.Pass
		fmt.Printf("scale %g: events %d, objects %d (%d B): backup %.1fs (%d B metadata), restore %.1fs, verify %.1fs, pass=%v\n",
			sc, p.LedgerEvents, p.Objects, p.CASBytes, p.BackupSeconds, p.BackupMetaBytes, p.RestoreSeconds, p.VerifySeconds, p.Pass)
	}
	ex := &r.Extrapolation
	ex.Label = "EXTRAPOLATED (linear and power-law least-squares fits through the measured points, the larger value counts; not measured at scale 1)"
	if len(r.Points) > 0 && r.Points[len(r.Points)-1].Scale == 1 {
		ex.Label = "measured at scale 1; the fit is shown for reference"
	}
	xs := make([]float64, len(r.Points))
	get := func(f func(scalePoint) float64) []float64 {
		ys := make([]float64, len(r.Points))
		for i, p := range r.Points {
			xs[i], ys[i] = p.Scale, f(p)
		}
		return ys
	}
	ex.Backup = linfit(xs, get(func(p scalePoint) float64 { return p.BackupSeconds }))
	ex.Restore = linfit(xs, get(func(p scalePoint) float64 { return p.RestoreSeconds }))
	ex.MetaBytesAtRef = linfit(xs, get(func(p scalePoint) float64 { return float64(p.BackupMetaBytes) })).worst()
	ex.PeakHeapAtRef = linfit(xs, get(func(p scalePoint) float64 { return float64(p.PeakHeapBytes) })).worst()
	ex.RPOBoundAtRef = interval.Seconds() + ex.Backup.worst()
	ex.RTOAtRef = ex.Restore.worst()
	ex.WithinTargetRef = ex.RPOBoundAtRef <= r.RPOTargetSeconds && ex.RTOAtRef <= r.RTOTargetSeconds

	must(os.MkdirAll(out, 0o755))
	stamp := time.Now().UTC().Format("20060102T150405Z")
	b, _ := json.MarshalIndent(r, "", "  ")
	base := filepath.Join(out, *f.outPrefix+"-"+*f.store+"-"+*f.target+"-"+stamp)
	must(os.WriteFile(base+".json", append(b, '\n'), 0o644))
	must(os.WriteFile(base+".md", []byte(drillMarkdown(r)), 0o644))
	fmt.Println("wrote", base+".json")
	return r.Pass
}

// linfit fits y = a + b*x and y = c*x^k by least squares and evaluates both at x = 1 (the
// reference size).
func linfit(xs, ys []float64) fit {
	f := linear(xs, ys)
	var lx, ly []float64
	for i := range xs {
		if xs[i] > 0 && ys[i] > 0 {
			lx, ly = append(lx, math.Log(xs[i])), append(ly, math.Log(ys[i]))
		}
	}
	if len(lx) >= 2 {
		p := linear(lx, ly) // log y = log c + k log x; at x = 1: y = c
		f.Exponent, f.PowerAtRef = p.Slope, math.Exp(p.Intercept)
	} else {
		f.Exponent, f.PowerAtRef = 1, f.AtRef
	}
	return f
}

func linear(xs, ys []float64) fit {
	n := float64(len(xs))
	if n == 0 {
		return fit{}
	}
	var sx, sy, sxx, sxy float64
	for i := range xs {
		sx, sy, sxx, sxy = sx+xs[i], sy+ys[i], sxx+xs[i]*xs[i], sxy+xs[i]*ys[i]
	}
	den := n*sxx - sx*sx
	if n == 1 || den == 0 {
		b := ys[0] / xs[0] // one point: proportional scaling
		return fit{Slope: b, AtRef: b}
	}
	b := (n*sxy - sx*sy) / den
	a := (sy - b*sx) / n
	return fit{Intercept: a, Slope: b, AtRef: a + b}
}

// deployment is one drill deployment: a metadata store and a CAS (and what to remove).
type deployment struct {
	svc *service.Service
	db  string
}

func (d *drill) newDeployment(ctx context.Context, role string, sc float64) deployment {
	dir, err := os.MkdirTemp("", "sfops-"+role+"-")
	must(err)
	var st storage.Store
	var db string
	switch *d.f.store {
	case "pg":
		db = fmt.Sprintf("sf_drill_%s_%s_%d", role, d.run, int(sc*1000))
		adm, err := pgx.Connect(ctx, *d.f.pgDSN)
		must(err)
		_, err = adm.Exec(ctx, "CREATE DATABASE "+db)
		must(err)
		_ = adm.Close(ctx)
		d.dropDBs = append(d.dropDBs, db)
		u, err := url.Parse(*d.f.pgDSN)
		must(err)
		u.Path = "/" + db
		must(storage.Migrate(ctx, u.String()))
		st, err = storage.NewPGStore(ctx, u.String())
		must(err)
	default:
		st, err = storage.NewFileStore(filepath.Join(dir, "meta"))
		must(err)
	}
	var cs cas.Store = cas.FS{Root: filepath.Join(dir, "cas")}
	if *d.f.casKind == "s3" {
		bucket := d.bucket(ctx, "cas-"+role, sc)
		s3, err := cas.NewS3(d.s3host, *d.f.s3Access, *d.f.s3Secret, bucket, d.s3secure)
		must(err)
		cs = s3
	}
	svc := service.New(st, cs, engine.New(), service.Config{DataDir: dir, SigningKey: d.seed, BackupKeep: *d.f.keep, BackupInterval: d.interval})
	return deployment{svc: svc, db: db}
}

func (d *drill) bucket(ctx context.Context, role string, sc float64) string {
	b := fmt.Sprintf("sf-drill-%s-%s-%d", role, d.run, int(sc*1000))
	must(d.mc.MakeBucket(ctx, b, minio.MakeBucketOptions{}))
	d.buckets = append(d.buckets, b)
	return b
}

// cleanup drops the drill's databases and empties and removes its buckets.
func (d *drill) cleanup(ctx context.Context) {
	if len(d.dropDBs) > 0 {
		if adm, err := pgx.Connect(ctx, *d.f.pgDSN); err == nil {
			for _, db := range d.dropDBs {
				if _, err := adm.Exec(ctx, "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)"); err != nil {
					fmt.Println("drop", db, err)
				}
			}
			_ = adm.Close(ctx)
		}
	}
	for _, b := range d.buckets {
		objs := make(chan minio.ObjectInfo)
		go func() {
			defer close(objs)
			for o := range d.mc.ListObjects(ctx, b, minio.ListObjectsOptions{Recursive: true}) {
				if o.Err == nil {
					objs <- o
				}
			}
		}()
		for e := range d.mc.RemoveObjects(ctx, b, objs, minio.RemoveObjectsOptions{}) {
			fmt.Println("remove object", e.ObjectName, e.Err)
		}
		if err := d.mc.RemoveBucket(ctx, b); err != nil {
			fmt.Println("remove bucket", b, err)
		}
	}
	d.dropDBs, d.buckets = nil, nil
}

// dbSize returns the on-disk size of a drill database (0 for the file store).
func (d *drill) dbSize(ctx context.Context, dep deployment) int64 {
	if dep.db == "" {
		return 0
	}
	adm, err := pgx.Connect(ctx, *d.f.pgDSN)
	must(err)
	defer adm.Close(ctx)
	var n int64
	must(adm.QueryRow(ctx, "SELECT pg_database_size($1)", dep.db).Scan(&n))
	return n
}

func (d *drill) point(sc float64) scalePoint {
	ctx := context.Background()
	admin := auth.With(ctx, &auth.Principal{Subject: "drill-admin", Kind: "user", Admin: true})
	defer d.cleanup(ctx)
	p := scalePoint{Scale: sc, LedgerEvents: int(refLedgerEvents * sc), Docs: int(refDocs * sc), AuditEvents: int(refAudit * sc)}
	p.Objects = int(float64(refCASBytes) * sc / refObjectBytes)

	src := d.newDeployment(ctx, "src", sc)
	defer src.svc.Store.Close()
	var tg backupstore.Target
	if *d.f.target == "s3" {
		s3, err := backupstore.NewS3(d.s3host, *d.f.s3Access, *d.f.s3Secret, d.bucket(ctx, "backup", sc), "deployment", d.s3secure)
		must(err)
		tg = s3
	} else {
		dir, err := os.MkdirTemp("", "sfops-backups-")
		must(err)
		defer os.RemoveAll(dir)
		tg = backupstore.Dir{Root: dir}
	}
	src.svc.Cfg.BackupTarget = tg

	t0 := time.Now()
	p.CASBytes = seed(ctx, src.svc, p)
	p.SeedSeconds = time.Since(t0).Seconds()
	p.SourceDBBytes = d.dbSize(ctx, src)
	before := digests(ctx, src.svc)

	stop := sampleHeap()
	t1 := time.Now()
	info, err := src.svc.ScheduledBackup(ctx)
	must(err)
	p.BackupSeconds, p.BackupMetaBytes, p.BackupObjects, p.BackupLocation = time.Since(t1).Seconds(), info.Bytes, info.Copied, info.Path
	srcRep, err := src.svc.VerifyAudit(ctx)
	must(err)

	t2 := time.Now()
	dst := d.newDeployment(ctx, "dst", sc)
	defer dst.svc.Store.Close()
	n, err := dst.svc.RestoreScheduledBackupFrom(admin, tg, info.Name)
	must(err)
	p.RestoreSeconds, p.RestoredObjects = time.Since(t2).Seconds(), n
	p.PeakHeapBytes = stop()

	t3 := time.Now()
	after := digests(ctx, dst.svc)
	rep, err := dst.svc.VerifyAudit(ctx)
	must(err)
	p.VerifySeconds = time.Since(t3).Seconds()
	p.RestoredDBBytes = d.dbSize(ctx, dst)
	c := &p.Compare
	c.LedgerDigest = before.ledger == after.ledger && after.events == p.LedgerEvents
	c.DocsDigest = before.docs == after.docs && after.ndocs == p.Docs
	c.CASDigest = before.cas == after.cas && n == p.Objects && after.objects == p.Objects
	// The restore appends its own ops.restore event (and an anchor) after the restored head.
	all := allAudit(ctx, dst.svc)
	c.AuditHead = len(all) >= 2 && containsHash(all, srcRep.HeadHash) && all[len(all)-1].Action == "ops.restore"
	c.AuditVerified, c.Anchors = rep.OK && rep.Anchors > 0 && rep.Anchors >= srcRep.Anchors, rep.Anchors
	p.RPOBoundSeconds = d.interval.Seconds() + p.BackupSeconds
	p.Pass = c.LedgerDigest && c.DocsDigest && c.CASDigest && c.AuditHead && c.AuditVerified &&
		p.RPOBoundSeconds <= 15*60 && p.RestoreSeconds <= 2*3600
	return p
}

func containsHash(all []domain.AuditEvent, h string) bool {
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Hash == h {
			return true
		}
	}
	return false
}

// sampleHeap records the peak Go heap in use until the returned function is called.
func sampleHeap() func() uint64 {
	var peak atomic.Uint64
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		var ms runtime.MemStats
		for {
			runtime.ReadMemStats(&ms)
			if ms.HeapInuse > peak.Load() {
				peak.Store(ms.HeapInuse)
			}
			select {
			case <-done:
				return
			case <-t.C:
			}
		}
	}()
	return func() uint64 { close(done); return peak.Load() }
}

// seed writes the synthetic dataset of one scale point and returns the CAS bytes.
func seed(ctx context.Context, s *service.Service, p scalePoint) int64 {
	now := time.Now().UTC()
	var casBytes int64
	digs := make([]string, 0, p.Objects)
	for i := 0; i < p.Objects; i++ {
		b := []byte(strings.Repeat(fmt.Sprintf("synthetic-evidence-%08d;", i), refObjectBytes/28+1)[:refObjectBytes])
		d, err := s.CAS.Put(ctx, "sanitized", b)
		must(err)
		digs = append(digs, d)
		casBytes += int64(len(b))
	}
	for i := 0; i < p.Docs; i++ {
		a := domain.Artifact{ID: fmt.Sprintf("art-%08d", i), ProjectID: fmt.Sprintf("prj-%03d", i%refProjects), Classification: "sanitized", Kind: "drill",
			CreatedAt: now, ExpiresAt: now.Add(30 * 24 * time.Hour)}
		if len(digs) > 0 {
			a.Digest = digs[i%len(digs)]
		}
		must(s.Store.Create(ctx, storage.KArtifact, a.ProjectID, a.ID, a))
	}
	const batch = 5000
	sources := []string{"erp", "warehouse"}
	for i := 0; i < p.LedgerEvents; i += batch {
		evs := make([]domain.LedgerEvent, 0, batch)
		for j := i; j < min(i+batch, p.LedgerEvents); j++ {
			src := sources[j%2]
			payload := fmt.Sprintf(`{"order_no":"SO-%07d","line":"%d","qty":"%d","status":"approved","updated_at":"2026-12-19T10:%02d:%02dZ","note":"synthetic row"}`, j/2, j%7, j%13, (j/60)%60, j%60)
			evs = append(evs, domain.LedgerEvent{ProjectID: "prj-000", Source: src, Partition: "0", Offset: strconv.Itoa(j / 2), EventID: fmt.Sprintf("%s-%08d", src, j/2),
				ContentDigest: cas.Digest([]byte(payload)), Digest: cas.Digest([]byte(src + payload)), EntityType: "order_line",
				ObservedTime: now.Format(time.RFC3339), BatchID: fmt.Sprintf("batch-%05d", i/batch), Event: json.RawMessage(payload)})
		}
		_, err := s.Store.AppendEvents(ctx, "prj-000", evs)
		must(err)
	}
	for i := 0; i < p.AuditEvents; i++ {
		_, err := s.Store.AppendAudit(ctx, domain.AuditEvent{ProjectID: fmt.Sprintf("prj-%03d", i%refProjects), Actor: "drill", Action: "drill.event",
			Detail: json.RawMessage(fmt.Sprintf(`{"i":%d,"note":"synthetic"}`, i)), Time: now})
		must(err)
		if (i+1)%(max(p.AuditEvents/4, 1)) == 0 {
			_, err := s.AnchorAudit(ctx, "interval") // what the worker does every interval
			must(err)
		}
	}
	return casBytes
}

type stateDigest struct {
	ledger, docs, cas      string
	events, ndocs, objects int
}

// digests hashes the ledger (every event of every project, in seq order), the metadata
// documents and the CAS object set (every object read back and checked against its digest).
func digests(ctx context.Context, s *service.Service) stateDigest {
	var out stateDigest
	h := sha256.New()
	for i := 0; i < refProjects; i++ {
		var after int64
		for {
			evs, err := s.Store.ListEvents(ctx, fmt.Sprintf("prj-%03d", i), storage.EventFilter{AfterSeq: after, Limit: 5000})
			must(err)
			for _, e := range evs {
				writeJSON(h, e)
				after = e.Seq
			}
			out.events += len(evs)
			if len(evs) < 5000 {
				break
			}
		}
	}
	out.ledger = hex.EncodeToString(h.Sum(nil))
	h = sha256.New()
	q := storage.ListQuery{Limit: 1000}
	for {
		var page []domain.Artifact
		next, err := s.Store.List(ctx, storage.KArtifact, "*", q, &page)
		must(err)
		for _, a := range page {
			writeJSON(h, a)
		}
		out.ndocs += len(page)
		if next == "" {
			break
		}
		q.After = next
	}
	out.docs = hex.EncodeToString(h.Sum(nil))
	var all []string
	for _, ns := range cas.Namespaces {
		must(s.CAS.(cas.Lister).List(ctx, ns, func(d string) error {
			if _, err := s.CAS.Get(ctx, ns, d); err != nil {
				return fmt.Errorf("read back %s: %w", d, err)
			}
			all = append(all, ns+" "+d)
			return nil
		}))
	}
	sort.Strings(all)
	out.objects = len(all)
	out.cas = cas.Digest([]byte(strings.Join(all, "\n")))
	return out
}

func writeJSON(h hash.Hash, v any) {
	b, err := json.Marshal(v)
	must(err)
	h.Write(b)
	h.Write([]byte{'\n'})
}

func drillMarkdown(r drillResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# SF-NFR-18 backup and restore drill (measured %s)\n\n", r.Time)
	keys := make([]string, 0, len(r.Environment))
	for k := range r.Environment {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b.WriteString("Environment:")
	for _, k := range keys {
		fmt.Fprintf(&b, " %s=%s", k, r.Environment[k])
	}
	fmt.Fprintf(&b, "\n\nTargets: RPO <= %.0f s (bound = backup interval %.0f s + backup duration), RTO <= %.0f s (fresh deployment + restore from the backup target).\n\n",
		r.RPOTargetSeconds, r.IntervalSeconds, r.RTOTargetSeconds)
	fmt.Fprintf(&b, "Reference dataset (declared; %s): %d ledger events, %d CAS bytes in %d-byte objects, %d documents, %d audit events.\n\n",
		r.Reference["basis"], refLedgerEvents, refCASBytes, refObjectBytes, refDocs, refAudit)
	b.WriteString("## Measured points\n\n| scale | ledger events | CAS objects / bytes | source DB bytes | backup (s) | backup metadata bytes | restore = RTO (s) | verify (s) | peak heap | RPO bound (s) | ledger / docs / CAS digest equal | audit head / chain+anchors | pass |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, p := range r.Points {
		c := p.Compare
		fmt.Fprintf(&b, "| %g | %d | %d / %d | %d | %.1f | %d | %.1f | %.1f | %d MiB | %.0f | %v / %v / %v | %v / %v (%d anchors) | %s |\n",
			p.Scale, p.LedgerEvents, p.Objects, p.CASBytes, p.SourceDBBytes, p.BackupSeconds, p.BackupMetaBytes, p.RestoreSeconds, p.VerifySeconds, p.PeakHeapBytes>>20,
			p.RPOBoundSeconds, c.LedgerDigest, c.DocsDigest, c.CASDigest, c.AuditHead, c.AuditVerified, c.Anchors, passFail(p.Pass))
	}
	ex := r.Extrapolation
	fmt.Fprintf(&b, "\n## At the reference size — %s\n\n| measure | value |\n|---|---|\n", ex.Label)
	fmt.Fprintf(&b, "| backup duration | linear %.0f s (%.1f + %.1f x scale), power %.0f s (scale^%.2f) |\n| RPO bound | %.0f s |\n| restore (RTO) | linear %.0f s (%.1f + %.1f x scale), power %.0f s (scale^%.2f) |\n| backup metadata | %.0f MB |\n| peak heap during backup and restore | %.0f MiB |\n| within targets | %v |\n",
		ex.Backup.AtRef, ex.Backup.Intercept, ex.Backup.Slope, ex.Backup.PowerAtRef, ex.Backup.Exponent, ex.RPOBoundAtRef,
		ex.Restore.AtRef, ex.Restore.Intercept, ex.Restore.Slope, ex.Restore.PowerAtRef, ex.Restore.Exponent, ex.MetaBytesAtRef/1e6, ex.PeakHeapAtRef/(1<<20), ex.WithinTargetRef)
	fmt.Fprintf(&b, "\n**%s** at every measured point. Results hold for the machine and topology recorded above (one Docker host); the RPO bound assumes the backup target survives the failure of the deployment.\n", passFail(r.Pass))
	return b.String()
}
