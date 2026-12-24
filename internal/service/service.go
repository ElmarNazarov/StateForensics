// Package service is the application layer shared by the REST API, CLI (local backend),
// MCP server and workers. Every method authorizes the principal against the project first
// (SF-FR-01), audits effectful actions, and delegates deterministic work to the engine.
package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/backupstore"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/plugins"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// Stable error codes (§17.1).
const (
	CodeInvalidInput     = "INVALID_INPUT"
	CodePolicyDenied     = "POLICY_DENIED"
	CodeApprovalRequired = "APPROVAL_REQUIRED"
	CodeConflict         = "CONFLICT"
	CodeResourceLimit    = "RESOURCE_LIMIT"
	CodeUnsupported      = "UNSUPPORTED"
	CodeInconclusive     = "INCONCLUSIVE"
	CodeInternal         = "INTERNAL_ERROR"
	CodeNotFound         = "NOT_FOUND"
	CodeUnauthenticated  = "UNAUTHENTICATED"
)

// Error is a typed service error rendered as problem+json by the API and mapped to exit
// codes by the CLI. Message is human text only; Code is the contract.
type Error struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
	Status  int               `json:"-"`
	// RequestID and CorrelationRef (trace id) come from a server's problem+json, so a client
	// can quote both when reporting an error (§17.1, SF-FR-34).
	RequestID      string `json:"request_id,omitempty"`
	CorrelationRef string `json:"correlation_ref,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func errf(code string, status int, format string, a ...any) *Error {
	return &Error{Code: code, Status: status, Message: fmt.Sprintf(format, a...)}
}

func Invalid(format string, a ...any) *Error { return errf(CodeInvalidInput, 400, format, a...) }
func Denied(format string, a ...any) *Error  { return errf(CodePolicyDenied, 403, format, a...) }
func NotFound() *Error                       { return errf(CodeNotFound, 404, "not found") }
func Conflict(format string, a ...any) *Error {
	return errf(CodeConflict, 409, format, a...)
}

// AsError normalizes any error into a typed *Error.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	var ee *engine.Error
	if errors.As(err, &ee) {
		switch ee.Code {
		case "INVALID_INPUT":
			return errf(CodeInvalidInput, 400, "%s", ee.Message)
		case "POLICY_DENIED":
			return errf(CodePolicyDenied, 403, "%s", ee.Message)
		case "UNSUPPORTED":
			return errf(CodeUnsupported, 400, "%s", ee.Message)
		}
		return errf(CodeInternal, 500, "engine: %s", ee.Message)
	}
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return NotFound()
	case errors.Is(err, cas.ErrNotFound):
		// CAS objects expire with their retention class while metadata remains.
		return errf(CodeInconclusive, 409, "evidence artifact expired or missing (retention); re-create it")
	case errors.Is(err, storage.ErrConflict):
		return Conflict("conflicting state")
	case errors.Is(err, auth.ErrUnauthenticated):
		return errf(CodeUnauthenticated, 401, "authentication required")
	case errors.Is(err, auth.ErrForbidden):
		return errf(CodePolicyDenied, 403, "permission denied for this action")
	case errors.Is(err, context.Canceled):
		return errf(CodeInconclusive, 499, "cancelled")
	case errors.Is(err, context.DeadlineExceeded):
		return errf(CodeResourceLimit, 504, "time budget exceeded")
	}
	return errf(CodeInternal, 500, "%s", err.Error())
}

// ExitCode maps an error to the documented CLI exit codes (§17.1).
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	switch AsError(err).Code {
	case CodeInvalidInput, CodePolicyDenied, CodeApprovalRequired, CodeConflict, CodeNotFound, CodeUnauthenticated:
		return 2
	case CodeInconclusive, CodeUnsupported:
		return 4
	case CodeResourceLimit, CodeInternal:
		return 5
	}
	return 5
}

// AIProvider proposes typed hypotheses for a finding. Output is untrusted: the engine grounds
// every proposal against the evidence graph and rejects anything unsupported.
type AIProvider interface {
	Name() string
	Propose(ctx context.Context, req AIRequest) ([]json.RawMessage, error)
}

// AIRejectionReporter is implemented by AI clients whose own layer rejects proposals before
// the engine grounds them (schema, limits, unknown references). Investigate keeps those
// rejections with the investigation for audit.
type AIRejectionReporter interface {
	ProposeWithRejections(ctx context.Context, req AIRequest) (hyps, rejected []json.RawMessage, err error)
}

type AIRequest struct {
	Finding  json.RawMessage `json:"finding"`
	Graph    json.RawMessage `json:"graph"`
	Redacted bool            `json:"redacted"`
	// Provider is the project's selected provider (local|openai|anthropic). Implementations
	// must use exactly this provider or refuse; they never fall back to a global default.
	Provider string `json:"provider"`
}

// AIProviderSupport is implemented by AI providers that know which provider names the
// operator configured; SetAI refuses a project selection the runtime cannot honour.
type AIProviderSupport interface {
	Supports(provider string) bool
}

// LabRunner executes typed recovery actions and cause-injection experiments against an
// isolated lab profile.
type LabRunner interface {
	Profiles() []string
	Describe(ctx context.Context, profile string) (LabProfileInfo, error)
	Rehearse(ctx context.Context, req LabRequest) (LabResult, error)
	Experiment(ctx context.Context, req LabExperimentRequest) (LabExperimentResult, error)
}

type Config struct {
	DataDir     string
	ImportRoot  string
	AllowHosts  []string
	EngineBin   string
	SigningKey  string // ed25519 seed (base64) for bundles; generated in DataDir if empty
	MaxEvents   int
	MaxBytes    int64
	ApprovalTTL time.Duration
	BundleTTL   time.Duration
	LabProfile  string
	// LabTimeout bounds one lab trial or experiment (wall clock, default 30 min, §8.5);
	// MaxLabs bounds concurrent lab trials (default 2).
	LabTimeout time.Duration
	MaxLabs    int
	// AllowSelfApproval permits an author to approve their own rules/plans (local personal
	// mode only; always audited). Team profiles keep four-eyes review. It is the deployment's
	// upper bound: a project policy can forbid self-approval but never enable it beyond this.
	AllowSelfApproval bool
	// TokenDefaultTTL is the lifetime of an API token issued without one (default 7 days);
	// TokenMaxTTL is the longest lifetime that may be requested (default 90 days).
	TokenDefaultTTL time.Duration
	TokenMaxTTL     time.Duration
	// MaxReplayBytes caps an uploaded bundle for replay (default and maximum 128 MiB).
	MaxReplayBytes int64
	// SessionTTL is the longest browser session (default 8 hours); a session never outlives
	// the credential it was opened with.
	SessionTTL time.Duration
	// Vault resolves vault:// secret references (HashiCorp Vault KV v2); nil = not configured.
	Vault *sources.VaultKV
	// ScheduleKey is the base64 32-byte HMAC key that signs approved schedules
	// (SF_SCHEDULE_SIGNING_KEY, shared by every API and worker replica); generated under
	// DataDir/keys when empty.
	ScheduleKey string
	// AuditDays is the audit retention for deployment-wide events and events of deleted
	// projects (SF_AUDIT_DAYS; default 90).
	AuditDays int
	// BackupDir receives scheduled backups (SF_BACKUP_DIR); empty disables them.
	BackupDir string
	// BackupTarget receives scheduled backups instead of BackupDir when set (an S3-compatible
	// bucket: SF_BACKUP_S3_BUCKET).
	BackupTarget backupstore.Target
	// BackupKeep is how many scheduled backups are kept (SF_BACKUP_KEEP; default 7).
	BackupKeep int
	// BackupInterval is the scheduled backup period (SF_BACKUP_INTERVAL; default 10m), which
	// bounds the recovery point of a restore from the backups alone.
	BackupInterval time.Duration
	// TrustedAuditKeys are previous deployment public keys (base64 Ed25519) whose audit
	// anchors and retention checkpoints still verify after a key rotation
	// (SF_AUDIT_TRUSTED_KEYS, comma-separated).
	TrustedAuditKeys []string
	// AuditAnchorInterval is how often workers sign the audit chain head
	// (SF_AUDIT_ANCHOR_INTERVAL; default 15m).
	AuditAnchorInterval time.Duration
	// IngestQuotas are the deployment's per-project ingest quotas (defaults and maximums;
	// 0 = unlimited): SF_QUOTA_QUARANTINE_RECORDS, SF_QUOTA_STORAGE_BYTES,
	// SF_QUOTA_INGEST_BYTES and SF_QUOTA_INGEST_PERIOD (see quotas.go).
	IngestQuotas IngestQuotas
	// IngestPageRecords is the number of records requested per source page (default 5000);
	// quota backpressure stops a read at a page boundary.
	IngestPageRecords int
}

type Service struct {
	Store  storage.Store
	CAS    cas.Store
	Engine *engine.Client
	Authz  auth.Authorizer
	Env    sources.Env
	Cfg    Config
	AI     AIProvider
	Lab    LabRunner
	// Nonces overrides the webhook replay store; nil uses the metadata store.
	Nonces sources.NonceStore
	Now    func() time.Time
	Jobs   *Jobs
	// Metrics are the process's catalogued Prometheus metrics (§11): sanitized labels only.
	Metrics *telemetry.Metrics
	// Plugins runs approved plugins in the WebAssembly sandbox; nil disables plugin
	// execution (registration still works, runs are refused with UNSUPPORTED).
	Plugins *plugins.Host

	keyMu      sync.Mutex
	keyLoaded  bool
	signingKey string
	publicKey  string

	labSlots chan struct{}
	// replaySlots bounds concurrent uploaded-bundle replays (each runs the engine inline).
	replaySlots chan struct{}

	schedKeyMu sync.Mutex
	schedKey   []byte
	alertMu    sync.Mutex
	alertTally map[string]*alertTally
	// beforeScheduleClaim is a test hook run between listing a due schedule and claiming it.
	beforeScheduleClaim func(domain.Schedule)
}

func New(st storage.Store, c cas.Store, eng *engine.Client, cfg Config) *Service {
	if cfg.MaxEvents == 0 {
		cfg.MaxEvents = 5_000_000
	}
	if cfg.ApprovalTTL == 0 {
		cfg.ApprovalTTL = 24 * time.Hour
	}
	if cfg.BundleTTL == 0 {
		cfg.BundleTTL = 30 * 24 * time.Hour
	}
	if cfg.LabProfile == "" {
		cfg.LabProfile = "compose-demo@1"
	}
	if cfg.LabTimeout <= 0 || cfg.LabTimeout > 30*time.Minute {
		cfg.LabTimeout = 30 * time.Minute
	}
	if cfg.MaxReplayBytes <= 0 || cfg.MaxReplayBytes > MaxReplayUpload {
		cfg.MaxReplayBytes = MaxReplayUpload
	}
	if cfg.MaxLabs <= 0 || cfg.MaxLabs > 2 {
		cfg.MaxLabs = 2
	}
	if cfg.TokenDefaultTTL <= 0 {
		cfg.TokenDefaultTTL = 7 * 24 * time.Hour
	}
	if cfg.TokenMaxTTL <= 0 {
		cfg.TokenMaxTTL = 90 * 24 * time.Hour
	}
	cfg.TokenDefaultTTL = min(cfg.TokenDefaultTTL, cfg.TokenMaxTTL)
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 8 * time.Hour
	}
	if cfg.IngestQuotas.IngestPeriod <= 0 {
		cfg.IngestQuotas.IngestPeriod = DefaultIngestPeriod
	}
	if cfg.IngestPageRecords <= 0 {
		cfg.IngestPageRecords = 5000
	}
	s := &Service{Store: st, CAS: c, Engine: eng, Cfg: cfg, Now: func() time.Time { return time.Now().UTC() }, Metrics: telemetry.NewMetrics(), labSlots: make(chan struct{}, cfg.MaxLabs),
		replaySlots: make(chan struct{}, MaxConcurrentReplays)}
	s.Authz = auth.Authorizer{Store: st, Now: func() time.Time { return s.Now() }}
	s.Env = sources.Env{ImportRoot: cfg.ImportRoot, Protected: ProtectedDataPaths(cfg.DataDir), AllowHosts: cfg.AllowHosts, Now: func() time.Time { return s.Now() },
		Secrets: sources.EnvSecrets{FileRoot: filepath.Join(cfg.DataDir, "secrets"), Vault: cfg.Vault}}
	s.Jobs = NewJobs(s)
	return s
}

// ReservedDataEntries are the DataDir entries that hold platform secrets and state (cli.json
// holds the local CLI admin token; meta/ holds the FileStore LOCK). File
// sources may never read them, and the import root may not be (inside) one of them.
var ReservedDataEntries = []string{"bootstrap-admin.token", "cli.json", "keys", "secrets", "cas", "meta", "tmp"}

// ProtectedDataPaths returns the absolute reserved paths under dataDir.
func ProtectedDataPaths(dataDir string) []string {
	if dataDir == "" {
		return nil
	}
	out := make([]string, 0, len(ReservedDataEntries))
	for _, e := range ReservedDataEntries {
		if p, err := filepath.Abs(filepath.Join(dataDir, e)); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// sourceEnv is the connector environment for one project: file:// secrets resolve only under
// DataDir/secrets/<project>/ and env:// only to SF_SECRET_<PROJECT>__* variables, never
// another project's secrets.
func (s *Service) sourceEnv(project string) sources.Env {
	e := s.Env
	if es, ok := e.Secrets.(sources.EnvSecrets); ok {
		es.Project, es.Scoped = project, true
		if project == "" || strings.ContainsAny(project, `/\:.`) || es.FileRoot == "" {
			es.FileRoot = ""
		} else {
			es.FileRoot = filepath.Join(es.FileRoot, project)
		}
		e.Secrets = es
	}
	return e
}

// nonceStore returns the webhook replay store for a project: the configured override, or the
// shared metadata store (works across API replicas and restarts).
func (s *Service) nonceStore(project string) sources.NonceStore {
	if s.Nonces != nil {
		return s.Nonces
	}
	return storeNonces{st: s.Store, project: project}
}

// authorize checks the principal for an action on a project.
func (s *Service) authorize(ctx context.Context, project string, a auth.Action) (*auth.Principal, error) {
	p := auth.From(ctx)
	if err := s.Authz.Authorize(ctx, p, project, a); err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Service) audit(ctx context.Context, project, action, object string, detail any) {
	p := auth.From(ctx)
	actor := "system"
	if p != nil {
		actor = p.Subject
	}
	var raw json.RawMessage
	if detail != nil {
		raw, _ = json.Marshal(detail)
	}
	_, _ = s.Store.AppendAudit(ctx, domain.AuditEvent{ProjectID: project, Actor: actor, Action: action, Object: object, Detail: raw, RequestID: RequestID(ctx), Time: s.Now()})
}

// WithRequestID stores the request id (shared with the log handler, which adds it to every
// record logged with the context).
func WithRequestID(ctx context.Context, id string) context.Context {
	return telemetry.WithRequestID(ctx, id)
}

func RequestID(ctx context.Context) string { return telemetry.RequestID(ctx) }

func hashJSON(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

func subject(ctx context.Context) string {
	if p := auth.From(ctx); p != nil {
		return p.Subject
	}
	return "system"
}

// ---------------------------------------------------------------- projects

type CreateProject struct {
	Name      string            `json:"name"`
	Retention *domain.Retention `json:"retention,omitempty"`
}

func (s *Service) CreateProject(ctx context.Context, in CreateProject) (domain.Project, error) {
	p := auth.From(ctx)
	if p == nil {
		return domain.Project{}, auth.ErrUnauthenticated
	}
	if p.Kind == "service" {
		return domain.Project{}, Denied("service principals cannot create projects")
	}
	if len(p.Projects) > 0 || len(p.Sources) > 0 {
		return domain.Project{}, Denied("a project- or source-restricted token cannot create projects")
	}
	if len(p.Scopes) > 0 && !slices.Contains(p.Scopes, "write") && !slices.Contains(p.Scopes, "admin") {
		return domain.Project{}, Denied("creating a project needs the write scope")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 120 {
		return domain.Project{}, Invalid("name must be 1..120 characters")
	}
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return domain.Project{}, err
	}
	pr := domain.Project{ID: domain.NewID("prj"), Name: name, CreatedAt: s.Now(), CreatedBy: p.Subject, Retention: domain.DefaultRetention(), Salt: hex.EncodeToString(salt), AIProvider: "off"}
	if in.Retention != nil {
		r, err := s.checkRetention(p.Subject, *in.Retention)
		if err != nil {
			return domain.Project{}, err
		}
		pr.Retention = r
	}
	if err := s.Store.Create(ctx, storage.KProject, pr.ID, pr.ID, pr); err != nil {
		return domain.Project{}, err
	}
	if err := auth.PutMembership(ctx, s.Store, domain.Membership{ProjectID: pr.ID, Subject: p.Subject, Role: domain.RoleOwner, CreatedAt: s.Now(), GrantedBy: p.Subject}); err != nil {
		return domain.Project{}, err
	}
	_ = s.indexMember(ctx, p.Subject, pr.ID, true)
	s.audit(ctx, pr.ID, "project.create", pr.ID, map[string]string{"name": name})
	if in.Retention != nil {
		s.audit(ctx, pr.ID, "retention.set", pr.ID, map[string]any{"sanitized_days": pr.Retention.SanitizedDays, "raw_days": pr.Retention.RawDays, "audit_days": pr.Retention.AuditDays})
	}
	if pr.Retention.LegalHold {
		s.audit(ctx, pr.ID, "retention.legal_hold", pr.ID, map[string]any{"hold": true, "reason": pr.Retention.LegalHoldReason, "by": pr.Retention.LegalHoldBy})
	}
	pr.Salt = ""
	return pr, nil
}

// ValidateRetention checks retention days against the bounds of §17.3 (domain.Min*/Max*):
// a value outside them is refused on create and on change, never clamped.
func ValidateRetention(r domain.Retention) map[string]string {
	errs := map[string]string{}
	check := func(field string, v, lo, hi int) {
		if v < lo || v > hi {
			errs[field] = fmt.Sprintf("%d..%d days", lo, hi)
		}
	}
	check("retention.sanitized_days", r.SanitizedDays, domain.MinSanitizedDays, domain.MaxSanitizedDays)
	check("retention.raw_days", r.RawDays, domain.MinRawDays, domain.MaxRawDays)
	check("retention.audit_days", r.AuditDays, domain.MinAuditDays, domain.MaxAuditDays)
	if r.LegalHold {
		if n := len(strings.TrimSpace(r.LegalHoldReason)); n < 10 || n > 500 {
			errs["retention.legal_hold_reason"] = "a legal hold needs a reason of 10..500 characters"
		}
	}
	return errs
}

// checkRetention fills omitted values with the defaults, validates, and records the authority of a legal hold:
// the hold is placed by the authenticated caller now, never by values the request carries.
func (s *Service) checkRetention(by string, r domain.Retention) (domain.Retention, error) {
	// An omitted (zero) value takes the default; zero never disables a purge.
	def := domain.DefaultRetention()
	if r.SanitizedDays == 0 {
		r.SanitizedDays = def.SanitizedDays
	}
	if r.RawDays == 0 {
		r.RawDays = def.RawDays
	}
	if r.AuditDays == 0 {
		r.AuditDays = def.AuditDays
	}
	if errs := ValidateRetention(r); len(errs) > 0 {
		return domain.Retention{}, &Error{Code: CodeInvalidInput, Status: 400, Message: "invalid retention", Fields: errs}
	}
	r.LegalHoldBy, r.LegalHoldAt = "", nil
	if r.LegalHold {
		now := s.Now()
		r.LegalHoldReason, r.LegalHoldBy, r.LegalHoldAt = strings.TrimSpace(r.LegalHoldReason), by, &now
	} else {
		r.LegalHoldReason = ""
	}
	return r, nil
}

func (s *Service) GetProject(ctx context.Context, id string) (domain.Project, error) {
	if _, err := s.authorize(ctx, id, auth.ProjectRead); err != nil {
		return domain.Project{}, err
	}
	var pr domain.Project
	if err := s.Store.Get(ctx, storage.KProject, id, id, &pr); err != nil {
		return pr, err
	}
	pr.Salt = ""
	return pr, nil
}

func (s *Service) projectSalt(ctx context.Context, id string) (string, error) {
	var pr domain.Project
	if err := s.Store.Get(ctx, storage.KProject, id, id, &pr); err != nil {
		return "", err
	}
	return pr.Salt, nil
}

// ListProjects returns projects the principal is a member of.
func (s *Service) ListProjects(ctx context.Context) ([]domain.Project, error) {
	p := auth.From(ctx)
	if p == nil {
		return nil, auth.ErrUnauthenticated
	}
	ids, err := s.memberProjects(ctx, p.Subject)
	if err != nil {
		return nil, err
	}
	out := []domain.Project{}
	for _, id := range ids {
		if pr, err := s.GetProject(ctx, id); err == nil {
			out = append(out, pr)
		}
	}
	return out, nil
}

// memberProjects uses a per-subject index kept in the global namespace.
func (s *Service) memberProjects(ctx context.Context, subj string) ([]string, error) {
	var idx struct {
		Projects []string `json:"projects"`
	}
	err := s.Store.Get(ctx, "subject_index", storage.GlobalProject, subj, &idx)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil
	}
	return idx.Projects, err
}

func (s *Service) indexMember(ctx context.Context, subj, project string, add bool) error {
	type idxT struct {
		ID       string   `json:"id"`
		Projects []string `json:"projects"`
	}
	var idx idxT
	err := s.Store.Update(ctx, "subject_index", storage.GlobalProject, subj, &idx, func() error {
		out := []string{}
		for _, p := range idx.Projects {
			if p != project {
				out = append(out, p)
			}
		}
		if add {
			out = append(out, project)
		}
		idx.Projects = out
		return nil
	})
	if errors.Is(err, storage.ErrNotFound) && add {
		return s.Store.Put(ctx, "subject_index", storage.GlobalProject, subj, idxT{ID: subj, Projects: []string{project}})
	}
	return err
}

// ownerGrantedRoles carry project administration or approval rights: who may administer and
// who may approve is the owner's decision (§3), so only an owner grants or takes them away.
var ownerGrantedRoles = []domain.Role{domain.RoleOwner, domain.RoleAdmin, domain.RoleReviewer}

func (s *Service) AddMember(ctx context.Context, project, subj string, role domain.Role) error {
	p, err := s.authorize(ctx, project, auth.ProjectAdmin)
	if err != nil {
		return err
	}
	if !domain.ValidRole(role) || subj == "" {
		return Invalid("invalid role or subject")
	}
	if strings.ContainsAny(subj, "/\\ \t\r\n") || len(subj) > 300 {
		return Invalid("subject must not contain slashes or whitespace (max 300 characters)")
	}
	callerOwner := s.Authz.Authorize(ctx, p, project, auth.ProjectPolicy) == nil
	if slices.Contains(ownerGrantedRoles, role) && !callerOwner {
		return Denied("only an owner can grant the %s role", role)
	}
	if subj == p.Subject && !callerOwner {
		return Denied("members cannot change their own role")
	}
	err = s.withMembershipLock(ctx, project, func() error {
		if cur, err := s.Authz.Role(ctx, &auth.Principal{Subject: subj}, project); err == nil && cur != domain.RoleOwner && slices.Contains(ownerGrantedRoles, cur) && !callerOwner {
			return Denied("only an owner can change the role of a project %s", cur)
		}
		if role != domain.RoleOwner {
			if err := s.guardOwner(ctx, project, subj); err != nil {
				return err
			}
		}
		return auth.PutMembership(ctx, s.Store, domain.Membership{ProjectID: project, Subject: subj, Role: role, CreatedAt: s.Now(), GrantedBy: p.Subject})
	})
	if err != nil {
		return err
	}
	_ = s.indexMember(ctx, subj, project, true)
	s.audit(ctx, project, "member.add", subj, map[string]string{"role": string(role)})
	return nil
}

// withMembershipLock runs fn (the last-owner check and the membership write) while holding
// the project's membership lease, so the check and the change are one atomic step across
// goroutines and API replicas. A change that cannot take the lock within a short wait is
// refused with a conflict for the caller to retry.
func (s *Service) withMembershipLock(ctx context.Context, project string, fn func() error) error {
	name, owner := "members:"+project, domain.NewID("mlk")
	deadline := time.Now().Add(2 * time.Second)
	for {
		ok, err := s.Store.AcquireLease(ctx, name, owner, 30*time.Second)
		if err != nil {
			return err
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			return Conflict("another membership change is in progress for this project; retry")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	defer func() { _ = s.Store.ReleaseLease(context.WithoutCancel(ctx), name, owner) }()
	return fn()
}

// guardOwner is checked before an existing member's owner role is taken away (demotion or
// removal): only an owner may do that, and never to the project's last owner.
func (s *Service) guardOwner(ctx context.Context, project, subj string) error {
	r, err := s.Authz.Role(ctx, &auth.Principal{Subject: subj}, project)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if r != domain.RoleOwner {
		return nil
	}
	if cr, _ := s.Authz.Role(ctx, auth.From(ctx), project); cr != domain.RoleOwner {
		return Denied("only an owner can demote or remove an owner")
	}
	var ms []domain.Membership
	if _, err := s.Store.List(ctx, storage.KMembership, project, storage.ListQuery{Limit: 10000}, &ms); err != nil {
		return err
	}
	for _, m := range ms {
		// A break-glass owner is temporary: it never counts as the owner that remains.
		if m.Role == domain.RoleOwner && m.Subject != subj && !m.BreakGlass && (m.ExpiresAt == nil || s.Now().Before(*m.ExpiresAt)) {
			return nil
		}
	}
	return Conflict("the project must keep at least one owner")
}

func (s *Service) RemoveMember(ctx context.Context, project, subj string) error {
	p, err := s.authorize(ctx, project, auth.ProjectAdmin)
	if err != nil {
		return err
	}
	callerOwner := s.Authz.Authorize(ctx, p, project, auth.ProjectPolicy) == nil
	err = s.withMembershipLock(ctx, project, func() error {
		if cur, err := s.Authz.Role(ctx, &auth.Principal{Subject: subj}, project); err == nil && cur != domain.RoleOwner && slices.Contains(ownerGrantedRoles, cur) && !callerOwner {
			return Denied("only an owner can remove a project %s", cur)
		}
		if err := s.guardOwner(ctx, project, subj); err != nil {
			return err
		}
		return auth.RemoveMember(ctx, s.Store, project, subj)
	})
	if err != nil {
		return err
	}
	_ = s.indexMember(ctx, subj, project, false)
	s.audit(ctx, project, "member.remove", subj, nil)
	return nil
}

func (s *Service) ListMembers(ctx context.Context, project string) ([]domain.Membership, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	ms := []domain.Membership{}
	err := listAll(ctx, s.Store, storage.KMembership, project, nil, &ms)
	return ms, err
}

// DeleteProject removes metadata, ledger, and CAS references (retention/revoke, §17.3). It is
// an owner decision (project.policy): project administrators cannot delete a project.
func (s *Service) DeleteProject(ctx context.Context, project string) error {
	if _, err := s.authorize(ctx, project, auth.ProjectPolicy); err != nil {
		return err
	}
	var pr domain.Project
	if err := s.Store.Get(ctx, storage.KProject, project, project, &pr); err != nil {
		return err
	}
	if pr.Retention.LegalHold {
		return Denied("project is under legal hold")
	}
	var arts []domain.Artifact
	if err := listAll(ctx, s.Store, storage.KArtifact, project, nil, &arts); err != nil {
		return err
	}
	var ms []domain.Membership
	_, _ = s.Store.List(ctx, storage.KMembership, project, storage.ListQuery{Limit: 10000}, &ms)
	s.audit(ctx, project, "project.delete", project, nil)
	if err := s.Store.DeleteProject(ctx, project); err != nil {
		return err
	}
	// Metadata first, then bytes: CAS objects are shared by content across projects, so an
	// object is removed only when no other project still references it.
	for _, a := range arts {
		s.deleteUnreferencedObject(ctx, a.Classification, a.Digest)
	}
	for _, m := range ms {
		_ = s.indexMember(ctx, m.Subject, project, false)
	}
	return nil
}

func (s *Service) Audit(ctx context.Context, project string, after int64, limit int) ([]domain.AuditEvent, error) {
	if _, err := s.authorize(ctx, project, auth.AuditRead); err != nil {
		return nil, err
	}
	return s.Store.ListAudit(ctx, project, after, limit)
}

// putArtifact stores bytes in CAS and records metadata (reference, size, hash, classification).
func (s *Service) putArtifact(ctx context.Context, project, kind, class string, b []byte, ttl time.Duration) (domain.Artifact, error) {
	d, err := s.CAS.Put(ctx, class, b)
	if err != nil {
		return domain.Artifact{}, err
	}
	a := domain.Artifact{ID: domain.NewID("art"), ProjectID: project, Digest: d, Classification: class, Bytes: len(b), Kind: kind, CreatedAt: s.Now(), ExpiresAt: s.Now().Add(ttl)}
	if err := s.Store.Create(ctx, storage.KArtifact, project, a.ID, a); err != nil {
		return a, err
	}
	s.Metrics.Add(telemetry.MArtifactBytes, float64(len(b)), class)
	return a, nil
}

// putArtifactFile is putArtifact of a file's content: streamed into the CAS when it supports
// it, so a large artifact is never held in memory (SF-NFR-01).
func (s *Service) putArtifactFile(ctx context.Context, project, kind, class, path string, ttl time.Duration) (domain.Artifact, error) {
	fp, ok := s.CAS.(cas.FilePutter)
	if !ok {
		b, err := os.ReadFile(path)
		if err != nil {
			return domain.Artifact{}, err
		}
		return s.putArtifact(ctx, project, kind, class, b, ttl)
	}
	d, n, err := fp.PutFile(ctx, class, path)
	if err != nil {
		return domain.Artifact{}, err
	}
	a := domain.Artifact{ID: domain.NewID("art"), ProjectID: project, Digest: d, Classification: class, Bytes: int(n), Kind: kind, CreatedAt: s.Now(), ExpiresAt: s.Now().Add(ttl)}
	if err := s.Store.Create(ctx, storage.KArtifact, project, a.ID, a); err != nil {
		return a, err
	}
	s.Metrics.Add(telemetry.MArtifactBytes, float64(n), class)
	return a, nil
}

func (s *Service) tempDir() (string, error) {
	base := filepath.Join(s.Cfg.DataDir, "tmp")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, "job-")
}
