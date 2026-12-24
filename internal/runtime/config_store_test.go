package runtime

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// storeRuntimeEnv clears the environment Open reads, so each case starts from defaults.
func storeRuntimeEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"SF_DATABASE_URL", "SF_S3_ENDPOINT", "SF_LAB_PROFILES", "SF_LAB_INPROCESS", "SF_LAB_ALLOW_HOSTS",
		"SF_WORKER_POOLS", "SF_QUOTA_PROJECT_RUNNING", "SF_QUOTA_PROJECT_QUEUED", "SF_QUOTA_POOL_RUNNING", "SF_PLUGIN_DIR",
		"SF_AI_CMD", "SF_ALLOW_HOSTS", "SF_MAX_EVENTS", "SF_IMPORT_ROOT", "SF_TOKEN_DEFAULT_TTL_HOURS", "SF_TOKEN_MAX_TTL_HOURS",
		"SF_SESSION_TTL_HOURS", "SF_VAULT_ADDR", "SF_AUDIT_DAYS", "SF_BACKUP_DIR", "SF_BACKUP_KEEP", "SF_BACKUP_INTERVAL",
		"SF_AUDIT_TRUSTED_KEYS", "SF_AUDIT_ANCHOR_INTERVAL"} {
		t.Setenv(k, "")
	}
}

func storeOpenRuntime(t *testing.T, o Options) *Runtime {
	t.Helper()
	if o.DataDir == "" {
		o.DataDir = t.TempDir()
	}
	rt, err := Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Close)
	return rt
}

// Retention and backup settings come from the environment (SF-NFR-15); out-of-range values
// refuse to start instead of being clamped.
func TestStoreLifecycleConfigFromEnvironment(t *testing.T) {
	storeRuntimeEnv(t)
	t.Setenv("SF_AUDIT_DAYS", fmt.Sprint(domain.MinAuditDays))
	t.Setenv("SF_BACKUP_DIR", "backups")
	t.Setenv("SF_BACKUP_KEEP", "3")
	t.Setenv("SF_BACKUP_INTERVAL", "15m")
	var cfg service.Config
	if err := lifecycleConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.AuditDays != domain.MinAuditDays || !filepath.IsAbs(cfg.BackupDir) || filepath.Base(cfg.BackupDir) != "backups" ||
		cfg.BackupKeep != 3 || cfg.BackupInterval != 15*time.Minute {
		t.Fatalf("configured: %+v", cfg)
	}
	for _, c := range []struct{ key, value, want string }{
		{"SF_AUDIT_DAYS", "1", "SF_AUDIT_DAYS"},
		{"SF_AUDIT_DAYS", "many", "SF_AUDIT_DAYS"},
		{"SF_BACKUP_KEEP", "0", "SF_BACKUP_KEEP"},
		{"SF_BACKUP_INTERVAL", "30s", "SF_BACKUP_INTERVAL"},
		{"SF_BACKUP_INTERVAL", "soon", "SF_BACKUP_INTERVAL"},
	} {
		t.Run(c.key+"="+c.value, func(t *testing.T) {
			t.Setenv(c.key, c.value)
			if err := lifecycleConfig(&service.Config{}); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error naming %s, got %v", c.want, err)
			}
		})
	}
}

// Token and session lifetimes and the Vault resolver are read from the environment
// (SF-NFR-13); malformed values refuse to start.
func TestStoreAccessConfigFromEnvironment(t *testing.T) {
	storeRuntimeEnv(t)
	t.Setenv("SF_TOKEN_DEFAULT_TTL_HOURS", "24")
	t.Setenv("SF_TOKEN_MAX_TTL_HOURS", "48")
	t.Setenv("SF_SESSION_TTL_HOURS", "2")
	t.Setenv("SF_VAULT_ADDR", "http://127.0.0.1:8200")
	t.Setenv("SF_VAULT_TOKEN_FILE", filepath.Join(t.TempDir(), "token"))
	var cfg service.Config
	if err := accessConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.TokenDefaultTTL != 24*time.Hour || cfg.TokenMaxTTL != 48*time.Hour || cfg.SessionTTL != 2*time.Hour || cfg.Vault == nil {
		t.Fatalf("configured: %+v", cfg)
	}
	for _, c := range []struct{ key, value string }{
		{"SF_TOKEN_DEFAULT_TTL_HOURS", "0"},
		{"SF_TOKEN_MAX_TTL_HOURS", "x"},
		{"SF_SESSION_TTL_HOURS", "-1"},
		{"SF_VAULT_ADDR", "ftp://vault"},
	} {
		t.Run(c.key, func(t *testing.T) {
			t.Setenv(c.key, c.value)
			if err := accessConfig(&service.Config{}); err == nil {
				t.Fatalf("%s=%q must be refused", c.key, c.value)
			}
			// Open refuses the same values before anything is served.
			if rt, err := Open(context.Background(), Options{DataDir: t.TempDir()}); err == nil {
				rt.Close()
				t.Fatalf("Open with %s=%q must fail", c.key, c.value)
			}
		})
	}
}

// Open wires the optional subsystems from the environment: event budget, egress allow-list,
// plugin host with its loopback lab profile, the in-process lab and the AI helper command.
func TestStoreOpenWiresOptionalSubsystems(t *testing.T) {
	storeRuntimeEnv(t)
	t.Setenv("SF_MAX_EVENTS", "1000")
	t.Setenv("SF_ALLOW_HOSTS", "a.example,b.example")
	t.Setenv("SF_PLUGIN_DIR", t.TempDir())
	t.Setenv("SF_LAB_INPROCESS", "1")
	t.Setenv("SF_LAB_ALLOW_HOSTS", "lab.internal")
	t.Setenv("SF_AI_CMD", "python3 -m sf_ai")
	rt := storeOpenRuntime(t, Options{})
	svc := rt.Svc
	if svc.Cfg.MaxEvents != 1000 || len(svc.Cfg.AllowHosts) != 2 || svc.Cfg.AllowHosts[1] != "b.example" {
		t.Fatalf("config: %+v", svc.Cfg)
	}
	if svc.Plugins == nil || svc.Lab == nil {
		t.Fatalf("plugin host %v, lab %v", svc.Plugins, svc.Lab)
	}
	ai, ok := svc.AI.(*CommandAI)
	if !ok || ai.Name() != "python3 -m sf_ai" || ai.Timeout <= 0 {
		t.Fatalf("AI helper: %#v", svc.AI)
	}
	for _, v := range []string{"0", "lots"} {
		t.Setenv("SF_MAX_EVENTS", v)
		if rt, err := Open(context.Background(), Options{DataDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "SF_MAX_EVENTS") {
			if rt != nil {
				rt.Close()
			}
			t.Fatalf("SF_MAX_EVENTS=%q: want refusal, got %v", v, err)
		}
	}
	t.Setenv("SF_MAX_EVENTS", "")
	t.Setenv("SF_AUDIT_DAYS", "1")
	if rt, err := Open(context.Background(), Options{DataDir: t.TempDir()}); err == nil {
		rt.Close()
		t.Fatal("an invalid retention setting must refuse to start")
	}
}

// Without an explicit data directory Open uses SF_DATA_DIR; a data or import directory that
// cannot be created is an error.
func TestStoreOpenDataDirectories(t *testing.T) {
	storeRuntimeEnv(t)
	base := t.TempDir()
	t.Setenv("SF_DATA_DIR", filepath.Join(base, "data"))
	if DefaultDataDir() != filepath.Join(base, "data") {
		t.Fatalf("DefaultDataDir: %s", DefaultDataDir())
	}
	rt, err := Open(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	rt.Close()
	if _, err := os.Stat(filepath.Join(base, "data", DefaultImportDir)); err != nil {
		t.Fatalf("default import dir not created: %v", err)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rt, err := Open(context.Background(), Options{DataDir: filepath.Join(file, "data")}); err == nil {
		rt.Close()
		t.Fatal("a data dir below a file must fail")
	}
	blocked := filepath.Join(base, "blocked")
	if err := os.MkdirAll(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, DefaultImportDir), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rt, err := Open(context.Background(), Options{DataDir: blocked}); err == nil {
		rt.Close()
		t.Fatal("an import dir that cannot be created must fail")
	}
}

// Without SF_ENGINE_BIN the engine is looked up next to the executable, else on PATH.
func TestStoreEngineBinFallback(t *testing.T) {
	t.Setenv("SF_ENGINE_BIN", "")
	want := "sf-engine"
	if goruntime.GOOS == "windows" {
		want += ".exe"
	}
	if got := EngineBin(); filepath.Base(got) != want {
		t.Fatalf("EngineBin = %q, want base %q", got, want)
	}
	t.Setenv("SF_ENGINE_BIN", "/opt/sf/sf-engine")
	if got := EngineBin(); got != "/opt/sf/sf-engine" {
		t.Fatalf("EngineBin = %q", got)
	}
}

// The AI helper's failures are bounded: a missing command, a failing command (stderr cut to
// 300 bytes), output over 1 MiB; reported token usage is counted per provider.
func TestStoreCommandAIFailuresAndUsage(t *testing.T) {
	ctx := context.Background()
	req := service.AIRequest{Provider: "local"}
	if _, err := (&CommandAI{Timeout: time.Second}).Propose(ctx, req); err == nil {
		t.Fatal("an empty command must fail")
	}
	ai := &CommandAI{Operator: "OpenAI"}
	if !ai.Supports("openai") || ai.Supports("anthropic") {
		t.Fatal("the operator override selects the external provider")
	}
	needSh(t)
	failing := &CommandAI{Command: []string{"sh", "-c", "cat >/dev/null; head -c 1000 /dev/zero | tr '\\0' e >&2; exit 3"}, Timeout: 5 * time.Second}
	_, err := failing.Propose(ctx, req)
	if err == nil || strings.Count(err.Error(), "e") > 320 || !strings.Contains(err.Error(), "eee") {
		t.Fatalf("failing helper: %v", err)
	}
	huge := &CommandAI{Command: []string{"sh", "-c", "cat >/dev/null; head -c 1100000 /dev/zero | tr '\\0' x"}, Timeout: 5 * time.Second}
	if _, err := huge.Propose(ctx, req); err == nil || !strings.Contains(err.Error(), "1 MiB") {
		t.Fatalf("oversized output: %v", err)
	}
	m := telemetry.NewMetrics()
	usage := &CommandAI{Command: []string{"sh", "-c", `cat >/dev/null; echo '{"hypotheses":[],"usage":{"input_tokens":7,"output_tokens":5}}'`}, Timeout: 5 * time.Second, Metrics: m}
	if _, err := usage.Propose(ctx, req); err != nil {
		t.Fatal(err)
	}
	mfs, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, f := range mfs {
		if f.GetName() != telemetry.MModelTokens {
			continue
		}
		for _, mt := range f.GetMetric() {
			for _, l := range mt.GetLabel() {
				if l.GetName() == "direction" {
					got[l.GetValue()] = mt.GetCounter().GetValue()
				}
			}
		}
	}
	if got["input"] != 7 || got["output"] != 5 {
		t.Fatalf("token counters: %v", got)
	}
}

// With SF_DATABASE_URL the runtime migrates and opens the PostgreSQL store; an unreachable
// database is a migrate error.
func TestStoreOpenPGDatabase(t *testing.T) {
	storeRuntimeEnv(t)
	if _, err := Open(context.Background(), Options{DataDir: t.TempDir(), DatabaseURL: "postgres://sf:sf@127.0.0.1:1/sf?sslmode=disable&connect_timeout=2"}); err == nil || !strings.Contains(err.Error(), "migrate") {
		t.Fatalf("unreachable database: %v", err)
	}
	dsn := os.Getenv("SF_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("SF_TEST_PG_DSN not set (run `just go-test-pg`)")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("sf_runtime_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = admin.Close(context.Background())
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	rt := storeOpenRuntime(t, Options{DatabaseURL: u.String()})
	if err := rt.Svc.Store.Ping(ctx); err != nil {
		t.Fatalf("store: %v", err)
	}
}
