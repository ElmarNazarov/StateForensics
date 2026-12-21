package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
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
		BundleVersion: BundleVersion}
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
	p := auth.From(ctx)
	if p == nil {
		return "", domain.APIToken{}, auth.ErrUnauthenticated
	}
	if subj != p.Subject && !p.Admin {
		return "", domain.APIToken{}, Denied("only admins can issue tokens for other subjects")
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
	}
	if ttl <= 0 || ttl > 90*24*time.Hour {
		ttl = 30 * 24 * time.Hour
	}
	if !p.ExpiresAt.IsZero() {
		// One second of margin: the token's expiry is stamped slightly after this point.
		left := time.Until(p.ExpiresAt) - time.Second
		if left <= 0 {
			return "", domain.APIToken{}, auth.ErrUnauthenticated
		}
		ttl = min(ttl, left)
	}
	tok, t, err := auth.IssueToken(ctx, s.Store, subj, scopes, projects, ttl)
	if err == nil {
		s.audit(ctx, storage.GlobalProject, "token.issue", t.ID, map[string]any{"subject": subj, "scopes": scopes, "projects": projects, "expires_at": t.ExpiresAt})
	}
	return tok, t, err
}
