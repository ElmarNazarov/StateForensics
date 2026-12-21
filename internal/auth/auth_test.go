package auth

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// SF-T-01: guessed project IDs denied, roles enforced, revocation effective.
func TestAuthorizationMatrix(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewFileStore("")
	az := Authorizer{Store: st}
	_ = AddMember(ctx, st, "p1", "ana", domain.RoleDeveloper)
	_ = AddMember(ctx, st, "p1", "ops", domain.RoleOperator)
	_ = AddMember(ctx, st, "p1", "rev", domain.RoleReviewer)
	ana := &Principal{Subject: "ana", Kind: "user"}
	if err := az.Authorize(ctx, ana, "p2", ProjectRead); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-member must get not found, got %v", err)
	}
	if err := az.Authorize(ctx, ana, "p1", EvidenceRead); err != nil {
		t.Fatal(err)
	}
	if err := az.Authorize(ctx, ana, "p1", RulesApprove); !errors.Is(err, ErrForbidden) {
		t.Fatal("developer cannot approve rules")
	}
	if err := az.Authorize(ctx, &Principal{Subject: "ops"}, "p1", EvidenceRead); !errors.Is(err, ErrForbidden) {
		t.Fatal("operator is not an automatic evidence reader")
	}
	if err := az.Authorize(ctx, &Principal{Subject: "rev"}, "p1", PlanApprove); err != nil {
		t.Fatal(err)
	}
	if err := az.Authorize(ctx, nil, "p1", ProjectRead); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("nil principal")
	}
}

func TestServiceTokenScopesAndRevocation(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewFileStore("")
	az := Authorizer{Store: st}
	_ = AddMember(ctx, st, "p1", "svc:mcp", domain.RoleService)
	tok, rec, err := IssueToken(ctx, st, "svc:mcp", []string{"read"}, []string{"p1"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Authenticate(ctx, st, tok)
	if err != nil || p.Kind != "service" {
		t.Fatalf("auth: %v %+v", err, p)
	}
	if err := az.Authorize(ctx, p, "p1", EvidenceRead); err != nil {
		t.Fatal(err)
	}
	if err := az.Authorize(ctx, p, "p1", LabRehearse); !errors.Is(err, ErrForbidden) {
		t.Fatal("read-only token cannot rehearse")
	}
	if err := az.Authorize(ctx, p, "p2", ProjectRead); !errors.Is(err, ErrNotFound) {
		t.Fatal("token restricted to p1")
	}
	_ = RevokeToken(ctx, st, rec.ID)
	if _, err := Authenticate(ctx, st, tok); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("revoked token must fail")
	}
	if _, err := Authenticate(ctx, st, "sf_guess"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("guessed token")
	}
}

// SF-T-01 / SF-NFR-15: revoking a token is effective at once and also revokes every token
// and session minted with it; revoking twice is a no-op.
func TestRevocationCascadesToMintedCredentials(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewFileStore("")
	parent, prec, err := IssueToken(ctx, st, "alice", nil, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	child, crec, err := Mint(ctx, st, TokenSpec{Subject: "alice", TTL: time.Hour, ParentID: prec.ID})
	if err != nil {
		t.Fatal(err)
	}
	grand, _, err := Mint(ctx, st, TokenSpec{Subject: "alice", TTL: time.Hour, ParentID: crec.ID})
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := Mint(ctx, st, TokenSpec{Subject: "alice", TTL: time.Hour, ParentID: prec.ID, Kind: KindSession})
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{parent, child, grand} {
		if _, err := Authenticate(ctx, st, tok); err != nil {
			t.Fatalf("live token refused: %v", err)
		}
	}
	if _, err := AuthenticateSession(ctx, st, sess); err != nil {
		t.Fatalf("live session refused: %v", err)
	}
	ids, err := Revoke(ctx, st, prec.ID, "alice", time.Now())
	if err != nil || len(ids) != 4 {
		t.Fatalf("revoke: %v %v", ids, err)
	}
	for _, tok := range []string{parent, child, grand} {
		if _, err := Authenticate(ctx, st, tok); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("revoked chain still authenticates: %v", err)
		}
	}
	if _, err := AuthenticateSession(ctx, st, sess); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("session minted with a revoked token still authenticates")
	}
	if ids, err := Revoke(ctx, st, prec.ID, "alice", time.Now()); err != nil || len(ids) != 0 {
		t.Fatalf("second revoke must be a no-op: %v %v", ids, err)
	}
	// A child whose revocation was missed (written after the cascade) is still refused,
	// because authentication walks the parent chain.
	late := domain.APIToken{ID: "tok_late", Subject: "alice", Hash: HashToken("sf_late"), ExpiresAt: time.Now().Add(time.Hour), ParentID: prec.ID}
	_ = st.Create(ctx, storage.KToken, storage.GlobalProject, late.ID, late)
	if _, err := Authenticate(ctx, st, "sf_late"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("child of a revoked token authenticates")
	}
}

// Session secrets travel only in an HttpOnly cookie: they are never accepted as a bearer
// token, API tokens are never accepted as a session, and a session is never admin.
func TestSessionAndBearerCredentialsAreSeparate(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewFileStore("")
	tok, rec, _ := IssueToken(ctx, st, "root", []string{"admin"}, nil, time.Hour)
	sess, _, _ := Mint(ctx, st, TokenSpec{Subject: "root", Scopes: []string{"admin", "read"}, TTL: time.Hour, ParentID: rec.ID, Kind: KindSession})
	if _, err := Authenticate(ctx, st, sess); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("session secret accepted as bearer")
	}
	if _, err := AuthenticateSession(ctx, st, tok); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("API token accepted as session")
	}
	p, err := AuthenticateSession(ctx, st, sess)
	if err != nil {
		t.Fatal(err)
	}
	if p.Admin || slices.Contains(p.Scopes, "admin") || p.Via != ViaSession {
		t.Fatalf("session principal must never be admin: %+v", p)
	}
}

// SF-FR-01 / SF-NFR-15: a global administrator gets no implicit access to a project; only a
// live (unexpired) membership counts.
func TestGlobalAdminHasNoImplicitProjectAccessAndExpiredGrantsNothing(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewFileStore("")
	now := time.Now()
	az := Authorizer{Store: st, Now: func() time.Time { return now }}
	_ = AddMember(ctx, st, "p1", "owner", domain.RoleOwner)
	root := &Principal{Subject: "root", Kind: "user", Scopes: []string{"admin"}, Admin: true}
	for _, a := range []Action{ProjectRead, ProjectAdmin, OpsRead, EvidenceRead, PlanApprove} {
		if err := az.Authorize(ctx, root, "p1", a); !errors.Is(err, ErrNotFound) {
			t.Fatalf("global admin got %s on a foreign project: %v", a, err)
		}
	}
	exp := now.Add(time.Hour)
	_ = PutMembership(ctx, st, domain.Membership{ProjectID: "p1", Subject: "root", Role: domain.RoleAuditor, BreakGlass: true, ExpiresAt: &exp})
	if err := az.Authorize(ctx, root, "p1", EvidenceRead); err != nil {
		t.Fatalf("break-glass membership: %v", err)
	}
	if err := az.Authorize(ctx, root, "p1", PlanApprove); !errors.Is(err, ErrForbidden) {
		t.Fatal("break-glass auditor cannot approve")
	}
	now = exp
	if err := az.Authorize(ctx, root, "p1", ProjectRead); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired membership still grants access: %v", err)
	}
}

// SF-FR-01: the project policy may change a role only within its bounds, never touches the
// owner, and never hands out the owner-only policy action.
func TestPolicyOverridesStayWithinBounds(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewFileStore("")
	az := Authorizer{Store: st}
	_ = AddMember(ctx, st, "p1", "ops", domain.RoleOperator)
	_ = AddMember(ctx, st, "p1", "dev", domain.RoleDeveloper)
	ops, dev := &Principal{Subject: "ops"}, &Principal{Subject: "dev"}
	if err := az.Authorize(ctx, ops, "p1", EvidenceRead); !errors.Is(err, ErrForbidden) {
		t.Fatal("operator reads evidence by default")
	}
	bad := []map[domain.Role][]string{
		{domain.RoleOwner: {"project.read"}},
		{domain.RoleDeveloper: {"plan.approve"}},
		{domain.RoleOperator: {"project.policy"}},
		{domain.RoleAdmin: {"rules.approve"}},
		{"superuser": {"project.read"}},
		{domain.RoleOperator: {"no.such.action"}},
	}
	for _, ov := range bad {
		if _, err := NormalizePolicy(domain.ProjectPolicy{ProjectID: "p1", RoleOverrides: ov}); !errors.Is(err, ErrPolicyBounds) {
			t.Errorf("override %v accepted: %v", ov, err)
		}
	}
	pol, err := NormalizePolicy(domain.ProjectPolicy{ProjectID: "p1", Version: 1, ExportAllowed: true, RoleOverrides: map[domain.Role][]string{
		domain.RoleOperator:  {"ops.read", "evidence.read", "project.read", "source.ingest", "evidence.read"},
		domain.RoleDeveloper: {"project.read", "evidence.read"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if pol.Hash == DefaultPolicy("p1").Hash || pol.Hash != PolicyHash(pol) {
		t.Fatal("policy hash must reflect the content")
	}
	if err := st.Put(ctx, KPolicy, "p1", PolicyCurrentID, pol); err != nil {
		t.Fatal(err)
	}
	if err := az.Authorize(ctx, ops, "p1", EvidenceRead); err != nil {
		t.Fatalf("owner-granted evidence read: %v", err)
	}
	if err := az.Authorize(ctx, ops, "p1", LabRehearse); !errors.Is(err, ErrForbidden) {
		t.Fatal("override replaces the role's actions")
	}
	if err := az.Authorize(ctx, dev, "p1", RulesWrite); !errors.Is(err, ErrForbidden) {
		t.Fatal("restricted developer still writes rules")
	}
}

// SF-FR-01 / SF-T-01: a source-restricted (connector) principal can only read the project
// and ingest; everything else is refused even when its role and scopes would allow it.
func TestSourceRestrictedPrincipalOnlyIngests(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewFileStore("")
	az := Authorizer{Store: st}
	_ = AddMember(ctx, st, "p1", "svc:erp-connector", domain.RoleService)
	p := &Principal{Subject: "svc:erp-connector", Kind: "service", Scopes: []string{"read", "ingest", "reconcile", "lab"}, Sources: []string{"src_erp"}}
	for _, a := range []Action{ProjectRead, SourceIngest} {
		if err := az.Authorize(ctx, p, "p1", a); err != nil {
			t.Fatalf("%s: %v", a, err)
		}
	}
	for _, a := range []Action{EvidenceRead, ReconcileRun, LabRehearse, PlanCreate} {
		if err := az.Authorize(ctx, p, "p1", a); !errors.Is(err, ErrForbidden) {
			t.Fatalf("source-restricted principal got %s: %v", a, err)
		}
	}
}
