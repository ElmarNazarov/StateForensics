// Package runtime wires a Service from environment configuration for every binary (API,
// worker, CLI local backend, MCP local mode). Defaults are local, offline and loopback-only.
package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/internal/plugins"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

type Options struct {
	DataDir     string
	DatabaseURL string
	ImportRoot  string
	Local       bool // personal mode: self-approval allowed (audited), in-process lab
	InlineJobs  bool
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// DefaultDataDir is ./.stateforensics unless SF_DATA_DIR is set.
func DefaultDataDir() string { return env("SF_DATA_DIR", ".stateforensics") }

// EngineBin resolves the sf-engine binary: SF_ENGINE_BIN, next to this executable, or PATH.
func EngineBin() string {
	if v := os.Getenv("SF_ENGINE_BIN"); v != "" {
		return v
	}
	name := "sf-engine"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return name
}

// DefaultImportDir is the import root under the data directory when SF_IMPORT_ROOT is unset.
const DefaultImportDir = "imports"

// CheckImportRoot refuses an import root that would expose platform state to file sources:
// the data directory itself, any directory that contains it (except in personal local mode,
// where reserved entries are still blocked on every read), or a reserved entry inside it.
func CheckImportRoot(importRoot, dataDir string, local bool) error {
	ir, err := absReal(importRoot)
	if err != nil {
		return fmt.Errorf("import root %q: %w", importRoot, err)
	}
	dd, err := absReal(dataDir)
	if err != nil {
		return fmt.Errorf("data dir %q: %w", dataDir, err)
	}
	if samePath(ir, dd) {
		return fmt.Errorf("SF_IMPORT_ROOT (%s) must not be the data directory; use a dedicated directory such as %s", ir, filepath.Join(dd, DefaultImportDir))
	}
	if within(dd, ir) && !local {
		return fmt.Errorf("SF_IMPORT_ROOT (%s) must not contain the data directory (%s); use a dedicated directory", ir, dd)
	}
	for _, e := range service.ReservedDataEntries {
		if within(ir, filepath.Join(dd, e)) {
			return fmt.Errorf("SF_IMPORT_ROOT (%s) must not be inside the reserved data path %s", ir, filepath.Join(dd, e))
		}
	}
	return nil
}

// absReal returns the absolute path with symlinks resolved for the part that exists.
func absReal(p string) (string, error) {
	a, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rest := ""
	cur := a
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return a, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// within reports whether p equals dir or lies below it.
func within(p, dir string) bool {
	p, dir = filepath.Clean(p), filepath.Clean(dir)
	if samePath(p, dir) {
		return true
	}
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// ErrLocalTeamStore refuses local personal mode against a team database (SF_DATABASE_URL).
var ErrLocalTeamStore = &service.Error{Code: service.CodePolicyDenied, Status: 403,
	Message: "local mode cannot open a team database (SF_DATABASE_URL is set): use --server with a token, or unset SF_DATABASE_URL"}

type Runtime struct {
	Svc     *service.Service
	cleanup []func()
}

func (r *Runtime) Close() {
	for i := len(r.cleanup) - 1; i >= 0; i-- {
		r.cleanup[i]()
	}
}

func Open(ctx context.Context, o Options) (_ *Runtime, err error) {
	if o.DataDir == "" {
		o.DataDir = DefaultDataDir()
	}
	if o.DatabaseURL == "" {
		o.DatabaseURL = os.Getenv("SF_DATABASE_URL")
	}
	if o.Local && o.DatabaseURL != "" {
		// Personal mode mints a local admin token and allows audited self-approval; on a
		// shared team database that would bypass four-eyes review. Team stores go through
		// the API server (--server), which enforces the team policy.
		return nil, ErrLocalTeamStore
	}
	if err := os.MkdirAll(o.DataDir, 0o700); err != nil {
		return nil, err
	}
	if o.ImportRoot == "" {
		o.ImportRoot = os.Getenv("SF_IMPORT_ROOT")
	}
	if o.ImportRoot == "" {
		// Dedicated directory: never the data directory itself, which holds the bootstrap
		// token, signing key, secrets, CAS and metadata.
		o.ImportRoot = filepath.Join(o.DataDir, DefaultImportDir)
		if err := os.MkdirAll(o.ImportRoot, 0o750); err != nil {
			return nil, err
		}
	}
	if err := CheckImportRoot(o.ImportRoot, o.DataDir, o.Local); err != nil {
		return nil, err
	}
	rt := &Runtime{}
	// A failed start-up releases what it opened (store lock and handle, in-process lab).
	defer func() {
		if err != nil {
			rt.Close()
		}
	}()
	var st storage.Store
	if o.DatabaseURL != "" {
		if err := storage.Migrate(ctx, o.DatabaseURL); err != nil {
			return nil, fmt.Errorf("migrate: %w", err)
		}
		st, err = storage.NewPGStore(ctx, o.DatabaseURL)
	} else {
		st, err = storage.NewFileStore(filepath.Join(o.DataDir, "meta"))
	}
	if err != nil {
		return nil, err
	}
	rt.cleanup = append(rt.cleanup, func() { _ = st.Close() })
	var cs cas.Store = cas.FS{Root: filepath.Join(o.DataDir, "cas")}
	if ep := os.Getenv("SF_S3_ENDPOINT"); ep != "" {
		host, secure, err := cas.ParseS3Endpoint(ep, os.Getenv("SF_S3_INSECURE") != "")
		if err != nil {
			return nil, err
		}
		s3, err := cas.NewS3(host, os.Getenv("SF_S3_ACCESS_KEY"), os.Getenv("SF_S3_SECRET_KEY"), env("SF_S3_BUCKET", "stateforensics"), secure)
		if err != nil {
			return nil, err
		}
		cs = s3
	}
	eng := engine.New()
	eng.Bin = EngineBin()
	cfg := service.Config{DataDir: o.DataDir, ImportRoot: o.ImportRoot, AllowSelfApproval: (o.Local && o.DatabaseURL == "") || os.Getenv("SF_ALLOW_SELF_APPROVAL") == "true",
		LabProfile: env("SF_LAB_PROFILE", lab.Profile),
		// Shared bundle signing key (with SF_BUNDLE_PUBLIC_KEY), e.g. from a Kubernetes Secret, so
		// every replica signs alike; otherwise a key is generated under DataDir/keys.
		SigningKey: os.Getenv("SF_BUNDLE_SIGNING_KEY"),
		// Shared schedule HMAC key (every API and worker replica must agree); otherwise a key is
		// generated under DataDir/keys.
		ScheduleKey: os.Getenv("SF_SCHEDULE_SIGNING_KEY")}
	if hs := os.Getenv("SF_ALLOW_HOSTS"); hs != "" {
		cfg.AllowHosts = strings.Split(hs, ",")
	}
	// SF_MAX_EVENTS: the deployment's reconciliation event budget (default and per-project
	// maximum; default 5,000,000).
	if v := os.Getenv("SF_MAX_EVENTS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("SF_MAX_EVENTS must be a positive integer, got %q", v)
		}
		cfg.MaxEvents = n
	}
	// SF_QUOTA_*: per-project ingest quotas (deployment default and maximum; unset = unlimited).
	if cfg.IngestQuotas, err = service.ParseIngestQuotas(os.Getenv("SF_QUOTA_QUARANTINE_RECORDS"), os.Getenv("SF_QUOTA_STORAGE_BYTES"),
		os.Getenv("SF_QUOTA_INGEST_BYTES"), os.Getenv("SF_QUOTA_INGEST_PERIOD")); err != nil {
		return nil, err
	}
	if err := accessConfig(&cfg); err != nil {
		return nil, err
	}
	if err := lifecycleConfig(&cfg); err != nil {
		return nil, err
	}
	svc := service.New(st, cs, eng, cfg)
	svc.Jobs.Inline = o.InlineJobs
	if svc.Plugins, err = pluginHost(); err != nil {
		return nil, err
	}
	// Team profile: which worker pools this process serves and the cluster-wide quotas (every
	// replica must be given the same quota values).
	if svc.Jobs.Pools, err = service.ParsePools(os.Getenv("SF_WORKER_POOLS")); err != nil {
		return nil, err
	}
	if svc.Jobs.Quota, err = service.ParseQuota(os.Getenv("SF_QUOTA_PROJECT_RUNNING"), os.Getenv("SF_QUOTA_PROJECT_QUEUED"), os.Getenv("SF_QUOTA_POOL_RUNNING")); err != nil {
		return nil, err
	}
	// Lab profiles: SF_LAB_PROFILES="compose-demo@1=http://labsvc:8099"; local mode starts the
	// fixture in-process on loopback.
	// SF_LAB_ALLOW_HOSTS="lab,lab.internal" lists the non-loopback lab hostnames accepted.
	// SF_LAB_SECRET signs every runner → lab call per trial (the lab refuses unsigned calls).
	runner := &lab.Runner{Profiles_: map[string]string{}, HTTP: nil, Secret: []byte(os.Getenv("SF_LAB_SECRET"))}
	if hs := os.Getenv("SF_LAB_ALLOW_HOSTS"); hs != "" {
		runner.AllowHosts = strings.Split(hs, ",")
	}
	for _, kv := range strings.Split(os.Getenv("SF_LAB_PROFILES"), ",") {
		if k, v, ok := strings.Cut(strings.TrimSpace(kv), "="); ok {
			runner.Profiles_[k] = v
		}
	}
	if len(runner.Profiles_) == 0 && (o.Local || os.Getenv("SF_LAB_INPROCESS") == "1") {
		r, stop, err := lab.StartInProcess()
		if err != nil {
			return nil, err
		}
		rt.cleanup = append(rt.cleanup, stop)
		runner = r
	}
	if svc.Plugins != nil {
		// Approved lab-adapter plugins serve the plugin-lab@1 profile on loopback. It checks
		// the runner's per-trial signatures (same secret) and pins actions to the authority
		// source named by SF_PLUGIN_LAB_AUTHORITY_SOURCE (unset: the whole entity).
		base, stop, err := plugins.StartLabProfile(&plugins.LabProfile{Host: svc.Plugins, Resolve: svc.LabPlugin, List: svc.LabPlugins,
			Secret: runner.Secret, AuthoritySource: os.Getenv("SF_PLUGIN_LAB_AUTHORITY_SOURCE")})
		if err != nil {
			return nil, err
		}
		rt.cleanup = append(rt.cleanup, stop)
		runner.Profiles_[plugins.LabProfileName] = base
	}
	if len(runner.Profiles_) > 0 {
		if runner.HTTP == nil {
			runner.HTTP = defaultHTTP()
		}
		// Lab calls carry the job's traceparent (wrapping the runner's own proxy-free,
		// address-checked transport); rehearsal time and actions are measured.
		runner.Wrap = telemetry.Transport
		svc.Lab = service.InstrumentLab(runner, svc.Metrics)
	}
	if slices.Contains(svc.Jobs.Pools, service.PoolLab) && svc.Lab == nil {
		return nil, errors.New("SF_WORKER_POOLS includes lab but no lab profile is configured (SF_LAB_PROFILES)")
	}
	if cmd := os.Getenv("SF_AI_CMD"); cmd != "" {
		svc.AI = &CommandAI{Command: strings.Fields(cmd), Timeout: 60 * time.Second, Metrics: svc.Metrics}
	}
	rt.Svc = svc
	return rt, nil
}

// pluginHost configures plugin execution from SF_PLUGIN_DIR (unset: plugins can be
// registered but never run). Plugins are WebAssembly modules executed by the in-process
// wazero sandbox (no filesystem, network or environment; deterministic; quotas enforced).
func pluginHost() (*plugins.Host, error) {
	dir := os.Getenv("SF_PLUGIN_DIR")
	if dir == "" {
		return nil, nil
	}
	return &plugins.Host{Dir: dir, Runner: &plugins.WasmRunner{}}, nil
}

// CommandAI runs the Python AI package as a subprocess. The subprocess receives a redacted
// case and returns typed hypotheses. It runs exactly the provider the project selected
// (AIRequest.Provider): "local" is always available; an external provider only when it is the
// one the operator configured (SF_AI_PROVIDER). Only that provider's configuration and key
// are forwarded, so a local project never sees external credentials.
type CommandAI struct {
	Command []string
	Timeout time.Duration
	// Operator overrides SF_AI_PROVIDER as the operator-configured external provider.
	Operator string
	// Metrics counts calls, time and the tokens the helper reports (nil: not counted).
	Metrics *telemetry.Metrics
}

func (c *CommandAI) Name() string { return strings.Join(c.Command, " ") }

func (c *CommandAI) operator() string {
	if c.Operator != "" {
		return strings.ToLower(c.Operator)
	}
	return strings.ToLower(os.Getenv("SF_AI_PROVIDER"))
}

// Supports reports whether this deployment can honour a project's provider selection.
func (c *CommandAI) Supports(provider string) bool {
	switch provider {
	case "local":
		return true
	case "openai", "anthropic":
		return provider == c.operator()
	}
	return false
}

var aiBaseEnv = []string{"PATH", "HOME", "SYSTEMROOT", "PYTHONPATH"}

var aiProviderEnv = map[string][]string{
	"local":     nil,
	"openai":    {"SF_AI_MODEL", "SF_AI_BASE_URL", "OPENAI_API_KEY"},
	"anthropic": {"SF_AI_MODEL", "SF_AI_BASE_URL", "ANTHROPIC_API_KEY"},
}

func (c *CommandAI) Propose(ctx context.Context, req service.AIRequest) ([]json.RawMessage, error) {
	hyps, _, err := c.ProposeWithRejections(ctx, req)
	return hyps, err
}

// ProposeWithRejections runs the AI helper and returns its proposals and the proposals it
// rejected itself (kept for the audit trail).
func (c *CommandAI) ProposeWithRejections(ctx context.Context, req service.AIRequest) (hyps, rejected []json.RawMessage, err error) {
	if len(c.Command) == 0 {
		return nil, nil, errors.New("no AI command")
	}
	if !c.Supports(req.Provider) {
		return nil, nil, fmt.Errorf("AI provider %q is not configured on this deployment", req.Provider)
	}
	ctx, span := telemetry.Start(ctx, "ai propose", telemetry.SpanAttributes(attribute.String("sf.ai.provider", req.Provider)))
	defer span.End()
	start := time.Now()
	defer func() {
		outcome := "ok"
		if err != nil {
			outcome = "error"
		}
		c.Metrics.Inc(telemetry.MModelCalls, req.Provider, outcome)
		c.Metrics.Observe(telemetry.MModelSeconds, time.Since(start).Seconds(), req.Provider)
	}()
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	in, _ := json.Marshal(req)
	cmd := exec.CommandContext(ctx, c.Command[0], c.Command[1:]...)
	cmd.Stdin = bytes.NewReader(in)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.Env = append([]string{"SF_AI_PROVIDER=" + req.Provider}, telemetry.SubprocessEnv(ctx)...)
	for _, k := range append(slices.Clone(aiBaseEnv), aiProviderEnv[req.Provider]...) {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	if err := cmd.Run(); err != nil {
		msg := errb.String()
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, nil, fmt.Errorf("%v: %s", err, msg)
	}
	if out.Len() > 1<<20 {
		return nil, nil, errors.New("AI output exceeds 1 MiB")
	}
	var resp struct {
		Hypotheses []json.RawMessage `json:"hypotheses"`
		Rejected   []json.RawMessage `json:"rejected"`
		// Usage is the token count the provider reported, when the helper passes it on.
		Usage *struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		return nil, nil, fmt.Errorf("AI output is not typed JSON: %w", err)
	}
	if u := resp.Usage; u != nil {
		c.Metrics.Add(telemetry.MModelTokens, float64(max(u.InputTokens, 0)), req.Provider, "input")
		c.Metrics.Add(telemetry.MModelTokens, float64(max(u.OutputTokens, 0)), req.Provider, "output")
	}
	return resp.Hypotheses, resp.Rejected, nil
}

func defaultHTTP() *http.Client { return &http.Client{Timeout: 2 * time.Minute} }

// accessConfig reads token and session lifetimes and the Vault resolver from the
// environment (SF-NFR-13, SF-NFR-15):
//
//	SF_TOKEN_DEFAULT_TTL_HOURS  default API token lifetime (7 days)
//	SF_TOKEN_MAX_TTL_HOURS      longest API token lifetime that may be requested (90 days)
//	SF_SESSION_TTL_HOURS        longest browser session (8 hours)
//	SF_VAULT_ADDR, SF_VAULT_TOKEN_FILE, SF_VAULT_KV_MOUNT, SF_VAULT_PREFIX,
//	SF_VAULT_NAMESPACE, SF_VAULT_CACERT, SF_VAULT_ALLOW_PLAINTEXT  vault:// secret references
func accessConfig(cfg *service.Config) error {
	hours := func(k string) (time.Duration, error) {
		v := os.Getenv(k)
		if v == "" {
			return 0, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("%s must be a positive number of hours", k)
		}
		return time.Duration(n) * time.Hour, nil
	}
	var err error
	if cfg.TokenDefaultTTL, err = hours("SF_TOKEN_DEFAULT_TTL_HOURS"); err != nil {
		return err
	}
	if cfg.TokenMaxTTL, err = hours("SF_TOKEN_MAX_TTL_HOURS"); err != nil {
		return err
	}
	if cfg.SessionTTL, err = hours("SF_SESSION_TTL_HOURS"); err != nil {
		return err
	}
	if addr := os.Getenv("SF_VAULT_ADDR"); addr != "" {
		v, err := sources.NewVaultKV(sources.VaultConfig{Addr: addr, TokenFile: os.Getenv("SF_VAULT_TOKEN_FILE"), Mount: os.Getenv("SF_VAULT_KV_MOUNT"),
			Prefix: os.Getenv("SF_VAULT_PREFIX"), Namespace: os.Getenv("SF_VAULT_NAMESPACE"), CAFile: os.Getenv("SF_VAULT_CACERT"),
			AllowPlaintext: os.Getenv("SF_VAULT_ALLOW_PLAINTEXT") == "true"})
		if err != nil {
			return err
		}
		cfg.Vault = v
	}
	return nil
}
