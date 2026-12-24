package plugins_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/plugins"
	"github.com/stateforensics/stateforensics/internal/plugins/plugintest"
)

func host(t *testing.T) (*plugins.Host, string) {
	t.Helper()
	dir := t.TempDir()
	return &plugins.Host{Dir: dir, Runner: plugintest.Runner}, dir
}

func code(err error) string {
	if e, ok := plugins.AsError(err); ok {
		return e.Code
	}
	if err != nil {
		return "untyped: " + err.Error()
	}
	return ""
}

func raw(t *testing.T, h *plugins.Host, m domain.PluginManifest, op string) (plugins.Response, plugins.ExecInfo, error) {
	t.Helper()
	return h.CallRaw(context.Background(), m, plugins.Request{Contract: m.Contract, Op: op, Input: json.RawMessage(`{}`)})
}

// The static preflight refuses malformed manifests, unsupported kinds and protocols, unsafe
// entrypoints, excessive quotas and every capability (the sandbox grants none).
func TestManifestPreflight(t *testing.T) {
	good := plugintest.Install(t, t.TempDir(), plugintest.TransformID, []byte("\x00asm\x01\x00\x00\x00"), nil)
	if err := plugins.ValidateManifest(good); err != nil {
		t.Fatalf("valid manifest refused: %v", err)
	}
	cases := map[string]struct {
		mut  func(*domain.PluginManifest)
		want string
	}{
		"bad name":          {func(m *domain.PluginManifest) { m.Name = "Bad_Name" }, plugins.CodeInvalidManifest},
		"bad version":       {func(m *domain.PluginManifest) { m.Version = "1.0" }, plugins.CodeInvalidManifest},
		"unpinned digest":   {func(m *domain.PluginManifest) { m.Digest = "latest" }, plugins.CodeInvalidManifest},
		"other protocol":    {func(m *domain.PluginManifest) { m.Protocol = "sf-plugin/9" }, plugins.CodeInvalidManifest},
		"connector kind":    {func(m *domain.PluginManifest) { m.Kind = "connector" }, plugins.CodeNotGrantable},
		"wrong contract":    {func(m *domain.PluginManifest) { m.Contract = plugins.ContractLabAction }, plugins.CodeInvalidManifest},
		"bad licence":       {func(m *domain.PluginManifest) { m.License = "Proprietary-Whatever" }, plugins.CodeInvalidManifest},
		"traversal":         {func(m *domain.PluginManifest) { m.Entrypoint = "../../bin/sh" }, plugins.CodeInvalidManifest},
		"absolute entry":    {func(m *domain.PluginManifest) { m.Entrypoint = "/bin/sh" }, plugins.CodeInvalidManifest},
		"memory over max":   {func(m *domain.PluginManifest) { m.Limits.MemoryMB = 1 << 20 }, plugins.CodeInvalidManifest},
		"timeout over max":  {func(m *domain.PluginManifest) { m.TimeoutMs = 10_000_000 }, plugins.CodeInvalidManifest},
		"network cap":       {func(m *domain.PluginManifest) { m.Capabilities = []string{"network:example.test:443"} }, plugins.CodeNotGrantable},
		"filesystem cap":    {func(m *domain.PluginManifest) { m.Capabilities = []string{"fs:tmp"} }, plugins.CodeNotGrantable},
		"transform actions": {func(m *domain.PluginManifest) { m.Actions = []string{"x@1"} }, plugins.CodeInvalidManifest},
	}
	for name, c := range cases {
		m := good
		m.Capabilities = nil
		c.mut(&m)
		if got := code(plugins.ValidateManifest(m)); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	lab := good
	lab.Kind, lab.Contract, lab.EntityTypes, lab.Actions = plugins.KindLabAdapter, plugins.ContractLabAction, nil, []string{"warehouse.direct-set@1"}
	if got := code(plugins.ValidateManifest(lab)); got != plugins.CodeNotGrantable {
		t.Errorf("direct-mutation lab action: got %q", got)
	}
	// A manual correction is a reviewer proposal, never an executable lab action (SF-FR-28).
	lab.Actions = []string{"erp.manual-correction@1"}
	if got := code(plugins.ValidateManifest(lab)); got != plugins.CodeNotGrantable {
		t.Errorf("manual-correction lab action: got %q", got)
	}
}

// A compliant transform plugin runs in the sandbox and its typed output is validated.
func TestTransformRunsInSandbox(t *testing.T) {
	h, dir := host(t)
	m := plugintest.Install(t, dir, plugintest.TransformID, plugintest.Build(t, plugintest.TransformID), nil)
	v := func(s string) *string { return &s }
	in := plugins.TransformInput{Source: "erp", EntityType: "order_line", CanonicalFields: []string{"order_no", "qty"},
		Records: []plugins.TransformRecord{{Index: 0, Fields: map[string]*string{"ORDER_NO": v("10482"), "Qty": v("10")}}, {Index: 3, Fields: map[string]*string{"qty": v("1")}}}}
	out, err := h.Transform(context.Background(), m, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Records) != 1 || *out.Records[0].Fields["order_no"] != "10482" || *out.Records[0].Fields["qty"] != "10" {
		t.Fatalf("records: %+v", out.Records)
	}
	if len(out.Rejects) != 1 || out.Rejects[0].Index != 3 || out.Rejects[0].Reason != "missing_order_no" {
		t.Fatalf("rejects: %+v", out.Rejects)
	}
	// An entity type outside the plugin's declaration is refused by the plugin, typed.
	in.EntityType = "invoice"
	if _, err := h.Transform(context.Background(), m, in); code(err) != plugins.CodeRefused {
		t.Fatalf("undeclared entity type: %v", err)
	}
}

// The sandbox exposes no filesystem, network or environment, and runs are deterministic:
// clock, randomness and output are identical across runs, and sleeping takes no real time.
func TestSandboxIsIsolatedAndDeterministic(t *testing.T) {
	h, dir := host(t)
	m := plugintest.Install(t, dir, plugintest.TransformID, plugintest.Build(t, plugintest.TransformID), nil)
	if _, _, err := raw(t, h, m, "describe"); err != nil { // compile outside the timing
		t.Fatal(err)
	}
	t0 := time.Now()
	r1, info, err := raw(t, h, m, "sf-test-probe")
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(t0) > 5*time.Second {
		t.Fatalf("a 10 s guest sleep must not take real time: %v", time.Since(t0))
	}
	var p struct {
		ReadFile  bool     `json:"read_file"`
		WriteFile bool     `json:"write_file"`
		ReadDir   bool     `json:"read_dir"`
		Dial      bool     `json:"dial"`
		Environ   []string `json:"environ"`
		Args      []string `json:"args"`
		Now       string   `json:"now"`
		Random    string   `json:"random"`
		SleptMs   int64    `json:"slept_ms"`
	}
	if err := json.Unmarshal(r1.Output, &p); err != nil {
		t.Fatal(err)
	}
	if !p.ReadFile || !p.WriteFile || !p.ReadDir {
		t.Fatalf("filesystem must be unavailable: %+v", p)
	}
	if !p.Dial {
		t.Fatalf("network must be unavailable: %+v", p)
	}
	if len(p.Environ) != 0 || len(p.Args) != 1 || p.Args[0] != "plugin" {
		t.Fatalf("environment must be empty and argv fixed: %v %v", p.Environ, p.Args)
	}
	if !strings.HasPrefix(p.Now, "2000-01-01T00:00:") {
		t.Fatalf("wall clock must be the fixed sandbox epoch, got %s", p.Now)
	}
	if p.SleptMs < 10_000 {
		t.Fatalf("virtual time must advance by the requested sleep: %d ms", p.SleptMs)
	}
	if !info.Closed {
		t.Fatal("sandbox must be closed after the run")
	}
	for i := 0; i < 2; i++ {
		r2, _, err := raw(t, h, m, "sf-test-probe")
		if err != nil {
			t.Fatal(err)
		}
		if string(r2.Output) != string(r1.Output) {
			t.Fatalf("runs differ:\n%s\n%s", r1.Output, r2.Output)
		}
	}
}

// Time, memory and output quotas stop hostile plugins with typed errors; a crash is a
// typed failure; nothing is returned from a failed run.
func TestSandboxEnforcesLimits(t *testing.T) {
	h, dir := host(t)
	bin := plugintest.Build(t, plugintest.TransformID)
	m := plugintest.Install(t, dir, plugintest.TransformID, bin, nil)
	// The cap sits 16 MiB above the memory the module itself declares as its minimum: that
	// minimum depends on the Go release that built the sample (Go 1.26 asks for about 35 MiB,
	// newer releases for less), and a fixed cap below it rejects the module before the hog runs.
	memMB := int((plugintest.MinMemoryPages(t, bin)+15)/16) + 16
	cases := []struct {
		op        string
		timeoutMs int
		want      string
	}{
		{"sf-test-spin", 1500, plugins.CodeTimeout},
		{"sf-test-hog", 30_000, plugins.CodeQuota},
		{"sf-test-flood", 30_000, plugins.CodeQuota},
		{"sf-test-crash", 30_000, plugins.CodeFailed},
	}
	for _, c := range cases {
		m.TimeoutMs, m.Limits = 60_000, domain.PluginLimits{MemoryMB: memMB, OutputBytes: 256 << 10}
		if _, _, err := raw(t, h, m, "describe"); err != nil { // compile outside the timing
			t.Fatal(err)
		}
		m.TimeoutMs = c.timeoutMs
		t0 := time.Now()
		_, info, err := raw(t, h, m, c.op)
		if got := code(err); got != c.want {
			t.Errorf("%s: got %q (%v), want %q", c.op, got, err, c.want)
		}
		if el := time.Since(t0); el > 20*time.Second {
			t.Errorf("%s: took %v", c.op, el)
		}
		if !info.Closed {
			t.Errorf("%s: sandbox left open", c.op)
		}
	}
	// The CPU budget bounds the run too (the guest is single-threaded).
	m.TimeoutMs, m.Limits.CPUMs = 60_000, 500
	t0 := time.Now()
	if _, _, err := raw(t, h, m, "sf-test-spin"); code(err) != plugins.CodeTimeout || time.Since(t0) > 15*time.Second {
		t.Fatalf("cpu budget: %v after %v", err, time.Since(t0))
	}
	// A caller cancellation ends the run as cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	m.Limits.CPUMs = 0
	if _, _, err := h.CallRaw(ctx, m, plugins.Request{Contract: m.Contract, Op: "sf-test-spin", Input: json.RawMessage(`{}`)}); code(err) != plugins.CodeCancelled {
		t.Fatalf("cancel: %v", err)
	}
}

// Modules that import host functions other than WASI, and files that are not WebAssembly,
// never run.
func TestSandboxRefusesForeignImportsAndInvalidModules(t *testing.T) {
	h, dir := host(t)
	// (module (type (func)) (import "env" "f" (func (type 0))))
	foreign := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x04, 0x01, 0x60, 0x00, 0x00,
		0x02, 0x09, 0x01, 0x03, 'e', 'n', 'v', 0x01, 'f', 0x00, 0x00}
	m := plugintest.Install(t, dir, plugintest.TransformID, foreign, nil)
	if _, _, err := raw(t, h, m, "describe"); code(err) != plugins.CodePolicy {
		t.Fatalf("foreign import: %v", err)
	}
	id := plugintest.Identity{Name: "not-wasm", Version: "1.0.0", Kind: plugins.KindTransform}
	m2 := plugintest.Install(t, dir, id, []byte("#!/bin/sh\necho hi\n"), nil)
	if _, _, err := raw(t, h, m2, "describe"); code(err) != plugins.CodeArtifact {
		t.Fatalf("not wasm: %v", err)
	}
}

// The pinned digest is checked before every run: an artifact replaced on disk fails closed,
// and symlinks or traversal out of the plugin directory are refused.
func TestDigestPinFailsClosed(t *testing.T) {
	h, dir := host(t)
	m := plugintest.Install(t, dir, plugintest.TransformID, plugintest.Build(t, plugintest.TransformID), nil)
	if _, _, err := raw(t, h, m, "describe"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, m.Name, m.Version, "plugin.wasm")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, append(b, 0), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := raw(t, h, m, "describe"); code(err) != plugins.CodeDigest {
		t.Fatalf("replaced artifact: %v", err)
	}
	if err := (&plugins.Host{}).Dir; err != "" {
		t.Fatal("zero host has a directory")
	}
	if _, _, err := (&plugins.Host{}).CallRaw(context.Background(), m, plugins.Request{}); code(err) != plugins.CodeSandbox {
		t.Fatalf("unconfigured host: %v", err)
	}
}

// The contract suite passes for a compliant plugin, and because the sandbox is
// deterministic its digest is reproducible run over run.
func TestConformanceSuiteIsReproducible(t *testing.T) {
	for _, tc := range []struct {
		id plugintest.Identity
		fx string
	}{{plugintest.TransformID, plugintest.TransformFixtures}, {plugintest.LabID, plugintest.LabFixtures}} {
		h, dir := host(t)
		m := plugintest.Install(t, dir, tc.id, plugintest.Build(t, tc.id), []byte(tc.fx))
		r1, err := plugins.RunSuite(context.Background(), h, m)
		if err != nil {
			t.Fatal(err)
		}
		if !r1.Passed || len(r1.Cases) != len(plugins.SuiteCases) {
			t.Fatalf("%s suite: %+v", tc.id.Name, r1.Cases)
		}
		r2, err := plugins.RunSuite(context.Background(), h, m)
		if err != nil {
			t.Fatal(err)
		}
		if r1.Digest != r2.Digest || r1.Digest != plugins.SuiteDigest(r1) || r1.Runner != "wasm" {
			t.Fatalf("%s: suite digest not reproducible: %s vs %s", tc.id.Name, r1.Digest, r2.Digest)
		}
		// A plugin whose golden output differs fails the normal case.
		bad := strings.Replace(tc.fx, "missing_order_no", "other_reason", 1)
		bad = strings.Replace(bad, "SHIPPED\"}", "LOST\"}", 1)
		_ = os.WriteFile(filepath.Join(dir, m.Name, m.Version, "conformance.json"), []byte(bad), 0o644)
		r3, err := plugins.RunSuite(context.Background(), h, m)
		if err != nil {
			t.Fatal(err)
		}
		if r3.Passed || r3.Digest == r1.Digest {
			t.Fatalf("%s: suite must fail on a golden mismatch", tc.id.Name)
		}
	}
}
