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
	Admin    bool     `json:"admin"`
	TokenID  string   `json:"token_id,omitempty"`
	// ExpiresAt is the authenticating token's expiry (zero for sessions without one); tokens
	// minted by this principal never outlive it.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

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
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", domain.APIToken{}, err
	}
	tok := "sf_" + hex.EncodeToString(b)
	t := domain.APIToken{ID: domain.NewID("tok"), Subject: subject, Hash: HashToken(tok), Scopes: scopes, Projects: projects, ExpiresAt: time.Now().Add(ttl).UTC(), CreatedAt: time.Now().UTC()}
	return tok, t, st.Create(ctx, storage.KToken, storage.GlobalProject, t.ID, t)
}

// Authenticate resolves a bearer token to a principal.
func Authenticate(ctx context.Context, st storage.Store, bearer string) (*Principal, error) {
	if !strings.HasPrefix(bearer, "sf_") {
		return nil, ErrUnauthenticated
	}
	var toks []domain.APIToken
	if _, err := st.List(ctx, storage.KToken, storage.GlobalProject, storage.ListQuery{Where: map[string]any{"hash": HashToken(bearer)}, Limit: 2}, &toks); err != nil {
		return nil, err
	}
	if len(toks) != 1 || toks[0].Revoked || time.Now().After(toks[0].ExpiresAt) {
		return nil, ErrUnauthenticated
	}
	t := toks[0]
	kind := "user"
	if strings.HasPrefix(t.Subject, "svc:") {
		kind = "service"
	}
	return &Principal{Subject: t.Subject, Kind: kind, Scopes: t.Scopes, Projects: t.Projects, Admin: slices.Contains(t.Scopes, "admin"), TokenID: t.ID, ExpiresAt: t.ExpiresAt}, nil
}

func RevokeToken(ctx context.Context, st storage.Store, id string) error {
	var t domain.APIToken
	return st.Update(ctx, storage.KToken, storage.GlobalProject, id, &t, func() error { t.Revoked = true; return nil })
}

// Action is a project-scoped permission.
type Action string

const (
	ProjectRead     Action = "project.read"
	ProjectAdmin    Action = "project.admin"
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

// Role → allowed actions. Operator manages ingestion but is not an evidence reader (§3).
var roleMatrix = map[domain.Role][]Action{
	domain.RoleOwner:     {ProjectRead, ProjectAdmin, SourceWrite, SourceApprove, SourceIngest, EvidenceRead, RulesWrite, RulesApprove, ReconcileRun, MatchReview, Investigate, PlanCreate, PlanApprove, LabRehearse, BundleExport, VerifyCurrent, ScheduleWrite, ScheduleApprove, AuditRead, OpsRead, OpsWrite, RawRead},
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

func RoleAllows(r domain.Role, a Action) bool { return slices.Contains(roleMatrix[r], a) }

type Authorizer struct {
	Store storage.Store
}

func membershipID(project, subject string) string { return project + ":" + subject }

func (az Authorizer) Role(ctx context.Context, p *Principal, project string) (domain.Role, error) {
	var m domain.Membership
	if err := az.Store.Get(ctx, storage.KMembership, project, membershipID(project, p.Subject), &m); err != nil {
		return "", err
	}
	return m.Role, nil
}

// Authorize enforces membership, role and token scopes. Non-members get ErrNotFound.
func (az Authorizer) Authorize(ctx context.Context, p *Principal, project string, a Action) error {
	if p == nil {
		return ErrUnauthenticated
	}
	if len(p.Projects) > 0 && !slices.Contains(p.Projects, project) {
		return ErrNotFound
	}
	role, err := az.Role(ctx, p, project)
	if errors.Is(err, storage.ErrNotFound) {
		if p.Admin && (a == ProjectRead || a == ProjectAdmin || a == OpsRead) {
			return nil
		}
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !RoleAllows(role, a) {
		return ErrForbidden
	}
	if p.Kind == "service" || len(p.Scopes) > 0 {
		need, ok := scopeFor[a]
		if !ok {
			need = "write"
		}
		if !slices.Contains(p.Scopes, need) && !slices.Contains(p.Scopes, "admin") && !(need == "read" && slices.Contains(p.Scopes, "write")) {
			return ErrForbidden
		}
	}
	return nil
}

func AddMember(ctx context.Context, st storage.Store, project, subject string, role domain.Role) error {
	m := domain.Membership{ProjectID: project, Subject: subject, Role: role, CreatedAt: time.Now().UTC()}
	return st.Put(ctx, storage.KMembership, project, membershipID(project, subject), m)
}

func RemoveMember(ctx context.Context, st storage.Store, project, subject string) error {
	return st.Delete(ctx, storage.KMembership, project, membershipID(project, subject))
}
