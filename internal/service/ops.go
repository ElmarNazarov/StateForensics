package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// ---------------------------------------------------------------- retention

// PurgeExpired applies retention: expired quarantine records and artifacts (CAS + metadata)
// are deleted unless the project is under legal hold, and ledger history older than the
// sanitized retention period that newer events superseded is purged (purgeSupersededEvents;
// the events that define current state are kept). Audit retention then prunes expired events
// from the head of the audit chain behind a signed checkpoint and redacts the detail of
// expired events it cannot prune yet (purgeExpiredAudit). Returns counts per kind.
func (s *Service) PurgeExpired(ctx context.Context) map[string]int {
	out := map[string]int{}
	defer func() {
		ar, err := s.purgeExpiredAudit(ctx)
		if err != nil {
			s.audit(ctx, storage.GlobalProject, "retention.error", "audit", map[string]string{"error": err.Error()})
		}
		if ar.Pruned > 0 {
			out["audit_pruned"] = ar.Pruned
		}
		if ar.Redacted > 0 {
			out["audit_redacted"] = ar.Redacted
		}
	}()
	var projects []domain.Project
	_ = listAll(ctx, s.Store, storage.KProject, "*", nil, &projects)
	for _, pr := range projects {
		if n := s.purgeWebhookNonces(ctx, pr.ID); n > 0 {
			out["webhook_nonces"] += n
		}
		if pr.Retention.LegalHold {
			continue
		}
		var qs []domain.QuarantineRecord
		_ = listAll(ctx, s.Store, storage.KQuarantine, pr.ID, nil, &qs)
		for _, q := range qs {
			if !q.ExpiresAt.IsZero() && q.ExpiresAt.Before(s.Now()) {
				if s.Store.Delete(ctx, storage.KQuarantine, pr.ID, q.ID) == nil {
					out["quarantine"]++
				}
			}
		}
		var arts []domain.Artifact
		_ = listAll(ctx, s.Store, storage.KArtifact, pr.ID, nil, &arts)
		for _, a := range arts {
			if a.ExpiresAt.Before(s.Now()) {
				if s.Store.Delete(ctx, storage.KArtifact, pr.ID, a.ID) == nil {
					out["artifacts"]++
					s.deleteUnreferencedObject(ctx, a.Classification, a.Digest)
				}
			}
		}
		if pr.Retention.SanitizedDays > 0 {
			var srcs []domain.Source
			_ = listAll(ctx, s.Store, storage.KSource, pr.ID, nil, &srcs)
			cut := s.Now().Add(-time.Duration(pr.Retention.SanitizedDays) * 24 * time.Hour)
			for _, src := range srcs {
				n, err := s.purgeSupersededEvents(ctx, pr.ID, src, cut)
				if err != nil {
					s.audit(ctx, pr.ID, "retention.error", src.ID, map[string]string{"source": src.Spec.SourceID, "error": err.Error()})
					s.Metrics.Inc(telemetry.MCleanupFailures, "retention")
				}
				out["events"] += n
			}
		}
	}
	for kind, n := range out {
		s.Metrics.Add(telemetry.MRetentionPurged, float64(n), kind)
	}
	return out
}

// deleteUnreferencedObject removes a CAS object only when no artifact record of any project
// still references it. The CAS is content-addressed across projects, so identical bytes of
// another project (possibly under legal hold) share the object. Call it after the artifact
// record that referenced the object has been deleted.
func (s *Service) deleteUnreferencedObject(ctx context.Context, class, digest string) {
	var refs []domain.Artifact
	if err := listAll(ctx, s.Store, storage.KArtifact, "*", map[string]any{"classification": class, "digest": digest}, &refs); err != nil || len(refs) > 0 {
		return
	}
	if err := s.CAS.Delete(ctx, class, digest); err != nil && !errors.Is(err, cas.ErrNotFound) {
		s.Metrics.Inc(telemetry.MCleanupFailures, "cas")
	}
}

// ---------------------------------------------------------------- ops / capabilities

type Capabilities struct {
	Version       string              `json:"version"`
	EngineVersion string              `json:"engine_version"`
	Adapters      map[string][]string `json:"adapters"`
	LabProfiles   []string            `json:"lab_profiles"`
	AIProviders   []string            `json:"ai_providers"`
	Verdicts      []string            `json:"verdicts"`
	Categories    []string            `json:"categories"`
	LiveExecution bool                `json:"live_execution"`
	ErrorCodes    []string            `json:"error_codes"`
	BundleVersion string              `json:"bundle_version"`
	// Limits are the deployment's resource limits; a project may lower its event budget.
	Limits CapabilityLimits `json:"limits"`
}

// CapabilityLimits are the deployment resource limits discoverable by clients.
type CapabilityLimits struct {
	// ReconcileEventBudget is the default event budget of a reconciliation.
	ReconcileEventBudget int `json:"reconcile_event_budget"`
	// ReconcileEventBudgetMax is the highest budget a project may set (SF_MAX_EVENTS).
	ReconcileEventBudgetMax int `json:"reconcile_event_budget_max"`
	// ProjectOverride names the endpoint that sets a project's budget and quotas.
	ProjectOverride string `json:"project_override"`
	// Ingest quotas: the deployment default and maximum of each per-project quota (0 =
	// unlimited) and the ingest-bytes accounting period.
	QuarantineRecordsMax int64 `json:"quarantine_records_max"`
	StorageBytesMax      int64 `json:"storage_bytes_max"`
	IngestBytesMax       int64 `json:"ingest_bytes_max"`
	IngestPeriodSeconds  int64 `json:"ingest_period_seconds"`
}

var Version = "0.9.0"

// APIContractVersion is the version of the REST contract (api/openapi.yaml info.version)
// this build serves; doctor reports it and a test keeps the two in sync.
const APIContractVersion = "1.0.0"

func (s *Service) Capabilities(ctx context.Context) Capabilities {
	ev, _ := s.Engine.Version(ctx)
	var labs []string
	if s.Lab != nil {
		labs = s.Lab.Profiles()
	}
	sort.Strings(labs)
	return Capabilities{Version: Version, EngineVersion: ev, Adapters: sources.SupportedAdapters, LabProfiles: labs, AIProviders: []string{"off", "local", "openai", "anthropic"},
		Verdicts:      []string{domain.VerdictModelOnly, domain.VerdictLabVerified, domain.VerdictFailed, domain.VerdictUnknown, domain.VerdictPolicyDenied, domain.VerdictNeedsReview},
		Categories:    []string{"MATCHED", "PENDING_WINDOW", "CONFIRMED_MISMATCH", "POSSIBLE_MISMATCH", "AMBIGUOUS_IDENTITY", "SOURCE_GAP", "EXPECTED_DIFFERENCE", "UNKNOWN_RULE", "INFRA_ERROR"},
		ErrorCodes:    []string{CodeInvalidInput, CodePolicyDenied, CodeApprovalRequired, CodeConflict, CodeResourceLimit, CodeUnsupported, CodeInconclusive, CodeInternal},
		BundleVersion: BundleVersion,
		Limits: CapabilityLimits{ReconcileEventBudget: s.Cfg.MaxEvents, ReconcileEventBudgetMax: s.Cfg.MaxEvents, ProjectOverride: "PUT /v1/projects/{project}/limits",
			QuarantineRecordsMax: s.Cfg.IngestQuotas.QuarantineRecords, StorageBytesMax: s.Cfg.IngestQuotas.StorageBytes, IngestBytesMax: s.Cfg.IngestQuotas.IngestBytes,
			IngestPeriodSeconds: int64(s.ingestPeriod() / time.Second)}}
}

// sourceSecretsCheck lists stored sources whose secretRef cannot resolve: env:// names
// outside the project's SF_SECRET_<PROJECT>__* prefix (including unscoped SF_SECRET_*
// names), file:// paths outside the project's secrets directory, and file:// secrets missing
// from it. Sources are validated only on create, so a stored source can hold a ref that is
// no longer accepted. It names each source and the form to use; it never reads a value.
func (s *Service) sourceSecretsCheck(ctx context.Context) (string, bool, string) {
	var all []domain.Source
	if err := listAll(ctx, s.Store, storage.KSource, "*", nil, &all); err != nil {
		return "source-secrets", false, "cannot list sources: " + err.Error()
	}
	var bad []string
	for _, src := range all {
		ref := src.Spec.SecretRef
		if src.Revoked || ref == "" {
			continue
		}
		p := sources.SecretRefProblemFor(src.ProjectID, ref)
		if rel, ok := strings.CutPrefix(ref, "file://"); ok && p == "" {
			if es, ok := s.sourceEnv(src.ProjectID).Secrets.(sources.EnvSecrets); ok {
				if fp, err := sources.SafeJoin(es.FileRoot, rel); err != nil {
					p = ref + " is outside " + sources.SecretFileDirHint
				} else if _, err := os.Stat(fp); err != nil {
					p = ref + " not found in " + sources.SecretFileDirHint + " (file:// secrets no longer resolve from the import root)"
				}
			}
		}
		if p != "" {
			bad = append(bad, src.ProjectID+"/"+src.Spec.SourceID+": "+p)
		}
	}
	if len(bad) == 0 {
		return "source-secrets", true, itoa(len(all)) + " source(s); every secretRef uses env://" + sources.SecretEnvPrefix + "*, file:// in " + sources.SecretFileDirHint + " or vault://"
	}
	sort.Strings(bad)
	if len(bad) > 20 {
		bad = append(bad[:20], itoa(len(bad)-20)+" more")
	}
	return "source-secrets", false, strings.Join(bad, "; ")
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func i64toa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func (s *Service) requireAdmin(ctx context.Context) error {
	p := auth.From(ctx)
	if p == nil {
		return auth.ErrUnauthenticated
	}
	if !p.Admin {
		return Denied("global admin required")
	}
	return nil
}

func (s *Service) Backup(ctx context.Context, w io.Writer) error {
	if err := s.requireAdmin(ctx); err != nil {
		return err
	}
	// The backup then carries a signed anchor over its whole audit chain.
	s.anchorBestEffort(ctx, "backup")
	if err := s.Store.Backup(ctx, w); err != nil {
		return err
	}
	// Feeds the backup-age gauge and alert (shared across replicas through the store).
	_ = s.RecordBackupSuccess(context.WithoutCancel(ctx), s.Now())
	return nil
}

// Restore replaces the metadata store with a backup. The backup must be well-formed and its
// audit trail an unbroken hash chain that matches its signed anchors. Restore replaces the audit trail too, so the replaced
// chain is first archived in CAS (restricted) and an ops.restore event, chained after the
// restored head, records the backup digest, the replaced head and the archive digest.
func (s *Service) Restore(ctx context.Context, r io.Reader) error {
	if err := s.requireAdmin(ctx); err != nil {
		return err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	var current []domain.AuditEvent
	var after int64
	for {
		page, err := s.Store.ListAudit(ctx, "*", after, 1000)
		if err != nil {
			return err
		}
		current = append(current, page...)
		if len(page) < 1000 {
			break
		}
		after = page[len(page)-1].Seq
	}
	detail := map[string]any{"backup_digest": cas.Digest(b), "backup_bytes": len(b), "replaced_events": len(current)}
	if n := len(current); n > 0 {
		var arch bytes.Buffer
		for _, e := range current {
			line, _ := json.Marshal(e)
			arch.Write(line)
			arch.WriteByte('\n')
		}
		d, err := s.CAS.Put(ctx, "restricted", arch.Bytes())
		if err != nil {
			return err
		}
		detail["replaced_head_seq"], detail["replaced_head_hash"], detail["replaced_audit_archive"] = current[n-1].Seq, current[n-1].Hash, d
	}
	// A backup whose audit chain was pruned starts at a checkpoint; it must carry this
	// deployment's signature, so a forged checkpoint cannot hide removed events.
	// Its signed audit anchors must verify and match its chain, so a backup whose history was
	// rewritten under an anchor is refused.
	vctx := storage.WithCheckpointVerifier(ctx, func(cp storage.AuditCheckpoint) error { return s.VerifyAuditCheckpoint(ctx, cp) })
	vctx = storage.WithAnchorVerifier(vctx, func(a storage.AuditAnchor) error { return s.VerifyAuditAnchor(ctx, a) })
	if err := s.Store.Restore(vctx, bytes.NewReader(b)); err != nil {
		if errors.Is(err, storage.ErrInvalidBackup) {
			return Invalid("%v", err)
		}
		return err
	}
	s.audit(ctx, storage.GlobalProject, "ops.restore", cas.Digest(b), detail)
	s.anchorBestEffort(ctx, "restore")
	return nil
}

// IssueToken lets a principal mint a scoped token for itself (or admin for a service). A
// non-admin caller can only narrow its own token: the new token's scopes, projects and
// lifetime never exceed the caller's (omitted scopes/projects inherit the caller's).
func (s *Service) IssueToken(ctx context.Context, subj string, scopes, projects []string, ttl time.Duration) (string, domain.APIToken, error) {
	return s.IssueTokenFor(ctx, TokenRequest{Subject: subj, Scopes: scopes, Projects: projects, TTL: ttl})
}

// TokenRequest describes an API token to issue. Sources restricts the token to some source
// ids of its projects (a connector-scoped service principal: read the project and ingest
// those sources, nothing else).
type TokenRequest struct {
	Subject  string
	Scopes   []string
	Projects []string
	Sources  []string
	TTL      time.Duration
	// Reason is required when a global administrator issues a token for a human subject that
	// already holds project memberships (break-glass impersonation).
	Reason string
}

// ImpersonationMaxTTL caps a break-glass impersonation token, like a break-glass membership.
const ImpersonationMaxTTL = 24 * time.Hour

// impersonationScopes are the only scopes an impersonation token may carry; evidence reads,
// exports and approvals are refused to it by the authorizer whatever the scopes.
var impersonationScopes = []string{"read", "write", "ingest", "reconcile", "lab"}

// IssueTokenFor issues an API token. Restrictions only narrow: a non-admin caller's scopes,
// projects, sources and lifetime bound the new token's; omitted ones are inherited. Tokens
// for OIDC subjects ("oidc:...") are issued only to that same subject, since the identity
// provider vouches for them; nobody else can impersonate an OIDC user. A token the caller
// mints for itself is linked to the caller's token, so revoking that token revokes it too.
//
// A global administrator may issue tokens for service subjects ("svc:...") and provision the
// first personal token of a human subject that is not yet a member of any project (it reaches
// nothing until an owner adds it). A token for a human subject that already holds
// memberships is break-glass impersonation: it needs a reason, lasts at most 24 hours,
// carries only read/write/ingest/reconcile/lab scopes, never reads evidence, exports,
// approves or changes policy, and is recorded in every project of the subject.
func (s *Service) IssueTokenFor(ctx context.Context, req TokenRequest) (string, domain.APIToken, error) {
	p := auth.From(ctx)
	if p == nil {
		return "", domain.APIToken{}, auth.ErrUnauthenticated
	}
	subj, scopes, projects, sources, ttl := req.Subject, req.Scopes, req.Projects, req.Sources, req.TTL
	if subj == "" {
		subj = p.Subject
	}
	if subj != p.Subject && !p.Admin {
		return "", domain.APIToken{}, Denied("only admins can issue tokens for other subjects")
	}
	if p.Impersonated {
		return "", domain.APIToken{}, Denied("an impersonation token cannot issue tokens")
	}
	if subj != p.Subject && strings.HasPrefix(subj, auth.OIDCSubjectPrefix) {
		return "", domain.APIToken{}, Denied("tokens for OIDC subjects are issued only to that subject (signed in through the identity provider)")
	}
	if strings.TrimSpace(subj) == "" || strings.ContainsAny(subj, "/\\ \t\r\n") || len(subj) > 300 {
		return "", domain.APIToken{}, Invalid("subject must not contain slashes or whitespace (max 300 characters)")
	}
	for _, sc := range scopes {
		switch sc {
		case "read", "write", "ingest", "reconcile", "lab", "export":
		case "admin":
			if !p.Admin {
				return "", domain.APIToken{}, Denied("cannot grant admin scope")
			}
		default:
			return "", domain.APIToken{}, Invalid("unknown scope %q", sc)
		}
	}
	if !p.Admin {
		// Effective scopes as Authorize computes them: a service principal or any token
		// with scopes is scope-limited, so a scopeless service token holds no scope at
		// all and cannot mint one.
		if p.Kind == "service" || len(p.Scopes) > 0 {
			if len(scopes) == 0 {
				scopes = slices.Clone(p.Scopes)
			}
			for _, sc := range scopes {
				if !slices.Contains(p.Scopes, sc) && !(sc == "read" && slices.Contains(p.Scopes, "write")) {
					return "", domain.APIToken{}, Denied("cannot grant scope %q beyond the calling token", sc)
				}
			}
		}
		if len(p.Projects) > 0 {
			if len(projects) == 0 {
				projects = slices.Clone(p.Projects)
			}
			for _, pr := range projects {
				if !slices.Contains(p.Projects, pr) {
					return "", domain.APIToken{}, Denied("cannot grant project %q beyond the calling token", pr)
				}
			}
		}
		if len(p.Sources) > 0 {
			if len(sources) == 0 {
				sources = slices.Clone(p.Sources)
			}
			for _, src := range sources {
				if !slices.Contains(p.Sources, src) {
					return "", domain.APIToken{}, Denied("cannot grant source %q beyond the calling token", src)
				}
			}
		}
	}
	impersonation, reason := false, strings.TrimSpace(req.Reason)
	if subj != p.Subject && !strings.HasPrefix(subj, "svc:") {
		ids, err := s.memberProjects(ctx, subj)
		if err != nil {
			return "", domain.APIToken{}, err
		}
		impersonation = len(ids) > 0
	}
	if impersonation {
		if len(reason) < 10 || len(reason) > 500 {
			return "", domain.APIToken{}, &Error{Code: CodeInvalidInput, Status: 400, Message: "a token for a project member issued by an administrator is break-glass impersonation: a reason of 10..500 characters is required",
				Fields: map[string]string{"reason": "10..500 characters"}}
		}
		if len(scopes) == 0 {
			scopes = []string{"read"}
		}
		for _, sc := range scopes {
			if !slices.Contains(impersonationScopes, sc) {
				return "", domain.APIToken{}, Denied("an impersonation token cannot carry scope %q", sc)
			}
		}
		if ttl <= 0 {
			ttl = 4 * time.Hour
		}
		if ttl > ImpersonationMaxTTL {
			return "", domain.APIToken{}, &Error{Code: CodeInvalidInput, Status: 400, Message: "an impersonation token lasts at most 24 hours", Fields: map[string]string{"ttl_hours": "1..24"}}
		}
	} else {
		reason = ""
	}
	if len(sources) > 0 {
		if len(projects) == 0 {
			return "", domain.APIToken{}, Invalid("a source-restricted token must also name its projects")
		}
		for _, src := range sources {
			found := false
			for _, pr := range projects {
				// A caller learns only about sources of projects it may read (or, for a global
				// administrator, of any project): naming a source of someone else's project
				// gives the same answer as naming a source that does not exist.
				if !p.Admin && s.Authz.Authorize(ctx, p, pr, auth.ProjectRead) != nil {
					continue
				}
				var x domain.Source
				if s.Store.Get(ctx, storage.KSource, pr, src, &x) == nil {
					found = true
					break
				}
			}
			if !found {
				return "", domain.APIToken{}, Invalid("source %q is not a source of the token's projects", src)
			}
		}
	}
	if ttl <= 0 {
		ttl = s.Cfg.TokenDefaultTTL
	}
	if ttl > s.Cfg.TokenMaxTTL {
		return "", domain.APIToken{}, &Error{Code: CodeInvalidInput, Status: 400, Message: "token lifetime exceeds the deployment maximum of " + s.Cfg.TokenMaxTTL.String(),
			Fields: map[string]string{"ttl_hours": "at most " + itoa(int(s.Cfg.TokenMaxTTL/time.Hour))}}
	}
	if !p.ExpiresAt.IsZero() {
		// One second of margin: the token's expiry is stamped slightly after this point.
		left := time.Until(p.ExpiresAt) - time.Second
		if left <= 0 {
			return "", domain.APIToken{}, auth.ErrUnauthenticated
		}
		ttl = min(ttl, left)
	}
	spec := auth.TokenSpec{Subject: subj, Scopes: scopes, Projects: projects, Sources: sources, TTL: ttl, Origin: p.Via, Impersonation: impersonation, Reason: reason}
	if subj == p.Subject {
		spec.ParentID = p.TokenID
	} else {
		spec.IssuedWith = p.TokenID
	}
	tok, t, err := auth.Mint(ctx, s.Store, spec)
	if err == nil {
		detail := map[string]any{"subject": subj, "scopes": scopes, "projects": projects, "sources": sources, "expires_at": t.ExpiresAt,
			"parent": p.TokenID, "issued_by": p.Subject}
		if impersonation {
			detail["impersonation"], detail["reason"] = true, reason
		}
		s.audit(ctx, storage.GlobalProject, "token.issue", t.ID, detail)
		if subj != p.Subject {
			// Visible to the owners of every project the subject belongs to: an administrator
			// issuing a token for another subject is acting as that subject.
			if ids, _ := s.memberProjects(ctx, subj); len(ids) > 0 {
				action := "token.issue.for_member"
				if impersonation {
					action = "token.issue.impersonation"
				}
				for _, id := range ids {
					s.audit(ctx, id, action, subj, map[string]any{"token_id": t.ID, "issued_by": p.Subject, "expires_at": t.ExpiresAt, "scopes": scopes, "reason": reason})
				}
			}
		}
	}
	return tok, t, err
}
