package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// MaxArtifactBytes caps a plugin artifact read at load.
const MaxArtifactBytes = 256 << 20

// ExecSpec is one sandboxed run.
type ExecSpec struct {
	// Binary is the digest-verified artifact; runners execute these bytes, never the
	// installed file, so a swap after verification cannot take effect.
	Binary []byte
	Stdin  []byte
	Limits Limits
}

// ExecInfo describes a finished run (also on error) for cleanup checks and diagnostics. It
// never contains plugin output beyond byte counts.
type ExecInfo struct {
	Runner      string
	ExitCode    int
	StdoutBytes int
	StderrBytes int
	Duration    time.Duration
	// Closed reports that the run's sandbox (module instance and runtime) was torn down.
	Closed bool
}

// Runner executes a plugin artifact in a sandbox. The production implementation is
// WasmRunner (WebAssembly under wazero: no filesystem, no network, no environment,
// deterministic clocks and randomness, memory/time/output quotas).
type Runner interface {
	Name() string
	Exec(ctx context.Context, spec ExecSpec) ([]byte, ExecInfo, error)
}

// Host loads, verifies and calls installed plugins.
type Host struct {
	// Dir is the plugin directory (SF_PLUGIN_DIR): artifacts live at <Dir>/<name>/<version>/,
	// installed there explicitly by a trusted administrator.
	Dir    string
	Runner Runner
	// Observe, when set, receives every run's ExecInfo (the conformance suite's cleanup case).
	Observe func(ExecInfo)
}

// PluginDir is the installation directory of one manifest.
func (h *Host) PluginDir(m domain.PluginManifest) (string, error) {
	if h == nil || h.Dir == "" {
		return "", errf(CodeSandbox, "plugin execution is not configured (set SF_PLUGIN_DIR)")
	}
	if !nameRe.MatchString(m.Name) || !semverRe.MatchString(m.Version) {
		return "", errf(CodeInvalidManifest, "invalid plugin name or version")
	}
	return filepath.Join(h.Dir, m.Name, m.Version), nil
}

// readInstalled reads a regular file inside the plugin's directory, refusing traversal and
// symlinks anywhere below the plugin directory.
func (h *Host) readInstalled(m domain.PluginManifest, rel string, limit int64) ([]byte, error) {
	dir, err := h.PluginDir(m)
	if err != nil {
		return nil, err
	}
	if err := validEntrypoint(rel); err != nil {
		return nil, errf(CodeArtifact, "%s", err.(*Error).Message)
	}
	cur := dir
	for _, part := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			return nil, errf(CodeArtifact, "%s is not installed under the plugin directory", rel)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, errf(CodeArtifact, "%s: symlinks are refused in plugin directories", rel)
		}
	}
	f, err := os.Open(cur)
	if err != nil {
		return nil, errf(CodeArtifact, "open %s: %v", rel, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errf(CodeArtifact, "%s is not a regular file", rel)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, errf(CodeArtifact, "read %s: %v", rel, err)
	}
	if int64(len(b)) > limit {
		return nil, errf(CodeArtifact, "%s exceeds %d bytes", rel, limit)
	}
	return b, nil
}

// Digest is the sha256 digest string of b.
func Digest(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// LoadArtifact reads the installed entrypoint and verifies its pinned digest. It is called at
// registration and before every run: an artifact replaced on disk fails closed.
func (h *Host) LoadArtifact(m domain.PluginManifest) ([]byte, error) {
	b, err := h.readInstalled(m, m.Entrypoint, MaxArtifactBytes)
	if err != nil {
		return nil, err
	}
	if got := Digest(b); got != m.Digest {
		return nil, errf(CodeDigest, "artifact digest %s does not match the pinned digest %s", got, m.Digest)
	}
	return b, nil
}

// Fixtures reads the plugin's conformance fixtures (conformance.json next to the entrypoint).
func (h *Host) Fixtures(m domain.PluginManifest) ([]byte, error) {
	return h.readInstalled(m, "conformance.json", 4<<20)
}

func newRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "preq_" + hex.EncodeToString(b)
}

// CallRaw sends one request envelope and returns the decoded response envelope. It verifies
// the artifact digest, enforces quotas through the runner, and checks the
// envelope (protocol, request id, contract). It does not retry.
func (h *Host) CallRaw(ctx context.Context, m domain.PluginManifest, req Request) (Response, ExecInfo, error) {
	var resp Response
	if h == nil || h.Runner == nil {
		return resp, ExecInfo{}, errf(CodeSandbox, "plugin execution is not configured (set SF_PLUGIN_DIR)")
	}
	if err := Capabilities(m); err != nil {
		return resp, ExecInfo{}, err
	}
	bin, err := h.LoadArtifact(m)
	if err != nil {
		return resp, ExecInfo{}, err
	}
	lim := EffectiveLimits(m)
	if req.Protocol == "" {
		req.Protocol = Protocol
	}
	if req.RequestID == "" {
		req.RequestID = newRequestID()
	}
	if req.Attempt == 0 {
		req.Attempt = 1
	}
	if req.DeadlineMs == 0 {
		req.DeadlineMs = lim.TimeoutMs
	}
	in, err := json.Marshal(req)
	if err != nil {
		return resp, ExecInfo{}, errf(CodeContract, "encode request: %v", err)
	}
	out, info, err := h.Runner.Exec(ctx, ExecSpec{Binary: bin, Stdin: in, Limits: lim})
	if h.Observe != nil {
		h.Observe(info)
	}
	if err != nil {
		return resp, info, err
	}
	if err := decodeStrict(bytes.TrimSpace(out), &resp); err != nil {
		return resp, info, errf(CodeContract, "response is not a valid %s envelope: %v", Protocol, err)
	}
	if resp.Protocol != Protocol || resp.RequestID != req.RequestID {
		return resp, info, errf(CodeContract, "response protocol or request_id does not match the request")
	}
	if (resp.Error == nil) == (len(resp.Output) == 0) {
		return resp, info, errf(CodeContract, "response must carry exactly one of output and error")
	}
	if resp.Error != nil {
		if !pluginErrorCodes[resp.Error.Code] {
			return resp, info, errf(CodeContract, "unknown plugin error code %q", resp.Error.Code)
		}
		return resp, info, nil
	}
	if resp.Contract != req.Contract {
		return resp, info, errf(CodeContract, "response contract %q does not match the request contract %q", resp.Contract, req.Contract)
	}
	return resp, info, nil
}

// Call runs the contract's operation with typed input and output. A RETRYABLE refusal is
// retried up to the manifest's retry budget (every contract operation is idempotent for its
// request); other refusals return *Error{Code: CodeRefused}.
func (h *Host) Call(ctx context.Context, m domain.PluginManifest, op string, input, output any) error {
	raw, err := json.Marshal(input)
	if err != nil {
		return errf(CodeContract, "encode input: %v", err)
	}
	lim := EffectiveLimits(m)
	rid := newRequestID()
	for attempt := 1; ; attempt++ {
		resp, _, err := h.CallRaw(ctx, m, Request{Contract: m.Contract, Op: op, RequestID: rid, Attempt: attempt, Input: raw})
		if err != nil {
			return err
		}
		if resp.Error != nil {
			if resp.Error.Code == "RETRYABLE" && attempt <= lim.MaxRetries && ctx.Err() == nil {
				continue
			}
			return &Error{Code: CodeRefused, PluginCode: resp.Error.Code, Message: "plugin refused the request"}
		}
		if err := decodeStrict(resp.Output, output); err != nil {
			return errf(CodeContract, "output does not match %s: %v", m.Contract, err)
		}
		return nil
	}
}

// Transform runs sf.transform/v1 and validates the typed output.
func (h *Host) Transform(ctx context.Context, m domain.PluginManifest, in TransformInput) (TransformOutput, error) {
	var out TransformOutput
	if m.Kind != KindTransform {
		return out, errf(CodePolicy, "%s is not a transform plugin", ID(m))
	}
	if err := h.Call(ctx, m, OpTransform, in, &out); err != nil {
		return out, err
	}
	if err := ValidateTransformOutput(in, out); err != nil {
		return out, errf(CodeContract, "%v", err)
	}
	return out, nil
}

// ApplyLabAction runs sf.lab-action/v1 and validates the typed output.
func (h *Host) ApplyLabAction(ctx context.Context, m domain.PluginManifest, in LabActionInput) (LabActionOutput, error) {
	var out LabActionOutput
	if m.Kind != KindLabAdapter {
		return out, errf(CodePolicy, "%s is not a lab-adapter plugin", ID(m))
	}
	if err := h.Call(ctx, m, OpApply, in, &out); err != nil {
		return out, err
	}
	if err := ValidateLabActionOutput(in, out); err != nil {
		return out, errf(CodeContract, "%v", err)
	}
	return out, nil
}

// AsError returns the *Error inside err, if any.
func AsError(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}
