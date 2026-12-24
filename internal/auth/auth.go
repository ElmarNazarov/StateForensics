// Package auth authenticates principals (API tokens locally, OIDC for team profiles) and
// authorizes project-scoped actions (spec §3 actors, §17.3 roles, SF-FR-01).
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

var (
	ErrUnauthenticated = errors.New("unauthenticated")
	// ErrForbidden is returned when the principal is a member but lacks the role/scope.
	ErrForbidden = errors.New("forbidden")
	// ErrNotFound hides the existence of projects/objects the principal cannot see.
	ErrNotFound = storage.ErrNotFound
)

type Principal struct {
	Subject string   `json:"subject"`
	Kind    string   `json:"kind"` // user | service
	Scopes  []string `json:"scopes"`
	// Projects restricts a service token to listed projects (empty = memberships decide).
	Projects []string `json:"projects,omitempty"`
	// Sources restricts a token to listed source ids (a connector-scoped principal): it may
	// only read the project and ingest those sources.
	Sources []string `json:"sources,omitempty"`
	// Admin is the global administrator flag (scope "admin"). It grants deployment-level
	// operations only, never implicit access to a project's data (see BreakGlass).
	Admin   bool   `json:"admin"`
	TokenID string `json:"token_id,omitempty"`
	// ExpiresAt is the authenticating credential's expiry (API token, session or OIDC token);
	// tokens and sessions minted by this principal never outlive it.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// Via is how the principal authenticated: token (sf_ bearer), oidc (bearer JWT) or
	// session (browser cookie).
	Via string `json:"via,omitempty"`
	// Impersonated marks a token a global administrator issued for a human subject that holds
	// project memberships (break-glass impersonation: reasoned, at most 24 hours, audited in
	// the subject's projects). It never reads evidence, exports, approves or changes policy,
	// and it cannot mint further tokens or sessions.
	Impersonated bool `json:"impersonated,omitempty"`
}

// Authentication channels recorded in Principal.Via.
const (
	ViaToken   = "token"
	ViaOIDC    = "oidc"
	ViaSession = "session"
)

// Token kinds (domain.APIToken.Kind).
const (
	KindAPIToken = ""
	KindSession  = "session"
)

// Secret prefixes: API tokens are bearer credentials; session secrets travel only in an
// HttpOnly cookie and are never accepted as a bearer token.
const (
	TokenPrefix   = "sf_"
	SessionPrefix = "sfs_"
)

type ctxKey struct{}

func With(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

func From(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}

func HashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// IssueToken creates a random API token; only its hash is stored.
func IssueToken(ctx context.Context, st storage.Store, subject string, scopes, projects []string, ttl time.Duration) (string, domain.APIToken, error) {
	return Mint(ctx, st, TokenSpec{Subject: subject, Scopes: scopes, Projects: projects, TTL: ttl})
}

// TokenSpec describes a credential to mint: an API token (Kind "") or a browser session.
type TokenSpec struct {
	Subject  string
	Scopes   []string
	Projects []string
	Sources  []string
	TTL      time.Duration
	// ParentID is the token the minting principal authenticated with (revocation cascades).
	ParentID string
	// IssuedWith records the administrator token that issued a token for another subject.
	IssuedWith string
	Kind       string
	Origin     string
	// Impersonation marks a break-glass token issued by an administrator for a human member.
	Impersonation bool
	Reason        string
}

// Mint creates a random secret for spec and stores only its hash.
func Mint(ctx context.Context, st storage.Store, spec TokenSpec) (string, domain.APIToken, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", domain.APIToken{}, err
	}
	prefix, idp := TokenPrefix, "tok"
	if spec.Kind == KindSession {
		prefix, idp = SessionPrefix, "ses"
	}
	tok := prefix + hex.EncodeToString(b)
	now := time.Now().UTC()
	t := domain.APIToken{ID: domain.NewID(idp), Subject: spec.Subject, Hash: HashToken(tok), Scopes: spec.Scopes, Projects: spec.Projects, Sources: spec.Sources,
		ExpiresAt: now.Add(spec.TTL), CreatedAt: now, Kind: spec.Kind, ParentID: spec.ParentID, IssuedWith: spec.IssuedWith, Origin: spec.Origin,
		Impersonation: spec.Impersonation, Reason: spec.Reason}
	return tok, t, st.Create(ctx, storage.KToken, storage.GlobalProject, t.ID, t)
}

// Authenticate resolves a bearer API token to a principal. Session secrets are refused.
func Authenticate(ctx context.Context, st storage.Store, bearer string) (*Principal, error) {
	if !strings.HasPrefix(bearer, TokenPrefix) {
		return nil, ErrUnauthenticated
	}
	t, err := lookup(ctx, st, bearer, KindAPIToken)
	if err != nil {
		return nil, err
	}
	kind := "user"
	if strings.HasPrefix(t.Subject, "svc:") {
		kind = "service"
	}
	return &Principal{Subject: t.Subject, Kind: kind, Scopes: t.Scopes, Projects: t.Projects, Sources: t.Sources, Admin: slices.Contains(t.Scopes, "admin"), TokenID: t.ID,
		ExpiresAt: t.ExpiresAt, Via: ViaToken, Impersonated: t.Impersonation}, nil
}

// AuthenticateSession resolves a browser session secret (cookie) to a principal. A session is
// never a global administrator and never a service principal.
func AuthenticateSession(ctx context.Context, st storage.Store, secret string) (*Principal, error) {
	if !strings.HasPrefix(secret, SessionPrefix) {
		return nil, ErrUnauthenticated
	}
	t, err := lookup(ctx, st, secret, KindSession)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(t.Subject, "svc:") {
		return nil, ErrUnauthenticated
	}
	scopes := slices.DeleteFunc(slices.Clone(t.Scopes), func(s string) bool { return s == "admin" })
	return &Principal{Subject: t.Subject, Kind: "user", Scopes: scopes, Projects: t.Projects, Sources: t.Sources, TokenID: t.ID, ExpiresAt: t.ExpiresAt, Via: ViaSession}, nil
}

// lookup finds a live credential of the given kind by secret: not revoked, not expired, and
// no ancestor it was minted with revoked.
func lookup(ctx context.Context, st storage.Store, secret, kind string) (domain.APIToken, error) {
	var toks []domain.APIToken
	if _, err := st.List(ctx, storage.KToken, storage.GlobalProject, storage.ListQuery{Where: map[string]any{"hash": HashToken(secret)}, Limit: 2}, &toks); err != nil {
		return domain.APIToken{}, err
	}
	if len(toks) != 1 || toks[0].Kind != kind || toks[0].Revoked || time.Now().After(toks[0].ExpiresAt) {
		return domain.APIToken{}, ErrUnauthenticated
	}
	if !ancestorsLive(ctx, st, toks[0].ParentID) {
		return domain.APIToken{}, ErrUnauthenticated
	}
	return toks[0], nil
}

// maxTokenChain bounds the parent walk; deeper chains are refused (fail closed).
const maxTokenChain = 16

func ancestorsLive(ctx context.Context, st storage.Store, parent string) bool {
	for i := 0; parent != ""; i++ {
		if i >= maxTokenChain {
			return false
		}
		var p domain.APIToken
		if err := st.Get(ctx, storage.KToken, storage.GlobalProject, parent, &p); err != nil || p.Revoked {
			return false
		}
		parent = p.ParentID
	}
	return true
}

// RevokeToken revokes a token or session and every credential minted with it. Revoking an
// already revoked token is a no-op (idempotent). It returns the ids it revoked.
func RevokeToken(ctx context.Context, st storage.Store, id string) error {
	_, err := Revoke(ctx, st, id, "", time.Now().UTC())
	return err
}

// Revoke is RevokeToken recording who revoked and when; it returns the ids newly revoked.
func Revoke(ctx context.Context, st storage.Store, id, by string, at time.Time) ([]string, error) {
	var out []string
	queue := []string{id}
	seen := map[string]bool{}
	for len(queue) > 0 && len(seen) < 10000 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		var t domain.APIToken
		changed := false
		err := st.Update(ctx, storage.KToken, storage.GlobalProject, cur, &t, func() error {
			if !t.Revoked {
				t.Revoked, t.RevokedAt, t.RevokedBy, changed = true, &at, by, true
			}
			return nil
		})
		if err != nil {
			if cur == id {
				return out, err
			}
			continue
		}
		if changed {
			out = append(out, cur)
		}
		var kids []domain.APIToken
		if _, err := st.List(ctx, storage.KToken, storage.GlobalProject, storage.ListQuery{Where: map[string]any{"parent_id": cur}, Limit: 10000}, &kids); err != nil {
			return out, err
		}
		for _, k := range kids {
			queue = append(queue, k.ID)
		}
	}
	return out, nil
}

// Action is a project-scoped permission.
type Action string

const (
	ProjectRead  Action = "project.read"
	ProjectAdmin Action = "project.admin"
	// ProjectPolicy is held by owners only and can never be granted to another role: project
	// policy, cloud AI egress, project deletion and owner/administrator/reviewer grants.
	ProjectPolicy   Action = "project.policy"
	SourceWrite     Action = "source.write"
	SourceApprove   Action = "source.approve"
	SourceIngest    Action = "source.ingest"
	EvidenceRead    Action = "evidence.read"
	RulesWrite      Action = "rules.write"
	RulesApprove    Action = "rules.approve"
	ReconcileRun    Action = "reconcile.run"
	MatchReview     Action = "match.review"
	Investigate     Action = "investigate"
	PlanCreate      Action = "plan.create"
	PlanApprove     Action = "plan.approve"
	LabRehearse     Action = "lab.rehearse"
	BundleExport    Action = "bundle.export"
	VerifyCurrent   Action = "verify.current"
	ScheduleWrite   Action = "schedule.write"
	ScheduleApprove Action = "schedule.approve"
	AuditRead       Action = "audit.read"
	OpsRead         Action = "ops.read"
	OpsWrite        Action = "ops.write"
	// RawRead reads restricted raw input kept in the quarantine buffer (owner only, audited).
	RawRead Action = "evidence.raw.read"
)

// AllActions lists every project action (policy validation, documentation).
var AllActions = []Action{ProjectRead, ProjectAdmin, ProjectPolicy, SourceWrite, SourceApprove, SourceIngest, EvidenceRead, RulesWrite, RulesApprove, ReconcileRun,
	MatchReview, Investigate, PlanCreate, PlanApprove, LabRehearse, BundleExport, VerifyCurrent, ScheduleWrite, ScheduleApprove, AuditRead, OpsRead, OpsWrite, RawRead}

// Role → default actions. Operator manages ingestion but is not an evidence reader (§3).
var roleMatrix = map[domain.Role][]Action{
	domain.RoleOwner:     {ProjectRead, ProjectAdmin, ProjectPolicy, SourceWrite, SourceApprove, SourceIngest, EvidenceRead, RulesWrite, RulesApprove, ReconcileRun, MatchReview, Investigate, PlanCreate, PlanApprove, LabRehearse, BundleExport, VerifyCurrent, ScheduleWrite, ScheduleApprove, AuditRead, OpsRead, OpsWrite, RawRead},
	domain.RoleAdmin:     {ProjectRead, ProjectAdmin, SourceWrite, SourceApprove, SourceIngest, EvidenceRead, RulesWrite, ReconcileRun, Investigate, PlanCreate, LabRehearse, BundleExport, VerifyCurrent, ScheduleWrite, AuditRead, OpsRead, OpsWrite},
	domain.RoleReviewer:  {ProjectRead, EvidenceRead, RulesApprove, MatchReview, Investigate, PlanApprove, BundleExport, VerifyCurrent, ScheduleApprove, AuditRead},
	domain.RoleDeveloper: {ProjectRead, SourceWrite, EvidenceRead, RulesWrite, ReconcileRun, Investigate, PlanCreate, LabRehearse, BundleExport, VerifyCurrent, ScheduleWrite},
	domain.RoleOperator:  {ProjectRead, SourceIngest, ReconcileRun, LabRehearse, VerifyCurrent, OpsRead, OpsWrite},
	domain.RoleAuditor:   {ProjectRead, EvidenceRead, AuditRead},
	domain.RoleService:   {ProjectRead, EvidenceRead, SourceIngest, ReconcileRun, Investigate, PlanCreate, LabRehearse, BundleExport, VerifyCurrent},
}

// Scope required for service principals per action (least privilege for tokens/MCP).
var scopeFor = map[Action]string{
	ProjectRead: "read", EvidenceRead: "read", AuditRead: "read", OpsRead: "read",
	SourceIngest: "ingest", ReconcileRun: "reconcile", Investigate: "reconcile",
	PlanCreate: "lab", LabRehearse: "lab", VerifyCurrent: "lab", BundleExport: "export",
}

// sourceScopedActions are the only actions a source-restricted principal may perform; the
// service additionally checks that the source is one of its sources.
var sourceScopedActions = []Action{ProjectRead, SourceIngest}

// RoleAllows reports whether a role allows an action under the default policy.
func RoleAllows(r domain.Role, a Action) bool { return slices.Contains(roleMatrix[r], a) }

// ScopeAllows reports whether a scope-limited principal's scopes cover an action ("write"
// implies "read"; "admin" covers everything).
func ScopeAllows(scopes []string, a Action) bool {
	need, ok := scopeFor[a]
	if !ok {
		need = "write"
	}
	return slices.Contains(scopes, need) || slices.Contains(scopes, "admin") || (need == "read" && slices.Contains(scopes, "write"))
}

type Authorizer struct {
	Store storage.Store
	// Now is the clock for membership expiry (defaults to time.Now).
	Now func() time.Time
}

func (az Authorizer) now() time.Time {
	if az.Now != nil {
		return az.Now()
	}
	return time.Now()
}

func membershipID(project, subject string) string { return project + ":" + subject }

// Membership returns the principal's live membership; an expired temporary (break-glass)
// membership is reported as not found.
func (az Authorizer) Membership(ctx context.Context, p *Principal, project string) (domain.Membership, error) {
	var m domain.Membership
	if err := az.Store.Get(ctx, storage.KMembership, project, membershipID(project, p.Subject), &m); err != nil {
		return m, err
	}
	if m.ExpiresAt != nil && !az.now().Before(*m.ExpiresAt) {
		return domain.Membership{}, storage.ErrNotFound
	}
	return m, nil
}

func (az Authorizer) Role(ctx context.Context, p *Principal, project string) (domain.Role, error) {
	m, err := az.Membership(ctx, p, project)
	if err != nil {
		return "", err
	}
	return m.Role, nil
}

// Authorize enforces membership, role (under the project policy) and token scopes.
// Non-members get ErrNotFound. A global administrator is no exception: administrators reach
// a project's data only through an explicit, audited, expiring break-glass membership.
func (az Authorizer) Authorize(ctx context.Context, p *Principal, project string, a Action) error {
	if p == nil {
		return ErrUnauthenticated
	}
	if len(p.Projects) > 0 && !slices.Contains(p.Projects, project) {
		return ErrNotFound
	}
	role, err := az.Role(ctx, p, project)
	if errors.Is(err, storage.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	pol, err := EffectivePolicy(ctx, az.Store, project)
	if err != nil {
		return err
	}
	if !PolicyAllows(pol, role, a) {
		return ErrForbidden
	}
	if len(p.Sources) > 0 && !slices.Contains(sourceScopedActions, a) {
		return ErrForbidden
	}
	if (p.Kind == "service" || len(p.Scopes) > 0) && !ScopeAllows(p.Scopes, a) {
		return ErrForbidden
	}
	if p.Impersonated && slices.Contains(impersonationDenied, a) {
		return ErrForbidden
	}
	return nil
}

// impersonationDenied are the actions an administrator acting as another subject never gets:
// evidence and raw reads, exports and detokenization, approvals and reviews, and policy.
var impersonationDenied = []Action{EvidenceRead, RawRead, BundleExport, ProjectPolicy, SourceApprove, RulesApprove, PlanApprove, ScheduleApprove, MatchReview}

// Live re-checks the credential a principal authenticated with: an API token or session must
// still exist, be unrevoked, unexpired and have no revoked ancestor; any other credential
// must not have passed its expiry. Long-lived streams call it while they run, so a revoked
// or expired credential stops them as it stops a new request.
func Live(ctx context.Context, st storage.Store, p *Principal) bool {
	if p == nil {
		return false
	}
	if !p.ExpiresAt.IsZero() && !time.Now().Before(p.ExpiresAt) {
		return false
	}
	if p.TokenID == "" || (p.Via != ViaToken && p.Via != ViaSession) {
		return true
	}
	var t domain.APIToken
	if err := st.Get(ctx, storage.KToken, storage.GlobalProject, p.TokenID, &t); err != nil {
		return false
	}
	if t.Revoked || !time.Now().Before(t.ExpiresAt) {
		return false
	}
	return ancestorsLive(ctx, st, t.ParentID)
}

func AddMember(ctx context.Context, st storage.Store, project, subject string, role domain.Role) error {
	m := domain.Membership{ProjectID: project, Subject: subject, Role: role, CreatedAt: time.Now().UTC()}
	return st.Put(ctx, storage.KMembership, project, membershipID(project, subject), m)
}

// PutMembership stores a membership record as given (grants with metadata, break-glass).
func PutMembership(ctx context.Context, st storage.Store, m domain.Membership) error {
	return st.Put(ctx, storage.KMembership, m.ProjectID, membershipID(m.ProjectID, m.Subject), m)
}

func RemoveMember(ctx context.Context, st storage.Store, project, subject string) error {
	return st.Delete(ctx, storage.KMembership, project, membershipID(project, subject))
}
