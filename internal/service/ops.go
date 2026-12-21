package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// ---------------------------------------------------------------- schedules

type ScheduleRequest struct {
	RuleSetID       string `json:"ruleset_id"`
	IntervalSeconds int    `json:"interval_seconds"`
	BudgetRuns      int    `json:"budget_runs"`
	AlertWebhook    string `json:"alert_webhook,omitempty"`
}

func (s *Service) CreateSchedule(ctx context.Context, project string, req ScheduleRequest) (domain.Schedule, error) {
	p, err := s.authorize(ctx, project, auth.ScheduleWrite)
	if err != nil {
		return domain.Schedule{}, err
	}
	if req.IntervalSeconds < 60 || req.IntervalSeconds > 31*24*3600 {
		return domain.Schedule{}, Invalid("interval_seconds must be between 60 and 2678400")
	}
	if req.BudgetRuns <= 0 || req.BudgetRuns > 100000 {
		return domain.Schedule{}, Invalid("budget_runs must be 1..100000")
	}
	if req.AlertWebhook != "" {
		// No alert delivery exists yet; accepting the field would silently drop alerts, and an
		// outbound alert must go through the egress allowlist with a sanitized, signed payload.
		return domain.Schedule{}, errf(CodeUnsupported, 400, "alert_webhook is not supported: schedule results are available via findings and the audit trail")
	}
	rs, err := s.approvedRuleSet(ctx, project, req.RuleSetID)
	if err != nil {
		return domain.Schedule{}, err
	}
	sc := domain.Schedule{ID: domain.NewID("sch"), ProjectID: project, RuleSetID: rs.ID, IntervalSeconds: req.IntervalSeconds, BudgetRuns: req.BudgetRuns, AlertWebhook: req.AlertWebhook,
		NextRun: s.Now().Add(time.Duration(req.IntervalSeconds) * time.Second), CreatedBy: p.Subject, CreatedAt: s.Now()}
	if err := s.Store.Create(ctx, storage.KSchedule, project, sc.ID, sc); err != nil {
		return sc, err
	}
	s.audit(ctx, project, "schedule.create", sc.ID, req)
	return sc, nil
}

// approvedRuleSet loads a rule set and refuses one that has not passed four-eyes review:
// a schedule must never run rules that StartReconciliation would refuse.
func (s *Service) approvedRuleSet(ctx context.Context, project, id string) (domain.RuleSet, error) {
	var rs domain.RuleSet
	if err := s.Store.Get(ctx, storage.KRuleSet, project, id, &rs); err != nil {
		return rs, err
	}
	if rs.Status != "approved" {
		return rs, &Error{Code: CodeApprovalRequired, Status: 403, Message: "rule set must be approved before it can be scheduled"}
	}
	return rs, nil
}

func scheduleSig(sc domain.Schedule) string {
	return hashJSON([]any{sc.ID, sc.ProjectID, sc.RuleSetID, sc.IntervalSeconds, sc.BudgetRuns, sc.AlertWebhook, sc.ApprovedBy})
}

// ApproveSchedule signs the schedule; only approved, unrevoked schedules with budget run.
func (s *Service) ApproveSchedule(ctx context.Context, project, id string) (domain.Schedule, error) {
	p, err := s.authorize(ctx, project, auth.ScheduleApprove)
	if err != nil {
		return domain.Schedule{}, err
	}
	var sc domain.Schedule
	if err := s.Store.Get(ctx, storage.KSchedule, project, id, &sc); err != nil {
		return sc, err
	}
	if _, err := s.approvedRuleSet(ctx, project, sc.RuleSetID); err != nil {
		return sc, err
	}
	selfOK, pol, err := s.selfApproval(ctx, project)
	if err != nil {
		return sc, err
	}
	err = s.Store.Update(ctx, storage.KSchedule, project, id, &sc, func() error {
		if sc.CreatedBy == p.Subject && !selfOK {
			return Denied("schedule approver must differ from its creator")
		}
		if sc.Revoked {
			return Conflict("schedule revoked")
		}
		sc.Approved, sc.ApprovedBy = true, p.Subject
		sc.PolicyVersion, sc.PolicyHash = pol.Version, pol.Hash
		sc.Signature = scheduleSig(sc)
		return nil
	})
	if err == nil {
		s.audit(ctx, project, "schedule.approve", id, map[string]any{"signature": sc.Signature, "policy_version": pol.Version, "policy_hash": pol.Hash})
	}
	return sc, err
}

func (s *Service) RevokeSchedule(ctx context.Context, project, id string) (domain.Schedule, error) {
	if _, err := s.authorize(ctx, project, auth.ScheduleWrite); err != nil {
		return domain.Schedule{}, err
	}
	var sc domain.Schedule
	err := s.Store.Update(ctx, storage.KSchedule, project, id, &sc, func() error { sc.Revoked = true; return nil })
	if err == nil {
		s.audit(ctx, project, "schedule.revoke", id, nil)
	}
	return sc, err
}

func (s *Service) ListSchedules(ctx context.Context, project string) ([]domain.Schedule, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	out := []domain.Schedule{}
	return out, listAll(ctx, s.Store, storage.KSchedule, project, nil, &out)
}

// TickSchedules submits due runs. A schedule never gains credentials: it runs reconciliation
// over already-ingested ledger data under its approver's authority. Every tick re-checks that
// the rule set is still approved, the creator may still run reconciliations and the approver
// may still approve schedules in the project; otherwise the tick is skipped and audited.
func (s *Service) TickSchedules(ctx context.Context) int {
	var all []domain.Schedule
	_ = listAll(ctx, s.Store, storage.KSchedule, "*", map[string]any{"approved": true, "revoked": false}, &all)
	n := 0
	for _, sc := range all {
		if sc.NextRun.After(s.Now()) || sc.RunsUsed >= sc.BudgetRuns || sc.Signature != scheduleSig(sc) {
			continue
		}
		if reason := s.scheduleBlocked(ctx, sc); reason != "" {
			// Skip this slot without spending budget; the next check is one interval later.
			var cur domain.Schedule
			_ = s.Store.Update(ctx, storage.KSchedule, sc.ProjectID, sc.ID, &cur, func() error {
				cur.NextRun = s.Now().Add(time.Duration(cur.IntervalSeconds) * time.Second)
				return nil
			})
			s.audit(ctx, sc.ProjectID, "schedule.skip", sc.ID, map[string]string{"reason": reason})
			continue
		}
		var cur domain.Schedule
		claimed := false
		_ = s.Store.Update(ctx, storage.KSchedule, sc.ProjectID, sc.ID, &cur, func() error {
			if cur.NextRun.After(s.Now()) || cur.RunsUsed >= cur.BudgetRuns {
				return nil
			}
			now := s.Now()
			cur.RunsUsed++
			cur.LastRun = &now
			cur.NextRun = now.Add(time.Duration(cur.IntervalSeconds) * time.Second)
			claimed = true
			return nil
		})
		if !claimed {
			continue
		}
		jctx := auth.With(ctx, &auth.Principal{Subject: sc.ApprovedBy, Kind: "user"})
		key := sc.ID + ":" + cur.LastRun.Format(time.RFC3339)
		if _, err := s.Jobs.Submit(jctx, sc.ProjectID, "reconcile", ReconcileRequest{RuleSetID: sc.RuleSetID, Cutoff: cur.LastRun.Format(time.RFC3339), ScheduleID: sc.ID}, key); err == nil {
			n++
		}
	}
	return n
}

// scheduleBlocked returns why a due schedule must not run now ("" when it may run).
func (s *Service) scheduleBlocked(ctx context.Context, sc domain.Schedule) string {
	if _, err := s.approvedRuleSet(ctx, sc.ProjectID, sc.RuleSetID); err != nil {
		return "rule set not approved"
	}
	if s.Authz.Authorize(ctx, &auth.Principal{Subject: sc.CreatedBy, Kind: "user"}, sc.ProjectID, auth.ReconcileRun) != nil {
		return "creator may no longer run reconciliations"
	}
	if s.Authz.Authorize(ctx, &auth.Principal{Subject: sc.ApprovedBy, Kind: "user"}, sc.ProjectID, auth.ScheduleApprove) != nil {
		return "approver may no longer approve schedules"
	}
	if sc.CreatedBy == sc.ApprovedBy {
		if ok, _, err := s.selfApproval(ctx, sc.ProjectID); err != nil || !ok {
			return "self-approval is no longer permitted by the project policy"
		}
	}
	return ""
}

// ---------------------------------------------------------------- retention

// PurgeExpired applies retention: expired quarantine records and artifacts (CAS + metadata)
// are deleted unless the project is under legal hold, and ledger history older than the
// sanitized retention period that newer events superseded is purged (purgeSupersededEvents;
// the events that define current state are kept). Returns counts per kind.
func (s *Service) PurgeExpired(ctx context.Context) map[string]int {
	out := map[string]int{}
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
				}
				out["events"] += n
			}
		}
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
	_ = s.CAS.Delete(ctx, class, digest)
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
	// ProjectOverride names the endpoint that sets a project's budget.
	ProjectOverride string `json:"project_override"`
}

var Version = "0.9.0"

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
		Limits:        CapabilityLimits{ReconcileEventBudget: s.Cfg.MaxEvents, ReconcileEventBudgetMax: s.Cfg.MaxEvents, ProjectOverride: "PUT /v1/projects/{project}/limits"}}
}

type DoctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Doctor checks versions, store, CAS, engine, lab and runtime resources.
func (s *Service) Doctor(ctx context.Context) []DoctorCheck {
	var out []DoctorCheck
	add := func(n string, ok bool, d string) { out = append(out, DoctorCheck{n, ok, d}) }
	add("go-runtime", true, runtime.Version()+" "+runtime.GOOS+"/"+runtime.GOARCH)
	if v, err := s.Engine.Version(ctx); err != nil {
		add("engine", false, "sf-engine not callable: "+err.Error()+" (set SF_ENGINE_BIN)")
	} else {
		add("engine", true, "sf-engine "+v)
	}
	if err := s.Store.Ping(ctx); err != nil {
		add("metadata-store", false, err.Error())
	} else {
		add("metadata-store", true, "reachable")
	}
	if d, err := s.CAS.Put(ctx, "sanitized", []byte("doctor")); err != nil {
		add("cas", false, err.Error())
	} else {
		add("cas", true, "write/read ok "+d[:19])
	}
	if s.Lab == nil {
		add("lab", false, "no lab runner configured (rehearsal unavailable)")
	} else {
		add("lab", true, strings.Join(s.Lab.Profiles(), ","))
	}
	add(s.sourceSecretsCheck(ctx))
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	add("memory", true, "heap "+itoa(int(ms.HeapAlloc>>20))+" MiB")
	add("live-execution", true, "disabled by design (no production write path)")
	return out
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
	return s.Store.Backup(ctx, w)
}

// Restore replaces the metadata store with a backup. The backup must be well-formed and its
// audit trail an unbroken hash chain. Restore replaces the audit trail too, so the replaced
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
	if err := s.Store.Restore(ctx, bytes.NewReader(b)); err != nil {
		if errors.Is(err, storage.ErrInvalidBackup) {
			return Invalid("%v", err)
		}
		return err
	}
	s.audit(ctx, storage.GlobalProject, "ops.restore", cas.Digest(b), detail)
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
}

// IssueTokenFor issues an API token. Restrictions only narrow: a non-admin caller's scopes,
// projects, sources and lifetime bound the new token's; omitted ones are inherited. Tokens
// for OIDC subjects ("oidc:...") are issued only to that same subject, since the identity
// provider vouches for them; nobody else can impersonate an OIDC user. A token the caller
// mints for itself is linked to the caller's token, so revoking that token revokes it too.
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
	if len(sources) > 0 {
		if len(projects) == 0 {
			return "", domain.APIToken{}, Invalid("a source-restricted token must also name its projects")
		}
		for _, src := range sources {
			found := false
			for _, pr := range projects {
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
	spec := auth.TokenSpec{Subject: subj, Scopes: scopes, Projects: projects, Sources: sources, TTL: ttl, Origin: p.Via}
	if subj == p.Subject {
		spec.ParentID = p.TokenID
	} else {
		spec.IssuedWith = p.TokenID
	}
	tok, t, err := auth.Mint(ctx, s.Store, spec)
	if err == nil {
		s.audit(ctx, storage.GlobalProject, "token.issue", t.ID, map[string]any{"subject": subj, "scopes": scopes, "projects": projects, "sources": sources, "expires_at": t.ExpiresAt,
			"parent": p.TokenID, "issued_by": p.Subject})
		if subj != p.Subject {
			// Visible to the owners of every project the subject belongs to: an administrator
			// issuing a token for another subject is acting as that subject.
			if ids, _ := s.memberProjects(ctx, subj); len(ids) > 0 {
				for _, id := range ids {
					s.audit(ctx, id, "token.issue.for_member", subj, map[string]any{"token_id": t.ID, "issued_by": p.Subject, "expires_at": t.ExpiresAt})
				}
			}
		}
	}
	return tok, t, err
}

// ---------------------------------------------------------------- plugins

var spdxRe = regexp.MustCompile(`^[A-Za-z0-9.+-]+( (AND|OR|WITH) [A-Za-z0-9.+-]+)*$`)

// RegisterPlugin records a pinned plugin manifest. Plugins run out of process with declared
// capabilities; nothing is downloaded or executed by registration.
func (s *Service) RegisterPlugin(ctx context.Context, m domain.PluginManifest) (domain.PluginManifest, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return m, err
	}
	switch {
	case !regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`).MatchString(m.Name):
		return m, Invalid("invalid plugin name")
	case !strings.HasPrefix(m.Digest, "sha256:") || len(m.Digest) != 71:
		return m, Invalid("digest must be a pinned sha256")
	case !spdxRe.MatchString(m.License):
		return m, Invalid("license must be an SPDX expression")
	case m.Kind != "connector" && m.Kind != "transform" && m.Kind != "lab-adapter":
		return m, Invalid("kind must be connector|transform|lab-adapter")
	case m.Contract == "":
		return m, Invalid("typed contract id required")
	}
	for _, c := range m.Capabilities {
		if c == "network:any" || c == "fs:host" || c == "exec" || strings.HasPrefix(c, "secret:") {
			return m, Denied("capability %q is not grantable", c)
		}
	}
	if m.TimeoutMs <= 0 || m.TimeoutMs > 600000 {
		m.TimeoutMs = 30000
	}
	m.Approved, m.ApprovedBy = false, ""
	id := m.Name + "@" + m.Version
	if err := s.Store.Put(ctx, storage.KPlugin, storage.GlobalProject, id, m); err != nil {
		return m, err
	}
	s.audit(ctx, storage.GlobalProject, "plugin.register", id, map[string]string{"digest": m.Digest})
	return m, nil
}

func (s *Service) ApprovePlugin(ctx context.Context, id, conformanceDigest string) (domain.PluginManifest, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return domain.PluginManifest{}, err
	}
	if !strings.HasPrefix(conformanceDigest, "sha256:") {
		return domain.PluginManifest{}, Invalid("a conformance suite result digest is required")
	}
	var m domain.PluginManifest
	err := s.Store.Update(ctx, storage.KPlugin, storage.GlobalProject, id, &m, func() error {
		m.Approved, m.ApprovedBy, m.ConformanceDigest = true, auth.From(ctx).Subject, conformanceDigest
		return nil
	})
	if err == nil {
		s.audit(ctx, storage.GlobalProject, "plugin.approve", id, nil)
	}
	return m, err
}

func (s *Service) ListPlugins(ctx context.Context) ([]domain.PluginManifest, error) {
	if auth.From(ctx) == nil {
		return nil, auth.ErrUnauthenticated
	}
	out := []domain.PluginManifest{}
	return out, listAll(ctx, s.Store, storage.KPlugin, storage.GlobalProject, nil, &out)
}
