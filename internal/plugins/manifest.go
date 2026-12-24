package plugins

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// Error is a typed plugin-host error; the service maps Code to its stable error codes.
type Error struct {
	Code string
	// PluginCode is the plugin's own refusal code (Code == CodeRefused).
	PluginCode string
	Message    string
}

func (e *Error) Error() string {
	if e.PluginCode != "" {
		return e.Code + "(" + e.PluginCode + "): " + e.Message
	}
	return e.Code + ": " + e.Message
}

const (
	CodeInvalidManifest = "INVALID_MANIFEST"
	CodeNotGrantable    = "NOT_GRANTABLE"
	CodeArtifact        = "ARTIFACT_INVALID"
	CodeDigest          = "DIGEST_MISMATCH"
	CodeSandbox         = "SANDBOX_UNAVAILABLE"
	CodePolicy          = "POLICY_DENIED"
	CodeTimeout         = "TIMEOUT"
	CodeQuota           = "QUOTA_EXCEEDED"
	CodeCancelled       = "CANCELLED"
	CodeFailed          = "PLUGIN_FAILED"
	CodeContract        = "CONTRACT_VIOLATION"
	CodeRefused         = "PLUGIN_REFUSED"
)

func errf(code, format string, a ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, a...)}
}

// Limits are the effective per-run quotas.
type Limits struct {
	TimeoutMs   int
	CPUMs       int
	MemoryMB    int
	OutputBytes int64
	MaxRetries  int
}

// DefaultLimits apply when a manifest leaves a quota unset; MaxLimits cap what a manifest
// may request.
var (
	DefaultLimits = Limits{TimeoutMs: 30_000, CPUMs: 10_000, MemoryMB: 256, OutputBytes: 8 << 20, MaxRetries: 1}
	MaxLimits     = Limits{TimeoutMs: 600_000, CPUMs: 300_000, MemoryMB: 4096, OutputBytes: 256 << 20, MaxRetries: 3}
)

// EffectiveLimits resolves a manifest's quotas against the defaults and maxima.
func EffectiveLimits(m domain.PluginManifest) Limits {
	l := DefaultLimits
	if m.TimeoutMs > 0 {
		l.TimeoutMs = min(m.TimeoutMs, MaxLimits.TimeoutMs)
	}
	if m.Limits.CPUMs > 0 {
		l.CPUMs = min(m.Limits.CPUMs, MaxLimits.CPUMs)
	}
	if m.Limits.MemoryMB > 0 {
		l.MemoryMB = min(m.Limits.MemoryMB, MaxLimits.MemoryMB)
	}
	if m.Limits.OutputBytes > 0 {
		l.OutputBytes = min(m.Limits.OutputBytes, MaxLimits.OutputBytes)
	}
	if m.Limits.MaxRetries > 0 {
		l.MaxRetries = min(m.Limits.MaxRetries, MaxLimits.MaxRetries)
	}
	return l
}

var (
	nameRe       = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)
	semverRe     = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]{1,32})?$`)
	digestRe     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	entityTypeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	actionRe     = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,80}@[0-9]{1,4}$`)
)

// ID is the immutable registry key of a manifest.
func ID(m domain.PluginManifest) string { return m.Name + "@" + m.Version }

// ValidateManifest is the static compatibility preflight run at registration: the manifest is
// well formed, speaks a protocol and contract this host supports for its kind, pins a sha256
// digest, carries a valid SPDX licence expression, requests only grantable capabilities and
// quotas within the host maxima, and names a safe relative entrypoint.
func ValidateManifest(m domain.PluginManifest) error {
	switch {
	case !nameRe.MatchString(m.Name):
		return errf(CodeInvalidManifest, "invalid plugin name (want %s)", nameRe)
	case !semverRe.MatchString(m.Version):
		return errf(CodeInvalidManifest, "version must be semantic (MAJOR.MINOR.PATCH)")
	case !digestRe.MatchString(m.Digest):
		return errf(CodeInvalidManifest, "digest must be a pinned sha256:<64 hex>")
	case m.Protocol != Protocol:
		return errf(CodeInvalidManifest, "protocol must be %q (this host speaks only %s)", Protocol, Protocol)
	}
	if m.Kind == "connector" {
		return errf(CodeNotGrantable, "connector plugins are not executable by this host: source adapters are built in (see docs/guides/adapters.md)")
	}
	want, ok := ContractFor[m.Kind]
	if !ok {
		return errf(CodeInvalidManifest, "kind must be transform or lab-adapter")
	}
	if m.Contract != want {
		return errf(CodeInvalidManifest, "kind %s requires contract %q", m.Kind, want)
	}
	if err := ValidateSPDX(m.License); err != nil {
		return errf(CodeInvalidManifest, "license: %v", err)
	}
	if err := validEntrypoint(m.Entrypoint); err != nil {
		return err
	}
	switch m.Kind {
	case KindTransform:
		if len(m.EntityTypes) == 0 || len(m.Actions) > 0 {
			return errf(CodeInvalidManifest, "a transform plugin declares entity_types and no actions")
		}
		for _, et := range m.EntityTypes {
			if !entityTypeRe.MatchString(et) {
				return errf(CodeInvalidManifest, "invalid entity type %q", et)
			}
		}
	case KindLabAdapter:
		if len(m.Actions) == 0 || len(m.EntityTypes) > 0 {
			return errf(CodeInvalidManifest, "a lab-adapter plugin declares actions and no entity_types")
		}
		for _, a := range m.Actions {
			if !actionRe.MatchString(a) {
				return errf(CodeInvalidManifest, "invalid action %q (want name@version)", a)
			}
			if strings.Contains(a, "direct") {
				return errf(CodeNotGrantable, "action %q: direct state mutation is not an approvable lab action", a)
			}
			if strings.Contains(a, "manual") {
				return errf(CodeNotGrantable, "action %q: a manual correction is a proposal for a reviewer, never an executable lab action", a)
			}
		}
	}
	for _, p := range m.Projects {
		if p == "" || strings.ContainsAny(p, "/\\: ") {
			return errf(CodeInvalidManifest, "invalid project id %q", p)
		}
	}
	if m.TimeoutMs < 0 || m.TimeoutMs > MaxLimits.TimeoutMs || m.Limits.CPUMs < 0 || m.Limits.CPUMs > MaxLimits.CPUMs ||
		m.Limits.MemoryMB < 0 || m.Limits.MemoryMB > MaxLimits.MemoryMB || m.Limits.OutputBytes < 0 || m.Limits.OutputBytes > MaxLimits.OutputBytes ||
		m.Limits.MaxRetries < 0 || m.Limits.MaxRetries > MaxLimits.MaxRetries {
		return errf(CodeInvalidManifest, "limits exceed the host maxima (timeout %d ms, cpu %d ms, memory %d MB, output %d bytes, retries %d)",
			MaxLimits.TimeoutMs, MaxLimits.CPUMs, MaxLimits.MemoryMB, MaxLimits.OutputBytes, MaxLimits.MaxRetries)
	}
	return Capabilities(m)
}

// Capabilities checks the declared capabilities. The WebAssembly sandbox grants none: a
// plugin gets no filesystem, network, environment, secrets or host calls, only its request on
// stdin and its response on stdout. Any declared capability is therefore not grantable, so a
// manifest cannot be approved under the belief that it may reach something.
func Capabilities(m domain.PluginManifest) error {
	for _, c := range m.Capabilities {
		return errf(CodeNotGrantable, "capability %q is not grantable: plugins run in a WebAssembly sandbox without filesystem, network or environment access", c)
	}
	return nil
}

func validEntrypoint(e string) error {
	if e == "" || len(e) > 200 || strings.HasPrefix(e, "/") || strings.Contains(e, "\\") || strings.Contains(e, ":") {
		return errf(CodeInvalidManifest, "entrypoint must be a relative path inside the plugin directory")
	}
	c := path.Clean(e)
	if c != e || c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return errf(CodeInvalidManifest, "entrypoint must be a clean relative path without ..")
	}
	return nil
}
