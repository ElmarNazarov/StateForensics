package service

// Access management: API token listing and revocation, browser sessions, the versioned
// project policy, break-glass grants for global administrators and the operator views of
// connector health and worker pools (SF-FR-01, SF-FR-39, SF-NFR-13..15, §17.2, §17.3).

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// ---------------------------------------------------------------- tokens

// ListTokens returns API tokens and sessions of a subject, never their hashes. A caller lists
// its own; a global administrator may name another subject, or "*" for every subject.
func (s *Service) ListTokens(ctx context.Context, subj string) ([]domain.APIToken, error) {
	p := auth.From(ctx)
	if p == nil {
		return nil, auth.ErrUnauthenticated
	}
	if subj == "" {
		subj = p.Subject
	}
	if subj != p.Subject && !p.Admin {
		return nil, Denied("only global administrators list another subject's tokens")
	}
	var where map[string]any
	if subj != "*" {
		where = map[string]any{"subject": subj}
	}
	out := []domain.APIToken{}
	if err := listAll(ctx, s.Store, storage.KToken, storage.GlobalProject, where, &out); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Hash = ""
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// RevokeToken revokes one of the caller's tokens or sessions (a global administrator: any
// token). It also revokes every credential minted with it, takes effect on the next request
// and is idempotent. Another subject's token is reported as not found.
func (s *Service) RevokeToken(ctx context.Context, id string) (domain.APIToken, error) {
	p := auth.From(ctx)
	if p == nil {
		return domain.APIToken{}, auth.ErrUnauthenticated
	}
	var t domain.APIToken
	if err := s.Store.Get(ctx, storage.KToken, storage.GlobalProject, id, &t); err != nil {
		return t, err
	}
	if t.Subject != p.Subject && !p.Admin {
		return domain.APIToken{}, NotFound()
	}
	ids, err := auth.Revoke(ctx, s.Store, id, p.Subject, s.Now())
	if err != nil {
		return domain.APIToken{}, err
	}
	if len(ids) > 0 {
		s.audit(ctx, storage.GlobalProject, "token.revoke", id, map[string]any{"subject": t.Subject, "kind": kindName(t.Kind), "revoked": ids})
	}
	if err := s.Store.Get(ctx, storage.KToken, storage.GlobalProject, id, &t); err != nil {
		return t, err
	}
	t.Hash = ""
	return t, nil
}

func kindName(k string) string {
	if k == "" {
		return "token"
	}
	return k
}

// ---------------------------------------------------------------- browser sessions

// SessionRequest optionally narrows a new browser session to some of the caller's projects.
type SessionRequest struct {
	Projects []string `json:"projects,omitempty"`
}

// Session describes a browser session; the secret itself only ever travels in the cookie.
type Session struct {
	ID        string    `json:"id"`
	Subject   string    `json:"subject"`
	Projects  []string  `json:"projects,omitempty"`
	Origin    string    `json:"origin"`
	ExpiresAt time.Time `json:"expires_at"`
	// CSRFToken must accompany every state-changing request made with the session cookie.
	CSRFToken string `json:"csrf_token"`
}

// CreateSession exchanges the caller's bearer credential (a personal API token or an OIDC
// ID token) for a short-lived browser session. Global administrators and service principals
// are refused: the browser never holds a privileged credential (§17.2). The session never
// outlives the credential it was opened with, and revoking that token ends the session.
func (s *Service) CreateSession(ctx context.Context, req SessionRequest) (string, Session, error) {
	p := auth.From(ctx)
	if p == nil {
		return "", Session{}, auth.ErrUnauthenticated
	}
	switch {
	case p.Via == auth.ViaSession:
		return "", Session{}, Denied("a browser session cannot open another session")
	case p.Admin || slices.Contains(p.Scopes, "admin"):
		return "", Session{}, Denied("global administrator tokens cannot open browser sessions: sign in with a personal user token (stateforensics token create --subject <user>) or through your identity provider")
	case p.Kind == "service":
		return "", Session{}, Denied("service principals cannot open browser sessions")
	case p.Impersonated:
		return "", Session{}, Denied("an impersonation token cannot open browser sessions")
	}
	projects := slices.Clone(req.Projects)
	if len(p.Projects) > 0 {
		if len(projects) == 0 {
			projects = slices.Clone(p.Projects)
		}
		for _, pr := range projects {
			if !slices.Contains(p.Projects, pr) {
				return "", Session{}, Denied("cannot open a session for project %q beyond the calling token", pr)
			}
		}
	}
	ttl := s.Cfg.SessionTTL
	if !p.ExpiresAt.IsZero() {
		left := time.Until(p.ExpiresAt) - time.Second
		if left <= 0 {
			return "", Session{}, auth.ErrUnauthenticated
		}
		ttl = min(ttl, left)
	}
	secret, t, err := auth.Mint(ctx, s.Store, auth.TokenSpec{Subject: p.Subject, Scopes: slices.Clone(p.Scopes), Projects: projects, Sources: slices.Clone(p.Sources),
		TTL: ttl, ParentID: p.TokenID, Kind: auth.KindSession, Origin: p.Via})
	if err != nil {
		return "", Session{}, err
	}
	s.audit(ctx, storage.GlobalProject, "session.create", t.ID, map[string]any{"subject": p.Subject, "origin": p.Via, "projects": projects, "expires_at": t.ExpiresAt})
	return secret, Session{ID: t.ID, Subject: t.Subject, Projects: t.Projects, Origin: p.Via, ExpiresAt: t.ExpiresAt, CSRFToken: auth.CSRFToken(secret)}, nil
}

// EndSession revokes the caller's browser session (sign-out).
func (s *Service) EndSession(ctx context.Context) error {
	p := auth.From(ctx)
	if p == nil {
		return auth.ErrUnauthenticated
	}
	if p.Via != auth.ViaSession {
		return Invalid("no browser session: revoke API tokens with POST /v1/tokens/{id}/revoke")
	}
	if _, err := auth.Revoke(ctx, s.Store, p.TokenID, p.Subject, s.Now()); err != nil {
		return err
	}
	s.audit(ctx, storage.GlobalProject, "session.end", p.TokenID, map[string]string{"subject": p.Subject})
	return nil
}

// ---------------------------------------------------------------- project policy

// PolicyView is the project policy plus what the deployment makes of it.
type PolicyView struct {
	domain.ProjectPolicy
	DeploymentAllowsSelfApproval bool `json:"deployment_allows_self_approval"`
	// EffectiveSelfApproval is true only when both the policy and the deployment allow it.
	EffectiveSelfApproval bool `json:"effective_self_approval"`
}

// PolicyUpdate replaces the project policy. ExpectedVersion must name the version in force
// (optimistic concurrency); both booleans are required so an omitted field never silently
// flips a setting.
type PolicyUpdate struct {
	ExpectedVersion   int                      `json:"expected_version"`
	AllowSelfApproval *bool                    `json:"allow_self_approval"`
	ExportAllowed     *bool                    `json:"export_allowed"`
	RoleOverrides     map[domain.Role][]string `json:"role_overrides,omitempty"`
}

func (s *Service) policy(ctx context.Context, project string) (domain.ProjectPolicy, error) {
	return auth.EffectivePolicy(ctx, s.Store, project)
}

func (s *Service) policyView(pol domain.ProjectPolicy) PolicyView {
	return PolicyView{ProjectPolicy: pol, DeploymentAllowsSelfApproval: s.Cfg.AllowSelfApproval, EffectiveSelfApproval: pol.AllowSelfApproval && s.Cfg.AllowSelfApproval}
}

// selfApproval reports whether an author may approve their own work in the project now.
func (s *Service) selfApproval(ctx context.Context, project string) (bool, domain.ProjectPolicy, error) {
	pol, err := s.policy(ctx, project)
	if err != nil {
		return false, pol, err
	}
	return pol.AllowSelfApproval && s.Cfg.AllowSelfApproval, pol, nil
}

// GetPolicy returns the policy in force (version 0 is the implicit default).
func (s *Service) GetPolicy(ctx context.Context, project string) (PolicyView, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return PolicyView{}, err
	}
	pol, err := s.policy(ctx, project)
	if err != nil {
		return PolicyView{}, err
	}
	return s.policyView(pol), nil
}

// GetPolicyVersion returns a stored policy version (approvals name the version they were
// made under). Version 0 is the default policy.
func (s *Service) GetPolicyVersion(ctx context.Context, project string, version int) (domain.ProjectPolicy, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return domain.ProjectPolicy{}, err
	}
	if version == 0 {
		return auth.DefaultPolicy(project), nil
	}
	var pol domain.ProjectPolicy
	return pol, s.Store.Get(ctx, auth.KPolicy, project, auth.PolicyVersionID(version), &pol)
}

// SetPolicy stores a new policy version. Owners only; the change is audited with the old
// and new hash, and plan approvals made under the previous policy become stale.
func (s *Service) SetPolicy(ctx context.Context, project string, upd PolicyUpdate) (PolicyView, error) {
	p, err := s.authorize(ctx, project, auth.ProjectPolicy)
	if err != nil {
		return PolicyView{}, err
	}
	if upd.AllowSelfApproval == nil || upd.ExportAllowed == nil {
		return PolicyView{}, &Error{Code: CodeInvalidInput, Status: 400, Message: "allow_self_approval and export_allowed are required",
			Fields: map[string]string{"allow_self_approval": "required", "export_allowed": "required"}}
	}
	next, err := auth.NormalizePolicy(domain.ProjectPolicy{ProjectID: project, AllowSelfApproval: *upd.AllowSelfApproval, ExportAllowed: *upd.ExportAllowed, RoleOverrides: upd.RoleOverrides})
	if err != nil {
		return PolicyView{}, Invalid("%v", err)
	}
	var stored domain.ProjectPolicy
	changed := false
	apply := func(cur domain.ProjectPolicy) (domain.ProjectPolicy, error) {
		if cur.Version != upd.ExpectedVersion {
			return cur, Conflict("the policy changed (now version %d); reload it and retry", cur.Version)
		}
		if cur.Hash == next.Hash {
			return cur, nil
		}
		n := next
		n.Version, n.PreviousHash, n.UpdatedBy, n.UpdatedAt = cur.Version+1, cur.Hash, p.Subject, s.Now()
		changed = true
		return n, nil
	}
	err = s.Store.Update(ctx, auth.KPolicy, project, auth.PolicyCurrentID, &stored, func() error {
		n, err := apply(stored)
		stored = n
		return err
	})
	if errors.Is(err, storage.ErrNotFound) {
		var n domain.ProjectPolicy
		if n, err = apply(auth.DefaultPolicy(project)); err == nil {
			stored = n
			if changed {
				if err = s.Store.Create(ctx, auth.KPolicy, project, auth.PolicyCurrentID, stored); errors.Is(err, storage.ErrConflict) {
					err = Conflict("the policy changed concurrently; reload it and retry")
				}
			}
		}
	}
	if err != nil {
		return PolicyView{}, err
	}
	if changed {
		if err := s.Store.Put(ctx, auth.KPolicy, project, auth.PolicyVersionID(stored.Version), stored); err != nil {
			return PolicyView{}, err
		}
		s.audit(ctx, project, "policy.update", auth.PolicyVersionID(stored.Version), map[string]any{"version": stored.Version, "hash": stored.Hash, "previous_hash": stored.PreviousHash,
			"allow_self_approval": stored.AllowSelfApproval, "export_allowed": stored.ExportAllowed, "role_overrides": stored.RoleOverrides})
	}
	return s.policyView(stored), nil
}

// ---------------------------------------------------------------- break-glass

// BreakGlassRequest asks for an emergency, expiring membership.
type BreakGlassRequest struct {
	Role     domain.Role `json:"role"`
	Reason   string      `json:"reason"`
	TTLHours int         `json:"ttl_hours"`
}

// BreakGlass gives a global administrator an explicit, expiring membership of a project it
// does not belong to (auditor to inspect, owner to recover a project without a reachable
// owner). Administrators have no implicit project access: this is the only way in. It is
// refused to sessions (browsers never hold admin credentials), needs a reason, lasts at most
// 24 hours, never counts as "another owner" for last-owner protection, and is recorded in the
// project's own audit trail as member.add.breakglass, where the owners see it.
func (s *Service) BreakGlass(ctx context.Context, project string, req BreakGlassRequest) (domain.Membership, error) {
	p := auth.From(ctx)
	if p == nil {
		return domain.Membership{}, auth.ErrUnauthenticated
	}
	if !p.Admin || p.Via == auth.ViaSession {
		return domain.Membership{}, Denied("break-glass access needs a global administrator token")
	}
	if req.Role != domain.RoleAuditor && req.Role != domain.RoleOwner {
		return domain.Membership{}, Invalid("break-glass role must be auditor or owner")
	}
	reason := strings.TrimSpace(req.Reason)
	if len(reason) < 10 || len(reason) > 500 {
		return domain.Membership{}, Invalid("a reason of 10..500 characters is required")
	}
	if req.TTLHours <= 0 {
		req.TTLHours = 4
	}
	if req.TTLHours > 24 {
		return domain.Membership{}, Invalid("ttl_hours must be 1..24")
	}
	var pr domain.Project
	if err := s.Store.Get(ctx, storage.KProject, project, project, &pr); err != nil {
		return domain.Membership{}, err
	}
	exp := s.Now().Add(time.Duration(req.TTLHours) * time.Hour)
	m := domain.Membership{ProjectID: project, Subject: p.Subject, Role: req.Role, CreatedAt: s.Now(), GrantedBy: p.Subject, ExpiresAt: &exp, BreakGlass: true, Reason: reason}
	err := s.withMembershipLock(ctx, project, func() error {
		if _, err := s.Authz.Membership(ctx, p, project); err == nil {
			return Conflict("already a member of this project")
		} else if !errors.Is(err, storage.ErrNotFound) {
			return err
		}
		return auth.PutMembership(ctx, s.Store, m)
	})
	if err != nil {
		return domain.Membership{}, err
	}
	_ = s.indexMember(ctx, p.Subject, project, true)
	s.audit(ctx, project, "member.add.breakglass", p.Subject, map[string]any{"role": req.Role, "reason": reason, "expires_at": exp})
	return m, nil
}

// ---------------------------------------------------------------- operator views

// opsProjects returns the projects whose operational state the caller may see, or nil for
// all of them (a global administrator's deployment-wide view, from the CLI or API). With
// project set, only that project, which needs ops.read there (administrators: any project).
func (s *Service) opsProjects(ctx context.Context, project string) ([]string, error) {
	p := auth.From(ctx)
	if p == nil {
		return nil, auth.ErrUnauthenticated
	}
	global := p.Admin && p.Via != auth.ViaSession
	if project != "" {
		if !global {
			if _, err := s.authorize(ctx, project, auth.OpsRead); err != nil {
				return nil, err
			}
		}
		return []string{project}, nil
	}
	if !global {
		return nil, Denied("the deployment-wide operations view needs a global administrator; project operators pass ?project=<id>")
	}
	return nil, nil
}

// ConnectorHealth lists source state, completeness and last error of one project for a
// caller holding ops.read there, or of every project for a global administrator.
func (s *Service) ConnectorHealth(ctx context.Context, project string) ([]map[string]any, error) {
	projects, err := s.opsProjects(ctx, project)
	if err != nil {
		return nil, err
	}
	var all []domain.Source
	if projects == nil {
		err = listAll(ctx, s.Store, storage.KSource, "*", nil, &all)
	} else {
		for _, pr := range projects {
			var part []domain.Source
			if err = listAll(ctx, s.Store, storage.KSource, pr, nil, &part); err != nil {
				break
			}
			all = append(all, part...)
		}
	}
	if err != nil {
		return nil, err
	}
	p := auth.From(ctx)
	out := []map[string]any{}
	// The text of a last error is shown to a global administrator (the deployment view) and to
	// evidence readers of the project; operators get its stable code and correlation reference.
	evidence := map[string]bool{}
	for _, x := range all {
		if len(p.Sources) > 0 && !slices.Contains(p.Sources, x.ID) {
			continue
		}
		full, ok := evidence[x.ProjectID]
		if !ok {
			full = p.Admin || s.Authz.Authorize(ctx, p, x.ProjectID, auth.EvidenceRead) == nil
			evidence[x.ProjectID] = full
		}
		lastErr := x.LastError
		if !full {
			lastErr = sanitizedSourceError(x)
		}
		out = append(out, map[string]any{"project": x.ProjectID, "source": x.Spec.SourceID, "source_id": x.ID, "adapter": x.Spec.Adapter, "state": x.State,
			"completeness": x.Completeness, "last_error": lastErr, "last_error_code": x.LastErrorCode, "last_error_ref": x.LastErrorRef, "updated_at": x.UpdatedAt})
	}
	return out, nil
}

// WorkerPools reports queue depth by job state for one project (ops.read there) or the
// whole deployment (global administrator).
func (s *Service) WorkerPools(ctx context.Context, project string) (map[string]any, error) {
	projects, err := s.opsProjects(ctx, project)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, st := range []string{domain.JobQueued, domain.JobRunning, domain.JobBlocked, domain.JobFailed} {
		var jobs []domain.Job
		if err := listAll(ctx, s.Store, storage.KJob, storage.GlobalProject, map[string]any{"state": st}, &jobs); err != nil {
			return nil, err
		}
		n := 0
		for _, j := range jobs {
			if projects == nil || slices.Contains(projects, j.ProjectID) {
				n++
			}
		}
		counts[st] = n
	}
	scope := "projects"
	if projects == nil {
		scope = "deployment"
	}
	return map[string]any{"scope": scope, "projects": projects, "pools": []map[string]any{{"name": "default", "queue": counts}}}, nil
}

// sourceAllowed reports whether the caller may touch source id: always, unless its token is
// restricted to other sources (a connector-scoped principal). Calls without a principal are
// internal and allowed.
func sourceAllowed(ctx context.Context, id string) bool {
	p := auth.From(ctx)
	return p == nil || len(p.Sources) == 0 || slices.Contains(p.Sources, id)
}

// visibleSource reports not found unless source id exists in the project and the caller's
// token is not restricted to other sources: a source sub-resource (gaps, checkpoints,
// batches, quarantine) of an unknown or foreign source is indistinguishable from a missing one.
func (s *Service) visibleSource(ctx context.Context, project, id string) error {
	if !sourceAllowed(ctx, id) {
		return storage.ErrNotFound
	}
	var src domain.Source
	return s.Store.Get(ctx, storage.KSource, project, id, &src)
}
