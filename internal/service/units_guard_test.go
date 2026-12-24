package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/backupstore"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/plugins"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

// §17.1: every error class maps to its documented API code, HTTP status and CLI exit code.
func TestGuardAsErrorAndExitCodes(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		code   string
		status int
		exit   int
	}{
		{"engine invalid", &engine.Error{Code: "INVALID_INPUT", Message: "bad"}, CodeInvalidInput, 400, 2},
		{"engine policy", &engine.Error{Code: "POLICY_DENIED", Message: "no"}, CodePolicyDenied, 403, 2},
		{"engine unsupported", &engine.Error{Code: "UNSUPPORTED", Message: "x"}, CodeUnsupported, 400, 4},
		{"engine other", &engine.Error{Code: "PANIC", Message: "boom"}, CodeInternal, 500, 5},
		{"store not found", storage.ErrNotFound, CodeNotFound, 404, 2},
		{"cas not found", cas.ErrNotFound, CodeInconclusive, 409, 4},
		{"store conflict", storage.ErrConflict, CodeConflict, 409, 2},
		{"unauthenticated", auth.ErrUnauthenticated, CodeUnauthenticated, 401, 2},
		{"forbidden", auth.ErrForbidden, CodePolicyDenied, 403, 2},
		{"cancelled", context.Canceled, CodeInconclusive, 499, 4},
		{"deadline", context.DeadlineExceeded, CodeResourceLimit, 504, 5},
		{"plain", errors.New("disk on fire"), CodeInternal, 500, 5},
		{"approval", &Error{Code: CodeApprovalRequired, Status: 403}, CodeApprovalRequired, 403, 2},
		{"unknown code", &Error{Code: "SOMETHING_NEW", Status: 418}, "SOMETHING_NEW", 418, 5},
	}
	for _, c := range cases {
		e := AsError(c.err)
		if e.Code != c.code || e.Status != c.status {
			t.Errorf("%s: AsError = %s/%d, want %s/%d", c.name, e.Code, e.Status, c.code, c.status)
		}
		if got := ExitCode(c.err); got != c.exit {
			t.Errorf("%s: ExitCode = %d, want %d", c.name, got, c.exit)
		}
	}
	if AsError(nil) != nil || ExitCode(nil) != 0 {
		t.Fatal("nil error must map to nil and exit 0")
	}
}

// SF-FR-37: plugin host errors map to typed API errors; a plugin's own refusal code is kept.
func TestGuardPluginErrorMapping(t *testing.T) {
	cases := []struct {
		code, pluginCode string
		want             string
		status           int
	}{
		{plugins.CodeInvalidManifest, "", CodeInvalidInput, 400},
		{plugins.CodeArtifact, "", CodeInvalidInput, 400},
		{plugins.CodeNotGrantable, "", CodePolicyDenied, 403},
		{plugins.CodeDigest, "", CodePolicyDenied, 403},
		{plugins.CodePolicy, "", CodePolicyDenied, 403},
		{plugins.CodeSandbox, "", CodeUnsupported, 400},
		{plugins.CodeTimeout, "", CodeResourceLimit, 413},
		{plugins.CodeQuota, "", CodeResourceLimit, 413},
		{plugins.CodeCancelled, "", CodeInconclusive, 499},
		{plugins.CodeRefused, "POLICY_DENIED", CodePolicyDenied, 403},
		{plugins.CodeRefused, "CONFLICT", CodeConflict, 409},
		{plugins.CodeRefused, "UNSUPPORTED", CodeUnsupported, 400},
		{plugins.CodeRefused, "CONTRACT_MISMATCH", CodeUnsupported, 400},
		{plugins.CodeRefused, "BAD_RECORD", CodeInvalidInput, 400},
		{plugins.CodeFailed, "", CodeInconclusive, 409},
		{plugins.CodeContract, "", CodeInconclusive, 409},
	}
	for _, c := range cases {
		got := AsError(pluginError(&plugins.Error{Code: c.code, PluginCode: c.pluginCode, Message: "synthetic"}))
		if got.Code != c.want || got.Status != c.status {
			t.Errorf("%s/%s: %s/%d, want %s/%d", c.code, c.pluginCode, got.Code, got.Status, c.want, c.status)
		}
		if c.pluginCode != "" && !strings.Contains(got.Message, c.pluginCode) {
			t.Errorf("%s: message %q does not name the plugin code", c.pluginCode, got.Message)
		}
	}
	plain := errors.New("not a plugin error")
	if pluginError(plain) != plain {
		t.Fatal("a non-plugin error must pass through unchanged")
	}
}

// §8.2/adapters.md: static source spec checks name every offending field.
func TestGuardValidateSpecRejections(t *testing.T) {
	base := func() domain.SourceSpec {
		return domain.SourceSpec{SourceID: "erp", Adapter: "csv-v1", Location: "erp.csv", SchemaVersion: "v1",
			Keys:   map[string][]string{"order_line": {"order_no"}},
			Fields: map[string]domain.FieldDef{"order_no": {Type: "id"}, "tags": {Type: "list", Items: &domain.FieldDef{Type: "string"}}}}
	}
	cases := []struct {
		name  string
		mut   func(*domain.SourceSpec)
		field string
		frag  string
	}{
		{"empty key", func(s *domain.SourceSpec) { s.Keys["order_line"] = nil }, "keys.order_line", "key fields required"},
		{"undeclared key", func(s *domain.SourceSpec) { s.Keys["order_line"] = []string{"missing"} }, "keys.order_line", "not declared"},
		{"unknown type", func(s *domain.SourceSpec) { s.Fields["qty"] = domain.FieldDef{Type: "float128"} }, "fields.qty", "unknown type"},
		{"items on scalar", func(s *domain.SourceSpec) {
			s.Fields["qty"] = domain.FieldDef{Type: "integer", Items: &domain.FieldDef{Type: "integer"}}
		}, "fields.qty", "items applies"},
		{"collection without items", func(s *domain.SourceSpec) { s.Fields["tags"] = domain.FieldDef{Type: "set"} }, "fields.tags", "needs items"},
		{"collection key", func(s *domain.SourceSpec) { s.Keys["order_line"] = []string{"tags"} }, "keys.order_line", "must be scalar"},
		{"inline secret", func(s *domain.SourceSpec) { s.SecretRef = "hunter2" }, "secretRef", "never an inline secret"},
		{"foreign env secret", func(s *domain.SourceSpec) {
			s.Project = "prj_01jabcdefghjkmnpqrstvwxyz0"
			s.SecretRef = "env://SF_SECRET_OTHER__TOKEN"
		}, "secretRef", ""},
		{"credentials in location", func(s *domain.SourceSpec) { s.Location = "https://user:pw@example.test/data" }, "location", "credentials"},
		{"credential query", func(s *domain.SourceSpec) { s.Location = "https://example.test/data?api_key=x" }, "location", "api_key"},
		{"credential query sig", func(s *domain.SourceSpec) { s.Location = "https://example.test/data?x-sig=1" }, "location", "x-sig"},
		{"dst policy", func(s *domain.SourceSpec) { s.Time.DSTPolicy = "sometimes" }, "time.dstPolicy", "reject"},
		{"negative lateness", func(s *domain.SourceSpec) { s.Time.AllowedLateSeconds = -1 }, "time.allowedLateSeconds", ">= 0"},
		{"transform unpinned", func(s *domain.SourceSpec) {
			s.Transform = &domain.SourceTransform{Plugin: "mapper@1.0.0", Digest: "sha256:abc"}
		}, "transform", "pinned digest"},
		{"bad id and adapter", func(s *domain.SourceSpec) { s.SourceID, s.Adapter, s.SchemaVersion = "9bad", "ftp-v9", "" }, "sourceId", "must match"},
		{"no keys no fields", func(s *domain.SourceSpec) { s.Keys, s.Fields = nil, nil }, "keys", "at least one"},
	}
	if errs := ValidateSpec(base()); len(errs) != 0 {
		t.Fatalf("base spec must be valid: %v", errs)
	}
	for _, c := range cases {
		s := base()
		c.mut(&s)
		errs := ValidateSpec(s)
		msg, ok := errs[c.field]
		if !ok || !strings.Contains(msg, c.frag) {
			t.Errorf("%s: errs[%s] = %q (all %v), want it to contain %q", c.name, c.field, msg, errs, c.frag)
		}
	}
	if credentialQueryParam("https://%zz") != "" || credentialQueryParam("plain.csv") != "" {
		t.Fatal("unparseable or non-URL locations carry no credential parameter")
	}
}

// SF-FR-4: a stop requested while an internal step ran wins; paused/stopped sources keep their
// state unless the step resumes, validates or stops them.
func TestGuardNextSourceState(t *testing.T) {
	cases := []struct {
		from, to, want string
		ok             bool
	}{
		{domain.SrcStopping, domain.SrcFailed, domain.SrcFailed, true},
		{domain.SrcStopping, domain.SrcStreaming, domain.SrcStopped, true},
		{domain.SrcPaused, domain.SrcGapDetected, domain.SrcPaused, false},
		{domain.SrcStopped, domain.SrcQuarantined, domain.SrcStopped, false},
		{domain.SrcFailed, domain.SrcQuarantined, domain.SrcFailed, domain.CanTransitionSource(domain.SrcFailed, domain.SrcQuarantined)},
	}
	for _, c := range cases {
		got, ok := nextSourceState(c.from, c.to)
		if c.ok && (got != c.want || !ok) {
			t.Errorf("%s->%s = %s,%v want %s,true", c.from, c.to, got, ok, c.want)
		}
		if !c.ok && (got != c.from || ok) {
			t.Errorf("%s->%s = %s,%v want %s,false", c.from, c.to, got, ok, c.from)
		}
	}
}

// Ledger retention orders an entity's events the way the engine projects them.
func TestGuardRetentionOrdering(t *testing.T) {
	u := func(v uint64) *uint64 { return &v }
	cases := []struct {
		a, b retainedEvent
		want bool
	}{
		{retainedEvent{eff: "a"}, retainedEvent{eff: "b"}, true},
		{retainedEvent{eff: "a", partition: "p2"}, retainedEvent{eff: "a", partition: "p1"}, false},
		{retainedEvent{eff: "a", partition: "p"}, retainedEvent{eff: "a", partition: "p", offset: u(1)}, true},
		{retainedEvent{eff: "a", partition: "p", offset: u(1)}, retainedEvent{eff: "a", partition: "p"}, false},
		{retainedEvent{eff: "a", partition: "p", offset: u(2)}, retainedEvent{eff: "a", partition: "p", offset: u(3)}, true},
		{retainedEvent{eff: "a", partition: "p", offset: u(3), eventID: "a"}, retainedEvent{eff: "a", partition: "p", offset: u(3), eventID: "b"}, true},
	}
	for i, c := range cases {
		if got := engineBefore(c.a, c.b); got != c.want {
			t.Errorf("case %d: engineBefore = %v, want %v", i, got, c.want)
		}
	}
	if byOffset(nil) || byOffset([]retainedEvent{{offset: u(1), partition: "a"}, {offset: u(2), partition: "b"}}) {
		t.Fatal("no events or several partitions are not offset ordered")
	}
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cut := old.Add(time.Hour)
	// Offset order: offsets 5,5(event b),7; the newest seq (3) is kept.
	evs := []retainedEvent{
		{seq: 1, observed: old, partition: "p", offset: u(5), eventID: "b"},
		{seq: 2, observed: old, partition: "p", offset: u(5), eventID: "a"},
		{seq: 3, observed: old, partition: "p", offset: u(7)},
	}
	if got := supersededPrefix(evs, cut); len(got) != 2 || got[0] != 2 || got[1] != 1 {
		t.Fatalf("offset prefix = %v, want [2 1]", got)
	}
	// Time order whose remainder would switch to offset order keeps one more event.
	tevs := []retainedEvent{
		{seq: 1, observed: old, eff: "2026-01-01T00:00:00Z"},
		{seq: 2, observed: old, eff: "2026-01-01T00:00:01Z", partition: "p", offset: u(1)},
		{seq: 3, observed: cut, eff: "2026-01-01T00:00:02Z", partition: "p", offset: u(2)},
		{seq: 4, observed: cut, eff: "2026-01-01T00:00:03Z", partition: "p", offset: u(3)},
	}
	if got := supersededPrefix(tevs, cut); len(got) != 0 {
		t.Fatalf("time-ordered prefix must not switch the order basis: %v", got)
	}
	if got := keptFrom([]retainedEvent{{seq: 1, eff: "not-a-time"}, {seq: 2, eff: "2026-01-02T00:00:00Z"}}, nil); got != "not-a-time" {
		t.Fatalf("unparseable time keeps the latest bound, got %q", got)
	}
	if got := keptFrom([]retainedEvent{{seq: 1, eff: "2026-01-02T00:00:00Z"}}, []int64{1}); got != "" {
		t.Fatalf("nothing kept, got %q", got)
	}
	if !laterTime("b", "a") || laterTime("", "") || !laterTime("2026-01-01T23:30:00Z", "2026-01-02T00:00:00+01:00") {
		t.Fatal("laterTime ordering")
	}
}

// §17.4: endpoint credentials and query strings never reach doctor output; the trace and
// metrics configuration is summarised.
func TestGuardRedactURLAndTelemetrySummary(t *testing.T) {
	if got := redactURL("https://user:secret@otel.example.test:4318/v1?token=x"); got != "https://otel.example.test:4318/v1" {
		t.Fatalf("redactURL = %q", got)
	}
	if got := redactURL("otel@host"); got != "otel@host" {
		t.Fatalf("no scheme: %q", got)
	}
	t.Setenv("SF_OTEL_EXPORTER", "OTLP")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("SF_METRICS_TOKEN", "")
	t.Setenv("SF_METRICS_TOKEN_FILE", "")
	if got := telemetrySummary(); !strings.Contains(got, "default localhost:4318") || !strings.Contains(got, "metrics token: none") {
		t.Fatalf("default endpoint: %q", got)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://u:p@collector.example.test/?k=v")
	t.Setenv("SF_METRICS_TOKEN", "synthetic")
	got := telemetrySummary()
	if !strings.Contains(got, "https://collector.example.test/") || strings.Contains(got, "u:p") || !strings.Contains(got, "metrics token: required") {
		t.Fatalf("summary: %q", got)
	}
}

// Audit keys: malformed public keys, mismatched pairs and bad signatures are reported.
func TestGuardAuditKeyChecks(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk := base64.StdEncoding.EncodeToString(pub)
	id, err := checkpointKeyID(pk)
	if err != nil || !strings.HasPrefix(id, "ed25519:") {
		t.Fatalf("key id %q %v", id, err)
	}
	if _, err := checkpointKeyID("!!"); err == nil {
		t.Fatal("non-base64 key accepted")
	}
	keys := map[string]ed25519.PublicKey{id: pub}
	a := storage.AuditAnchor{Seq: 3, Hash: "h", KeyID: id, PublicKey: pk}
	a.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, a.SigningPayload()))
	if ok, err := verifyAnchor(keys, a); !ok || err != nil {
		t.Fatalf("valid anchor: %v %v", ok, err)
	}
	bad := a
	bad.PublicKey = "short"
	if _, err := verifyAnchor(keys, bad); err == nil {
		t.Fatal("malformed anchor key accepted")
	}
	bad = a
	bad.KeyID = "ed25519:0000000000000000"
	if _, err := verifyAnchor(keys, bad); err == nil || !strings.Contains(err.Error(), "names key") {
		t.Fatalf("key id mismatch: %v", err)
	}
	bad = a
	bad.Signature = "%%%"
	if ok, err := verifyAnchor(keys, bad); !ok || err == nil {
		t.Fatalf("bad signature: %v %v", ok, err)
	}
	if ok, err := verifyAnchor(map[string]ed25519.PublicKey{}, a); ok || err != nil {
		t.Fatalf("untrusted key: %v %v", ok, err)
	}
	cp := storage.AuditCheckpoint{Seq: 2, Hash: "h", KeyID: id, Signature: "%%%"}
	if err := verifyCheckpoint(keys, cp); err == nil || !strings.Contains(err.Error(), "not base64") {
		t.Fatalf("checkpoint signature: %v", err)
	}

	s := newBareSvc(t)
	s.signingKey, s.publicKey, s.keyLoaded = "!!", pk, true
	if _, _, err := s.checkpointKey(context.Background()); err == nil || !strings.Contains(err.Error(), "signing key") {
		t.Fatalf("non-base64 signing key: %v", err)
	}
	s.signingKey = base64.StdEncoding.EncodeToString([]byte("short"))
	if _, _, err := s.checkpointKey(context.Background()); err == nil || !strings.Contains(err.Error(), "not an Ed25519") {
		t.Fatalf("short signing key: %v", err)
	}
	s.signingKey = base64.StdEncoding.EncodeToString(priv)
	if _, gotID, err := s.checkpointKey(context.Background()); err != nil || gotID != id {
		t.Fatalf("full private key: %q %v", gotID, err)
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	s.publicKey = base64.StdEncoding.EncodeToString(other)
	if _, _, err := s.checkpointKey(context.Background()); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched pair: %v", err)
	}
	s.publicKey = "bad"
	if _, _, err := s.checkpointKey(context.Background()); err == nil {
		t.Fatal("bad public key accepted")
	}
	if _, _, err := s.trustedAuditKeys(context.Background()); err == nil {
		t.Fatal("bad public key trusted")
	}
	s.publicKey = pk
	s.Cfg.TrustedAuditKeys = []string{"not-a-key"}
	if _, _, err := s.trustedAuditKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "trusted audit key") {
		t.Fatalf("bad trusted key: %v", err)
	}
	if err := s.VerifyAuditCheckpoint(context.Background(), cp); err == nil {
		t.Fatal("checkpoint verified with a broken trusted key list")
	}
	if err := s.VerifyAuditAnchor(context.Background(), a); err == nil {
		t.Fatal("anchor verified with a broken trusted key list")
	}
	s.Cfg.TrustedAuditKeys = nil
	if err := s.VerifyAuditAnchor(context.Background(), bad); err == nil {
		t.Fatal("anchor with a bad signature verified")
	}
}

// Scheduled backups: object names only accept CAS digests of known namespaces; a missing
// backup directory lists no backups and rotates nothing; a missing manifest is not found;
// copying a malformed or missing CAS object fails.
func TestGuardBackupFileHelpers(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, d := range []string{"md5:abc", "sha256:XYZ", "sha256:" + strings.Repeat("g", 64)} {
		if _, err := objectName("sanitized", d); err == nil {
			t.Errorf("digest %q accepted", d)
		}
	}
	good := "sha256:" + strings.Repeat("a", 64)
	if _, err := objectName("no-such-namespace", good); err == nil {
		t.Error("unknown CAS namespace accepted")
	}
	if n, err := objectName("sanitized", good); err != nil || n != "cas/sanitized/"+strings.Repeat("a", 64) {
		t.Errorf("object name %q, %v", n, err)
	}
	missingDir := backupstore.Dir{Root: filepath.Join(dir, "missing")}
	if got, err := ListScheduledBackups(missingDir.Root); err != nil || len(got) != 0 {
		t.Fatalf("listing a missing directory: %v %v", got, err)
	}
	if _, err := readManifest(ctx, backupstore.Dir{Root: dir}, "missing.cas"); !errors.Is(err, backupstore.ErrNotFound) {
		t.Fatalf("reading a missing manifest: %v", err)
	}
	s := newBareSvc(t)
	s.Cfg.BackupDir = ""
	if _, err := s.ScheduledBackup(ctx); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("disabled backups: %v", err)
	}
	if _, err := s.copyObject(ctx, backupstore.Dir{Root: dir}, "sanitized", "sha256:bad"); err == nil {
		t.Fatal("copy of a malformed digest must fail")
	}
	if _, err := s.copyObject(ctx, backupstore.Dir{Root: dir}, "sanitized", good); err == nil {
		t.Fatal("copy of a missing CAS object must fail")
	}
	if n, err := s.rotateBackups(ctx, missingDir); err != nil || n != 0 {
		t.Fatalf("rotation of a missing directory: %d %v", n, err)
	}
}

type guardLab struct {
	res    LabResult
	err    error
	health []LabHealth
}

func (l *guardLab) Profiles() []string { return []string{"guard-lab"} }
func (l *guardLab) Describe(context.Context, string) (LabProfileInfo, error) {
	return LabProfileInfo{}, nil
}
func (l *guardLab) Rehearse(context.Context, LabRequest) (LabResult, error) { return l.res, l.err }
func (l *guardLab) Experiment(context.Context, LabExperimentRequest) (LabExperimentResult, error) {
	return LabExperimentResult{}, nil
}

type guardHealthLab struct{ guardLab }

func (l *guardHealthLab) CheckHealth(context.Context) []LabHealth { return l.health }

// SF-FR-38: lab rehearsals are counted by outcome (environment=lab) and health checks are
// forwarded only to runners that support them.
func TestGuardInstrumentedLab(t *testing.T) {
	if InstrumentLab(nil, telemetry.NewMetrics()) != nil {
		t.Fatal("nil runner stays nil")
	}
	m := telemetry.NewMetrics()
	failing := InstrumentLab(&guardLab{err: errors.New("lab down")}, m)
	if _, err := failing.Rehearse(context.Background(), LabRequest{Profile: "guard-lab"}); err == nil {
		t.Fatal("rehearsal error not returned")
	}
	if v := telemetrytest.Value(t, m.Registry(), telemetry.MLabRehearsals, map[string]string{"outcome": "error"}); v != 1 {
		t.Fatalf("error rehearsals = %v", v)
	}
	if hc, ok := failing.(LabHealthChecker); !ok || hc.CheckHealth(context.Background()) != nil {
		t.Fatal("a runner without health checks reports none")
	}
	hl := &guardHealthLab{guardLab: guardLab{health: []LabHealth{{Profile: "guard-lab", OK: true}}}}
	if hs := InstrumentLab(hl, m).(LabHealthChecker).CheckHealth(context.Background()); len(hs) != 1 || !hs[0].OK {
		t.Fatalf("health not forwarded: %+v", hs)
	}
}

// Doctor reports the lab state: a runner without health checks, one with no profiles, and
// failing profiles.
func TestGuardDoctorLabStates(t *testing.T) {
	s := newBareSvc(t)
	var got []string
	add := func(name, level, detail string) { got = append(got, name+"|"+level+"|"+detail) }
	s.Lab = &guardLab{}
	s.doctorLab(context.Background(), add)
	s.Lab = &guardHealthLab{}
	s.doctorLab(context.Background(), add)
	s.Lab = &guardHealthLab{guardLab: guardLab{health: []LabHealth{{Profile: "guard-lab", OK: false, Detail: "refused"}}}}
	s.doctorLab(context.Background(), add)
	if len(got) != 3 || !strings.Contains(got[0], "cannot be contacted") || !strings.Contains(got[1], "no lab profiles") || !strings.Contains(got[2], "refused") {
		t.Fatalf("doctor lab checks: %q", got)
	}
	if !strings.HasPrefix(got[0], "lab|"+LevelWarn) || !strings.HasPrefix(got[1], "lab|"+LevelWarn) {
		t.Fatalf("levels: %q", got)
	}
}

// Doctor: the data directory and import root checks warn when nothing is configured and fail
// for an unreadable import root.
func TestGuardDoctorDirectoryChecks(t *testing.T) {
	s := newBareSvc(t)
	got := map[string]string{}
	add := func(name, level, detail string) { got[name] = level + "|" + detail }
	data := s.Cfg.DataDir
	s.Cfg.DataDir, s.Cfg.ImportRoot = "", ""
	s.doctorDisk(add)
	s.doctorPermissions(add)
	s.doctorImportRoot(add)
	for _, n := range []string{"disk", "permissions", "import-root"} {
		if !strings.HasPrefix(got[n], LevelWarn+"|") {
			t.Errorf("%s with nothing configured: %q", n, got[n])
		}
	}
	s.Cfg.ImportRoot = filepath.Join(data, "missing-imports")
	s.doctorImportRoot(add)
	if !strings.HasPrefix(got["import-root"], LevelFail+"|") || !strings.Contains(got["import-root"], "not readable") {
		t.Fatalf("missing import root: %q", got["import-root"])
	}
	f := filepath.Join(data, "a-file")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Cfg.ImportRoot = f
	s.doctorImportRoot(add)
	if !strings.HasPrefix(got["import-root"], LevelFail+"|") || !strings.Contains(got["import-root"], "cannot be listed") {
		t.Fatalf("file as import root: %q", got["import-root"])
	}
	s.Cfg.DataDir = filepath.Join(data, "missing-data")
	s.doctorDisk(add)
	if strings.HasPrefix(got["disk"], LevelOK+"|") {
		t.Fatalf("disk of a missing directory: %q", got["disk"])
	}
}

// Small mapping helpers: protected paths need a data dir, token kinds default to "token",
// quarantine gaps without per-type counts cover the whole batch, transform fields use the raw
// source name.
func TestGuardSmallHelpers(t *testing.T) {
	if ProtectedDataPaths("") != nil {
		t.Fatal("no data dir, no protected paths")
	}
	if kindName("") != "token" || kindName("session") != "session" {
		t.Fatal("kindName")
	}
	src := domain.Source{ID: "src_x", Spec: domain.SourceSpec{SourceID: "erp"}}
	gs := quarantineGaps(src, domain.IngestBatch{ID: "bat_x", Quarantined: 3}, time.Now())
	if len(gs) != 1 || gs[0].Partition != "quarantine" || gs[0].Source != "erp" {
		t.Fatalf("quarantine gaps: %+v", gs)
	}
	spec := domain.SourceSpec{Fields: map[string]domain.FieldDef{"qty": {Type: "integer", Source: "QTY"}, "sku": {Type: "string"}}}
	if engineFieldName(spec, "qty") != "QTY" || engineFieldName(spec, "sku") != "sku" || engineFieldName(spec, "nope") != "nope" {
		t.Fatal("engineFieldName")
	}
	s := newBareSvc(t)
	if _, err := s.Jobs.Submit(context.Background(), "prj_x", "guard-no-such-kind", nil, ""); guardCode(err) != CodeUnsupported {
		t.Fatalf("unknown job kind: %v", err)
	}
	s.Jobs.Register("guard-kind", func(context.Context, *domain.Job) (any, error) { return nil, nil })
	if _, err := s.Jobs.Submit(context.Background(), "prj_x", "guard-kind", func() {}, ""); guardCode(err) != CodeInvalidInput {
		t.Fatalf("unencodable input: %v", err)
	}
}

func guardCode(err error) string {
	if err == nil {
		return ""
	}
	return AsError(err).Code
}
