package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// Doctor check levels: ok, warn (works, but an operator should look) and fail.
const (
	LevelOK   = "ok"
	LevelWarn = "warn"
	LevelFail = "fail"
)

// DoctorCheck is one `doctor` result. OK is false only for LevelFail.
type DoctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Level  string `json:"level"`
	Detail string `json:"detail"`
}

// Doctor defaults (overridable with SF_DOCTOR_MIN_FREE_DISK_MB, SF_DOCTOR_MIN_MEMORY_MB and
// SF_DOCTOR_MAX_CLOCK_SKEW_MS).
const (
	doctorMinFreeDiskMB   = 1024
	doctorMinMemoryMB     = 2048
	doctorMaxClockSkew    = 2 * time.Second
	doctorWarnClockSkew   = 500 * time.Millisecond
	doctorLabTimeout      = 5 * time.Second
	doctorProbeContent    = "stateforensics doctor probe v1: synthetic, not evidence"
	doctorLegacyProbeData = "doctor"
)

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

// Doctor checks versions (build, API contract, engine, store and schema level), runtime,
// memory and disk, the metadata store and its clock, the CAS (without leaving objects), lab
// reachability (each profile endpoint is contacted), capabilities and the permissions of the
// data directory, secrets, keys, token files and import root (§17.4).
func (s *Service) Doctor(ctx context.Context) []DoctorCheck {
	ctx, span := telemetry.Start(ctx, "doctor")
	defer span.End()
	var out []DoctorCheck
	add := func(n, level, d string) {
		out = append(out, DoctorCheck{Name: n, OK: level != LevelFail, Level: level, Detail: d})
	}

	add("version", LevelOK, "stateforensics "+Version+" (bundle format "+BundleVersion+")")
	add("api-contract", LevelOK, "REST /v1 contract "+APIContractVersion+" (api/openapi.yaml)")
	add("go-runtime", LevelOK, fmt.Sprintf("%s %s/%s, %d CPU(s), GOMAXPROCS %d", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.GOMAXPROCS(0)))
	if v, err := s.Engine.Version(ctx); err != nil {
		add("engine", LevelFail, "sf-engine not callable: "+err.Error()+" (set SF_ENGINE_BIN)")
	} else if v != Version {
		add("engine", LevelWarn, "sf-engine "+v+" differs from control plane "+Version)
	} else {
		add("engine", LevelOK, "sf-engine "+v)
	}
	s.doctorStore(ctx, add)
	s.doctorCAS(ctx, add)
	s.doctorLab(ctx, add)
	s.doctorMemory(add)
	s.doctorDisk(add)
	s.doctorPermissions(add)
	s.doctorImportRoot(add)
	name, ok, detail := s.sourceSecretsCheck(ctx)
	add(name, map[bool]string{true: LevelOK, false: LevelFail}[ok], detail)
	s.doctorCapabilities(ctx, add)
	add("live-execution", LevelOK, "disabled by design (no production write path)")
	add("telemetry", LevelOK, telemetrySummary())
	return out
}

type addFn func(name, level, detail string)

func (s *Service) doctorStore(ctx context.Context, add addFn) {
	if err := s.Store.Ping(ctx); err != nil {
		add("metadata-store", LevelFail, err.Error())
		add("schema-migrations", LevelFail, "store unreachable")
		add("clock-skew", LevelFail, "store unreachable")
		return
	}
	ip, ok := s.Store.(storage.InfoProvider)
	if !ok {
		add("metadata-store", LevelOK, "reachable")
		add("schema-migrations", LevelWarn, "store does not report its schema level")
		add("clock-skew", LevelWarn, "store does not report its clock")
		return
	}
	local := time.Now()
	in, err := ip.Info(ctx)
	rtt := time.Since(local)
	if err != nil {
		add("metadata-store", LevelFail, "reachable, but its version could not be read: "+err.Error())
		add("schema-migrations", LevelFail, "unknown")
		add("clock-skew", LevelFail, "unknown")
		return
	}
	if in.Backend == "file" {
		add("metadata-store", LevelOK, "local file store (personal mode), reachable")
		add("schema-migrations", LevelOK, "not applicable: the file store has no SQL migrations")
		add("clock-skew", LevelOK, "not applicable: the file store uses this host's clock")
		return
	}
	add("metadata-store", LevelOK, in.Backend+" "+in.ServerVersion+", reachable")
	want := storage.ExpectedSchemaVersion()
	switch {
	case in.SchemaVersion == want:
		add("schema-migrations", LevelOK, fmt.Sprintf("schema level %d (current)", in.SchemaVersion))
	case in.SchemaVersion < want:
		add("schema-migrations", LevelFail, fmt.Sprintf("schema level %d, this build needs %d: migrations pending", in.SchemaVersion, want))
	default:
		add("schema-migrations", LevelFail, fmt.Sprintf("schema level %d is newer than this build (%d): roll forward the binaries, do not run an older release", in.SchemaVersion, want))
	}
	skew := in.Now.Sub(local.Add(rtt / 2))
	maxSkew := time.Duration(envInt("SF_DOCTOR_MAX_CLOCK_SKEW_MS", int(doctorMaxClockSkew/time.Millisecond))) * time.Millisecond
	abs := skew
	if abs < 0 {
		abs = -abs
	}
	d := fmt.Sprintf("database clock %+.3fs from this host (round trip %s; limit %s)", skew.Seconds(), rtt.Round(time.Millisecond), maxSkew)
	switch {
	case abs >= maxSkew:
		add("clock-skew", LevelFail, d+": leases, cutoffs and retention depend on agreeing clocks; fix NTP")
	case abs >= doctorWarnClockSkew:
		add("clock-skew", LevelWarn, d)
	default:
		add("clock-skew", LevelOK, d)
	}
}

// doctorCAS writes, reads back and verifies a fixed synthetic probe object, then removes it
// unless an artifact references the same bytes, so repeated runs leave nothing behind. It
// also removes the unreferenced probe object that earlier releases wrote on every run.
func (s *Service) doctorCAS(ctx context.Context, add addFn) {
	probe := []byte(doctorProbeContent)
	d, err := s.CAS.Put(ctx, "sanitized", probe)
	if err != nil {
		add("cas", LevelFail, "write failed: "+err.Error())
		return
	}
	defer s.deleteUnreferencedObject(context.WithoutCancel(ctx), "sanitized", d)
	got, err := s.CAS.Get(ctx, "sanitized", d)
	switch {
	case err != nil:
		add("cas", LevelFail, "read-back failed: "+err.Error())
		return
	case !bytes.Equal(got, probe) || cas.Digest(got) != d:
		add("cas", LevelFail, "read-back returned different bytes (corruption)")
		return
	}
	s.deleteUnreferencedObject(ctx, "sanitized", cas.Digest([]byte(doctorLegacyProbeData)))
	add("cas", LevelOK, "write, read-back and digest verified; probe object removed")
}

// doctorLab contacts every configured lab profile endpoint (isolation handshake).
func (s *Service) doctorLab(ctx context.Context, add addFn) {
	if s.Lab == nil {
		add("lab", LevelWarn, "no lab runner configured (rehearsal unavailable; set SF_LAB_PROFILES or SF_LAB_INPROCESS=1)")
		return
	}
	hc, ok := s.Lab.(LabHealthChecker)
	if !ok {
		add("lab", LevelWarn, "profiles "+strings.Join(s.Lab.Profiles(), ",")+" configured; this runner cannot be contacted by doctor")
		return
	}
	lctx, cancel := context.WithTimeout(ctx, doctorLabTimeout)
	defer cancel()
	hs := hc.CheckHealth(lctx)
	if len(hs) == 0 {
		add("lab", LevelWarn, "no lab profiles configured")
		return
	}
	sort.Slice(hs, func(i, j int) bool { return hs[i].Profile < hs[j].Profile })
	level, parts := LevelOK, []string{}
	for _, h := range hs {
		if !h.OK {
			level = LevelFail
		}
		parts = append(parts, h.Profile+": "+h.Detail)
	}
	add("lab", level, strings.Join(parts, "; "))
}

func (s *Service) doctorMemory(add addFn) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	heap := fmt.Sprintf("process heap %d MiB", ms.HeapAlloc>>20)
	total, avail, err := telemetry.HostMemory()
	if err != nil || total == 0 {
		add("memory", LevelWarn, "host memory not measured on "+runtime.GOOS+"; "+heap)
		return
	}
	minMB := uint64(envInt("SF_DOCTOR_MIN_MEMORY_MB", doctorMinMemoryMB))
	d := fmt.Sprintf("%d MiB usable (container limit applied)", total>>20)
	if avail > 0 {
		d += fmt.Sprintf(", %d MiB available", avail>>20)
	}
	d += fmt.Sprintf("; %s; minimum %d MiB", heap, minMB)
	if total>>20 < minMB {
		add("memory", LevelFail, d)
		return
	}
	add("memory", LevelOK, d)
}

func (s *Service) doctorDisk(add addFn) {
	if s.Cfg.DataDir == "" {
		add("disk", LevelWarn, "no data directory configured")
		return
	}
	free, total, err := telemetry.DiskUsage(s.Cfg.DataDir)
	if err != nil {
		lvl := LevelFail
		if errors.Is(err, telemetry.ErrNotMeasured) {
			lvl = LevelWarn
		}
		add("disk", lvl, "free space of "+s.Cfg.DataDir+" not measured: "+err.Error())
		return
	}
	minMB := uint64(envInt("SF_DOCTOR_MIN_FREE_DISK_MB", doctorMinFreeDiskMB))
	d := fmt.Sprintf("%s: %d MiB free of %d MiB; minimum %d MiB free (job temp files live in the data directory)", s.Cfg.DataDir, free>>20, total>>20, minMB)
	switch {
	case free>>20 < minMB:
		add("disk", LevelFail, d)
	case total > 0 && free*10 < total:
		add("disk", LevelWarn, d+"; less than 10% free")
	default:
		add("disk", LevelOK, d)
	}
}

// doctorPermissions checks that platform secrets are private to the service user: the data
// directory must not be accessible to other users (group access, as an fsGroup volume grants,
// is a warning), and the secrets and keys directories and the token files must be owner-only.
func (s *Service) doctorPermissions(add addFn) {
	if s.Cfg.DataDir == "" {
		add("permissions", LevelWarn, "no data directory configured")
		return
	}
	if runtime.GOOS == "windows" {
		add("permissions", LevelWarn, "POSIX modes do not apply on Windows; NTFS ACLs of "+s.Cfg.DataDir+" are not checked")
		return
	}
	var fails, warns []string
	if fi, err := os.Stat(s.Cfg.DataDir); err != nil {
		fails = append(fails, s.Cfg.DataDir+": "+err.Error())
	} else {
		switch m := fi.Mode().Perm(); {
		case m&0o007 != 0:
			fails = append(fails, fmt.Sprintf("%s is %04o: other users can access it (want 0700)", s.Cfg.DataDir, m))
		case m&0o070 != 0:
			warns = append(warns, fmt.Sprintf("%s is %04o: group-accessible (fine for an fsGroup volume; 0700 otherwise)", s.Cfg.DataDir, m))
		}
	}
	for _, e := range []struct {
		name string
		dir  bool
	}{{"secrets", true}, {"keys", true}, {"bootstrap-admin.token", false}, {"cli.json", false}} {
		p := filepath.Join(s.Cfg.DataDir, e.name)
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			fails = append(fails, p+": "+err.Error())
			continue
		}
		want := fs.FileMode(0o600)
		if e.dir {
			want = 0o700
		}
		if m := fi.Mode().Perm(); m&0o077 != 0 {
			fails = append(fails, fmt.Sprintf("%s is %04o (want %04o)", p, m, want))
		}
	}
	switch {
	case len(fails) > 0:
		add("permissions", LevelFail, strings.Join(append(fails, warns...), "; "))
	case len(warns) > 0:
		add("permissions", LevelWarn, strings.Join(warns, "; "))
	default:
		add("permissions", LevelOK, s.Cfg.DataDir+" and its secrets, keys and token files are private to the service user")
	}
}

// doctorImportRoot checks that the import root is readable and reports whether this process
// can write to it (team profiles mount it read-only); nothing is created to find out.
func (s *Service) doctorImportRoot(add addFn) {
	root := s.Cfg.ImportRoot
	if root == "" {
		add("import-root", LevelWarn, "no import root configured: file sources cannot read anything")
		return
	}
	f, err := os.Open(root)
	if err != nil {
		add("import-root", LevelFail, root+" is not readable: "+err.Error())
		return
	}
	_, rerr := f.Readdirnames(1)
	_ = f.Close()
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		add("import-root", LevelFail, root+" cannot be listed: "+rerr.Error())
		return
	}
	switch w, err := telemetry.Writable(root); {
	case err != nil:
		add("import-root", LevelOK, root+" readable; write access not checked on "+runtime.GOOS)
	case w:
		add("import-root", LevelWarn, root+" readable and writable by this process: mount it read-only in team profiles (file sources only read)")
	default:
		add("import-root", LevelOK, root+" readable, read-only for this process")
	}
}

func (s *Service) doctorCapabilities(ctx context.Context, add addFn) {
	c := s.Capabilities(ctx)
	names := make([]string, 0, len(c.Adapters))
	for a := range c.Adapters {
		names = append(names, a)
	}
	sort.Strings(names)
	ai := "AI assistance off (no SF_AI_CMD)"
	if s.AI != nil {
		ai = "AI helper configured (" + s.AI.Name() + "); providers are opt-in per project"
	}
	labs := "none"
	if len(c.LabProfiles) > 0 {
		labs = strings.Join(c.LabProfiles, ",")
	}
	add("capabilities", LevelOK, fmt.Sprintf("%d source adapters (%s); lab profiles %s; %s; egress allowlist %d host(s)",
		len(names), strings.Join(names, ","), labs, ai, len(s.Cfg.AllowHosts)))
}

func telemetrySummary() string {
	exp := strings.ToLower(os.Getenv("SF_OTEL_EXPORTER"))
	if exp == "" {
		exp = telemetry.ExporterNone
	}
	d := "traces: exporter " + exp
	if exp == telemetry.ExporterOTLP {
		ep := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
		if ep == "" {
			ep = os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
		}
		if ep == "" {
			ep = "default localhost:4318"
		}
		d += " → " + redactURL(ep)
	}
	metrics := "metrics token: none"
	if os.Getenv("SF_METRICS_TOKEN") != "" || os.Getenv("SF_METRICS_TOKEN_FILE") != "" {
		metrics = "metrics token: required"
	}
	return d + "; W3C traceparent propagated to jobs, engine and lab; " + metrics
}

// redactURL drops credentials and query parameters from an endpoint URL before display.
func redactURL(u string) string {
	if i := strings.Index(u, "@"); i >= 0 {
		if j := strings.Index(u, "://"); j >= 0 && j < i {
			u = u[:j+3] + u[i+1:]
		}
	}
	u, _, _ = strings.Cut(u, "?")
	return u
}
