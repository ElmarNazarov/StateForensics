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
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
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

type Runtime struct {
	Svc     *service.Service
	cleanup []func()
}

func (r *Runtime) Close() {
	for i := len(r.cleanup) - 1; i >= 0; i-- {
		r.cleanup[i]()
	}
}

func Open(ctx context.Context, o Options) (*Runtime, error) {
	if o.DataDir == "" {
		o.DataDir = DefaultDataDir()
	}
	if o.DatabaseURL == "" {
		o.DatabaseURL = os.Getenv("SF_DATABASE_URL")
	}
	if o.ImportRoot == "" {
		o.ImportRoot = env("SF_IMPORT_ROOT", ".")
	}
	if err := os.MkdirAll(o.DataDir, 0o700); err != nil {
		return nil, err
	}
	rt := &Runtime{}
	var st storage.Store
	var err error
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
		s3, err := cas.NewS3(ep, os.Getenv("SF_S3_ACCESS_KEY"), os.Getenv("SF_S3_SECRET_KEY"), env("SF_S3_BUCKET", "stateforensics"), os.Getenv("SF_S3_INSECURE") == "")
		if err != nil {
			return nil, err
		}
		cs = s3
	}
	eng := engine.New()
	eng.Bin = EngineBin()
	cfg := service.Config{DataDir: o.DataDir, ImportRoot: o.ImportRoot, AllowSelfApproval: o.Local || os.Getenv("SF_ALLOW_SELF_APPROVAL") == "true",
		LabProfile: env("SF_LAB_PROFILE", lab.Profile),
		// Shared bundle signing key (with SF_BUNDLE_PUBLIC_KEY), e.g. from a Kubernetes Secret, so
		// every replica signs alike; otherwise a key is generated under DataDir/keys.
		SigningKey: os.Getenv("SF_BUNDLE_SIGNING_KEY")}
	if hs := os.Getenv("SF_ALLOW_HOSTS"); hs != "" {
		cfg.AllowHosts = strings.Split(hs, ",")
	}
	svc := service.New(st, cs, eng, cfg)
	svc.Jobs.Inline = o.InlineJobs
	// Lab profiles: SF_LAB_PROFILES="compose-demo@1=http://labsvc:8099"; local mode starts the
	// fixture in-process on loopback.
	runner := &lab.Runner{Profiles_: map[string]string{}, HTTP: nil}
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
	if len(runner.Profiles_) > 0 {
		if runner.HTTP == nil {
			runner.HTTP = defaultHTTP()
		}
		svc.Lab = runner
	}
	if cmd := os.Getenv("SF_AI_CMD"); cmd != "" {
		svc.AI = &CommandAI{Command: strings.Fields(cmd), Timeout: 60 * time.Second}
	}
	rt.Svc = svc
	return rt, nil
}

// CommandAI runs the Python AI package as a subprocess. Only provider configuration env vars
// are forwarded; the subprocess receives a redacted case and returns typed hypotheses.
type CommandAI struct {
	Command []string
	Timeout time.Duration
}

func (c *CommandAI) Name() string { return strings.Join(c.Command, " ") }

var aiEnv = []string{"PATH", "HOME", "SYSTEMROOT", "SF_AI_PROVIDER", "SF_AI_MODEL", "SF_AI_BASE_URL", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "PYTHONPATH"}

func (c *CommandAI) Propose(ctx context.Context, req service.AIRequest) ([]json.RawMessage, error) {
	if len(c.Command) == 0 {
		return nil, errors.New("no AI command")
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	in, _ := json.Marshal(req)
	cmd := exec.CommandContext(ctx, c.Command[0], c.Command[1:]...)
	cmd.Stdin = bytes.NewReader(in)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	for _, k := range aiEnv {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	if err := cmd.Run(); err != nil {
		msg := errb.String()
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("%v: %s", err, msg)
	}
	if out.Len() > 1<<20 {
		return nil, errors.New("AI output exceeds 1 MiB")
	}
	var resp struct {
		Hypotheses []json.RawMessage `json:"hypotheses"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		return nil, fmt.Errorf("AI output is not typed JSON: %w", err)
	}
	return resp.Hypotheses, nil
}

func defaultHTTP() *http.Client { return &http.Client{Timeout: 2 * time.Minute} }
