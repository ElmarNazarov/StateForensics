package service_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// tokenCtx issues a real API token and returns it with a context authenticated by it.
func tokenCtx(t *testing.T, svc *service.Service, subject string, scopes, projects []string, ttl time.Duration) (string, domain.APIToken, context.Context) {
	t.Helper()
	tok, rec, err := auth.IssueToken(context.Background(), svc.Store, subject, scopes, projects, ttl)
	if err != nil {
		t.Fatal(err)
	}
	p, err := auth.Authenticate(context.Background(), svc.Store, tok)
	if err != nil {
		t.Fatal(err)
	}
	return tok, rec, auth.With(context.Background(), p)
}

func auditActions(t *testing.T, svc *service.Service, ctx context.Context, project string) []domain.AuditEvent {
	t.Helper()
	ev, err := svc.Audit(ctx, project, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func hasAction(ev []domain.AuditEvent, action string) bool {
	return slices.ContainsFunc(ev, func(e domain.AuditEvent) bool { return e.Action == action })
}

// SF-NFR-15 / SF-T-01: tokens can be listed (never their hashes) and revoked by their owner
// or a global administrator; revocation is immediate, cascades to tokens minted with the
// revoked one, is idempotent and audited; another subject's token is not found.
func TestTokensAreListedAndRevokedImmediately(t *testing.T) {
	svc, _ := newLiteSvc(t)
	ctx := context.Background()
	aliceTok, aliceRec, alice := tokenCtx(t, svc, "alice", nil, nil, time.Hour)
	_, bobRec, bob := tokenCtx(t, svc, "bob", nil, nil, time.Hour)
	childTok, child, err := svc.IssueToken(alice, "", []string{"read"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if child.ParentID != aliceRec.ID || child.Origin != auth.ViaToken {
		t.Fatalf("minted token not linked to its parent: %+v", child)
	}
	list := m(svc.ListTokens(alice, ""))
	if len(list) != 2 {
		t.Fatalf("alice sees %d tokens", len(list))
	}
	for _, x := range list {
		if x.Hash != "" || x.Subject != "alice" {
			t.Fatalf("token listing leaks a hash or another subject: %+v", x)
		}
	}
	if _, err := svc.ListTokens(alice, "bob"); code(err) != service.CodePolicyDenied {
		t.Fatalf("listing another subject's tokens: %v", err)
	}
	if _, err := svc.RevokeToken(bob, aliceRec.ID); code(err) != service.CodeNotFound {
		t.Fatalf("revoking another subject's token must look like not found: %v", err)
	}
	if _, err := svc.RevokeToken(alice, "tok_doesnotexist"); code(err) != service.CodeNotFound {
		t.Fatalf("unknown token: %v", err)
	}
	got := m(svc.RevokeToken(alice, aliceRec.ID))
	if got.RevokedAt == nil || got.RevokedBy != "alice" || got.Hash != "" {
		t.Fatalf("revoked token: %+v", got)
	}
	for _, tok := range []string{aliceTok, childTok} {
		if _, err := auth.Authenticate(ctx, svc.Store, tok); err == nil {
			t.Fatal("a revoked token (or one minted with it) still authenticates")
		}
	}
	m(svc.RevokeToken(alice, aliceRec.ID)) // idempotent
	root := asTok(auth.Principal{Subject: "root", Kind: "user", Scopes: []string{"admin"}, Admin: true})
	all := m(svc.ListTokens(root, "*"))
	if len(all) < 3 {
		t.Fatalf("admin listing: %d", len(all))
	}
	m(svc.RevokeToken(root, bobRec.ID))
	if _, err := svc.ListProjects(bob); err != nil {
		t.Fatalf("context principal is unaffected; authentication is what fails: %v", err)
	}
	var revokes int
	ev, _ := svc.Store.ListAudit(ctx, storage.GlobalProject, 0, 0)
	for _, e := range ev {
		if e.Action == "token.revoke" {
			revokes++
		}
	}
	if revokes != 2 {
		t.Fatalf("token.revoke audit events = %d, want 2 (the idempotent repeat is not re-audited)", revokes)
	}
}

// SF-FR-39 / SF-NFR-15 / §17.2: a browser session is exchanged from a personal token or an
// OIDC sign-in, never from a global administrator or service token; it is short-lived, never
// outlives its parent credential, can be narrowed to projects, and dies with the parent.
func TestBrowserSessionsAreShortLivedNarrowAndNeverAdmin(t *testing.T) {
	svc, _ := newLiteSvc(t)
	ctx := context.Background()
	_, aliceRec, alice := tokenCtx(t, svc, "alice", nil, nil, 30*24*time.Hour)
	secret, sess, err := svc.CreateSession(alice, service.SessionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, auth.SessionPrefix) || sess.CSRFToken != auth.CSRFToken(secret) || sess.CSRFToken == "" {
		t.Fatalf("session: %+v", sess)
	}
	if d := time.Until(sess.ExpiresAt); d > 8*time.Hour+time.Minute || d < 7*time.Hour {
		t.Fatalf("default session lifetime should be about 8h, got %s", d)
	}
	sp, err := auth.AuthenticateSession(ctx, svc.Store, secret)
	if err != nil || sp.Subject != "alice" || sp.Via != auth.ViaSession {
		t.Fatalf("session principal: %+v %v", sp, err)
	}
	// A short-lived parent bounds the session.
	_, _, shortCtx := tokenCtx(t, svc, "alice", nil, nil, 10*time.Minute)
	_, short, _ := svc.CreateSession(shortCtx, service.SessionRequest{})
	if time.Until(short.ExpiresAt) > 10*time.Minute {
		t.Fatalf("session outlives its parent token: %s", short.ExpiresAt)
	}
	// Refused: global admins, service principals, sessions themselves, widening projects.
	_, _, root := tokenCtx(t, svc, "root", []string{"admin"}, nil, time.Hour)
	if _, _, err := svc.CreateSession(root, service.SessionRequest{}); code(err) != service.CodePolicyDenied {
		t.Fatalf("admin session: %v", err)
	}
	_, _, ci := tokenCtx(t, svc, "svc:ci", []string{"read"}, nil, time.Hour)
	if _, _, err := svc.CreateSession(ci, service.SessionRequest{}); code(err) != service.CodePolicyDenied {
		t.Fatalf("service session: %v", err)
	}
	if _, _, err := svc.CreateSession(auth.With(ctx, sp), service.SessionRequest{}); code(err) != service.CodePolicyDenied {
		t.Fatalf("session from a session: %v", err)
	}
	_, _, scoped := tokenCtx(t, svc, "alice", nil, []string{"prj_a"}, time.Hour)
	if _, _, err := svc.CreateSession(scoped, service.SessionRequest{Projects: []string{"prj_b"}}); code(err) != service.CodePolicyDenied {
		t.Fatalf("session widening projects: %v", err)
	}
	_, narrowed, err := svc.CreateSession(scoped, service.SessionRequest{})
	if err != nil || !slices.Equal(narrowed.Projects, []string{"prj_a"}) {
		t.Fatalf("project restriction not inherited: %+v %v", narrowed, err)
	}
	// Sign-out ends the session; revoking the parent token ends every session opened with it.
	s2, _, _ := svc.CreateSession(alice, service.SessionRequest{})
	p2, _ := auth.AuthenticateSession(ctx, svc.Store, s2)
	if err := svc.EndSession(auth.With(ctx, p2)); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.AuthenticateSession(ctx, svc.Store, s2); err == nil {
		t.Fatal("ended session still authenticates")
	}
	if err := svc.EndSession(alice); code(err) != service.CodeInvalidInput {
		t.Fatalf("ending a session with a bearer token: %v", err)
	}
	m(svc.RevokeToken(alice, aliceRec.ID))
	if _, err := auth.AuthenticateSession(ctx, svc.Store, secret); err == nil {
		t.Fatal("session survives revocation of the token it was opened with")
	}
}

// SF-FR-01 / §3: the project policy is a versioned, hashed object; only owners change it,
// with optimistic concurrency; every version is kept and the change is audited.
func TestProjectPolicyIsVersionedHashedAndOwnerOnly(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice, bob := as("alice"), as("bob")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "policy"}))
	_ = svc.AddMember(alice, prj.ID, "bob", domain.RoleAdmin)
	v0 := m(svc.GetPolicy(bob, prj.ID))
	if v0.Version != 0 || v0.Hash == "" || !v0.AllowSelfApproval || !v0.ExportAllowed || v0.EffectiveSelfApproval {
		t.Fatalf("default policy: %+v", v0)
	}
	no, yes := false, true
	upd := service.PolicyUpdate{ExpectedVersion: 0, AllowSelfApproval: &no, ExportAllowed: &yes, RoleOverrides: map[domain.Role][]string{domain.RoleOperator: {"project.read", "ops.read", "evidence.read"}}}
	if _, err := svc.SetPolicy(bob, prj.ID, upd); code(err) != service.CodePolicyDenied {
		t.Fatalf("project admin changed the policy: %v", err)
	}
	if _, err := svc.SetPolicy(alice, prj.ID, service.PolicyUpdate{AllowSelfApproval: &no}); code(err) != service.CodeInvalidInput {
		t.Fatalf("partial policy accepted: %v", err)
	}
	bad := upd
	bad.RoleOverrides = map[domain.Role][]string{domain.RoleOperator: {"plan.approve"}}
	if _, err := svc.SetPolicy(alice, prj.ID, bad); code(err) != service.CodeInvalidInput {
		t.Fatalf("override beyond the role's bounds: %v", err)
	}
	v1 := m(svc.SetPolicy(alice, prj.ID, upd))
	if v1.Version != 1 || v1.PreviousHash != v0.Hash || v1.Hash == v0.Hash || v1.UpdatedBy != "alice" {
		t.Fatalf("v1: %+v", v1)
	}
	if _, err := svc.SetPolicy(alice, prj.ID, upd); code(err) != service.CodeConflict {
		t.Fatalf("stale expected_version: %v", err)
	}
	upd.ExpectedVersion = 1
	if same := m(svc.SetPolicy(alice, prj.ID, upd)); same.Version != 1 {
		t.Fatalf("an unchanged policy must not create a version: %+v", same)
	}
	old := m(svc.GetPolicyVersion(bob, prj.ID, 1))
	if old.Hash != v1.Hash {
		t.Fatal("stored version differs")
	}
	if p0 := m(svc.GetPolicyVersion(bob, prj.ID, 0)); p0.Hash != v0.Hash {
		t.Fatal("version 0 is the default policy")
	}
	if _, err := svc.GetPolicy(as("mallory"), prj.ID); code(err) != service.CodeNotFound {
		t.Fatalf("non-member reads policy: %v", err)
	}
	if !hasAction(auditActions(t, svc, alice, prj.ID), "policy.update") {
		t.Fatal("policy change not audited")
	}
}

func putRuleSetBy(t *testing.T, svc *service.Service, project, id, author string) {
	t.Helper()
	rs := domain.RuleSet{ID: id, ProjectID: project, Name: id, Version: 1, Status: "draft", CreatedBy: author, CreatedAt: fixed}
	if err := svc.Store.Put(context.Background(), storage.KRuleSet, project, id, rs); err != nil {
		t.Fatal(err)
	}
}

// SF-FR-01: self-approval needs both the deployment and the project policy to allow it, and
// approvals record the policy version and hash they were made under.
func TestSelfApprovalFollowsPolicyWithinDeploymentBound(t *testing.T) {
	svc, _ := newLiteSvc(t)
	svc.Cfg.AllowSelfApproval = true // local personal mode
	alice, rev := as("alice"), as("rev")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "self"}))
	_ = svc.AddMember(alice, prj.ID, "rev", domain.RoleReviewer)
	putRuleSetBy(t, svc, prj.ID, "rs_1", "rev")
	rs := m(svc.ApproveRuleSet(rev, prj.ID, "rs_1"))
	pol := m(svc.GetPolicy(alice, prj.ID))
	if rs.PolicyHash != pol.Hash || rs.PolicyVersion != 0 {
		t.Fatalf("rule set approval does not reference the policy: %+v", rs)
	}
	no, yes := false, true
	m(svc.SetPolicy(alice, prj.ID, service.PolicyUpdate{AllowSelfApproval: &no, ExportAllowed: &yes}))
	putRuleSetBy(t, svc, prj.ID, "rs_2", "rev")
	if _, err := svc.ApproveRuleSet(rev, prj.ID, "rs_2"); code(err) != service.CodePolicyDenied {
		t.Fatalf("self-approval after the policy forbade it: %v", err)
	}
	// The deployment bound wins over a permissive policy.
	m(svc.SetPolicy(alice, prj.ID, service.PolicyUpdate{ExpectedVersion: 1, AllowSelfApproval: &yes, ExportAllowed: &yes}))
	svc.Cfg.AllowSelfApproval = false
	if _, err := svc.ApproveRuleSet(rev, prj.ID, "rs_2"); code(err) != service.CodePolicyDenied {
		t.Fatalf("policy enabled self-approval beyond the deployment: %v", err)
	}
	if v := m(svc.GetPolicy(alice, prj.ID)); v.EffectiveSelfApproval || !v.AllowSelfApproval {
		t.Fatalf("effective self-approval: %+v", v)
	}
}

// SF-FR-01 / §3: AI egress to a cloud provider, project deletion, the policy, and granting
// or removing owner/admin/reviewer are owner decisions; project admins keep the rest.
func TestOwnerOnlyDecisionsAreNotDelegatedToAdmins(t *testing.T) {
	svc, _ := newLiteSvc(t)
	svc.AI = &recordingAI{supports: []string{"local", "openai"}}
	alice, bob := as("alice"), as("bob")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "owner-only"}))
	if err := svc.AddMember(alice, prj.ID, "bob", domain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetAI(bob, prj.ID, true, "openai"); code(err) != service.CodePolicyDenied {
		t.Fatalf("admin enabled cloud AI egress: %v", err)
	}
	m(svc.SetAI(bob, prj.ID, true, "local")) // no egress: admin may
	m(svc.SetAI(bob, prj.ID, false, "off"))
	for _, role := range []domain.Role{domain.RoleOwner, domain.RoleAdmin, domain.RoleReviewer} {
		if err := svc.AddMember(bob, prj.ID, "carol", role); code(err) != service.CodePolicyDenied {
			t.Fatalf("admin granted %s: %v", role, err)
		}
	}
	if err := svc.AddMember(bob, prj.ID, "bob", domain.RoleDeveloper); code(err) != service.CodePolicyDenied {
		t.Fatalf("admin changed its own role: %v", err)
	}
	if err := svc.AddMember(bob, prj.ID, "dave", domain.RoleDeveloper); err != nil {
		t.Fatalf("admin manages non-privileged members: %v", err)
	}
	if err := svc.AddMember(alice, prj.ID, "rev", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddMember(bob, prj.ID, "rev", domain.RoleDeveloper); code(err) != service.CodePolicyDenied {
		t.Fatalf("admin demoted a reviewer: %v", err)
	}
	if err := svc.RemoveMember(bob, prj.ID, "rev"); code(err) != service.CodePolicyDenied {
		t.Fatalf("admin removed a reviewer: %v", err)
	}
	if err := svc.DeleteProject(bob, prj.ID); code(err) != service.CodePolicyDenied {
		t.Fatalf("admin deleted the project: %v", err)
	}
	m(svc.SetAI(alice, prj.ID, true, "openai"))
	if err := svc.DeleteProject(alice, prj.ID); err != nil {
		t.Fatalf("owner deletes: %v", err)
	}
}

// SF-FR-01 / SF-NFR-15: a global administrator has no implicit project access. Break-glass
// is explicit (reason, bounded lifetime), recorded in the project's own trail, expires, and a
// break-glass owner never counts as the remaining owner.
func TestGlobalAdminBreakGlassIsExplicitExpiringAndAudited(t *testing.T) {
	svc, now := newLiteSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "bg"}))
	root := asTok(auth.Principal{Subject: "root", Kind: "user", Scopes: []string{"admin"}, Admin: true, Via: auth.ViaToken})
	if _, err := svc.GetProject(root, prj.ID); code(err) != service.CodeNotFound {
		t.Fatalf("global admin reads a project implicitly: %v", err)
	}
	if _, err := svc.ListMembers(root, prj.ID); code(err) != service.CodeNotFound {
		t.Fatalf("global admin lists members implicitly: %v", err)
	}
	reason := "incident INC-1 owner unreachable"
	for name, req := range map[string]service.BreakGlassRequest{
		"no reason":  {Role: domain.RoleAuditor},
		"developer":  {Role: domain.RoleDeveloper, Reason: reason},
		"too long":   {Role: domain.RoleAuditor, Reason: reason, TTLHours: 48},
		"short note": {Role: domain.RoleAuditor, Reason: "x"},
	} {
		if _, err := svc.BreakGlass(root, prj.ID, req); code(err) != service.CodeInvalidInput {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := svc.BreakGlass(alice, prj.ID, service.BreakGlassRequest{Role: domain.RoleAuditor, Reason: reason}); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin break-glass: %v", err)
	}
	viaSession := asTok(auth.Principal{Subject: "root", Kind: "user", Admin: true, Via: auth.ViaSession})
	if _, err := svc.BreakGlass(viaSession, prj.ID, service.BreakGlassRequest{Role: domain.RoleAuditor, Reason: reason}); code(err) != service.CodePolicyDenied {
		t.Fatalf("break-glass from a browser session: %v", err)
	}
	mb := m(svc.BreakGlass(root, prj.ID, service.BreakGlassRequest{Role: domain.RoleOwner, Reason: reason, TTLHours: 2}))
	if !mb.BreakGlass || mb.ExpiresAt == nil || mb.Reason != reason {
		t.Fatalf("membership: %+v", mb)
	}
	m(svc.GetProject(root, prj.ID))
	ev := auditActions(t, svc, alice, prj.ID)
	if !hasAction(ev, "member.add.breakglass") {
		t.Fatal("break-glass not in the project's audit trail")
	}
	// The real owner cannot step down on the strength of a temporary owner.
	if err := svc.AddMember(alice, prj.ID, "alice", domain.RoleAdmin); code(err) != service.CodeConflict {
		t.Fatalf("break-glass owner counted as the remaining owner: %v", err)
	}
	*now = now.Add(3 * time.Hour)
	if _, err := svc.GetProject(root, prj.ID); code(err) != service.CodeNotFound {
		t.Fatalf("expired break-glass still grants access: %v", err)
	}
	if ps := m(svc.ListProjects(root)); len(ps) != 0 {
		t.Fatalf("expired break-glass project still listed: %v", ps)
	}
}

// SF-FR-01 / SF-T-01: scopes bound what a token may do: only a write-capable, unrestricted
// token creates projects; a connector token restricted to sources reads the project and
// ingests those sources, and nothing else.
func TestTokenScopesAndSourceRestrictions(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	_, _, readOnly := tokenCtx(t, svc, "alice", []string{"read", "reconcile"}, nil, time.Hour)
	if _, err := svc.CreateProject(readOnly, service.CreateProject{Name: "x"}); code(err) != service.CodePolicyDenied {
		t.Fatalf("read token created a project: %v", err)
	}
	_, _, restricted := tokenCtx(t, svc, "alice", []string{"write"}, []string{"prj_x"}, time.Hour)
	if _, err := svc.CreateProject(restricted, service.CreateProject{Name: "x"}); code(err) != service.CodePolicyDenied {
		t.Fatalf("project-restricted token created a project: %v", err)
	}
	_, _, writer := tokenCtx(t, svc, "alice", []string{"write"}, nil, time.Hour)
	m(svc.CreateProject(writer, service.CreateProject{Name: "via write token"}))

	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "sources"}))
	erp := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	wms := m(svc.CreateSource(alice, prj.ID, wmsSpec()))
	if err := svc.AddMember(alice, prj.ID, "svc:erp-connector", domain.RoleService); err != nil {
		t.Fatal(err)
	}
	_, _, root := tokenCtx(t, svc, "root", []string{"admin"}, nil, time.Hour)
	if _, _, err := svc.IssueTokenFor(root, service.TokenRequest{Subject: "svc:erp-connector", Scopes: []string{"read", "ingest"}, Sources: []string{erp.ID}}); code(err) != service.CodeInvalidInput {
		t.Fatalf("source restriction without projects: %v", err)
	}
	if _, _, err := svc.IssueTokenFor(root, service.TokenRequest{Subject: "svc:erp-connector", Scopes: []string{"read", "ingest"}, Projects: []string{prj.ID}, Sources: []string{"src_nope"}}); code(err) != service.CodeInvalidInput {
		t.Fatalf("unknown source accepted: %v", err)
	}
	tok, rec, err := svc.IssueTokenFor(root, service.TokenRequest{Subject: "svc:erp-connector", Scopes: []string{"read", "ingest", "reconcile"}, Projects: []string{prj.ID}, Sources: []string{erp.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if rec.ParentID != "" || rec.IssuedWith == "" {
		t.Fatalf("a token issued for another subject must not be a revocation child: %+v", rec)
	}
	p, err := auth.Authenticate(context.Background(), svc.Store, tok)
	if err != nil || !slices.Equal(p.Sources, []string{erp.ID}) {
		t.Fatalf("connector principal: %+v %v", p, err)
	}
	conn := auth.With(context.Background(), p)
	m(svc.GetSource(conn, prj.ID, erp.ID))
	if _, err := svc.GetSource(conn, prj.ID, wms.ID); code(err) != service.CodeNotFound {
		t.Fatalf("connector reads another source: %v", err)
	}
	if ls := m(svc.ListSources(conn, prj.ID)); len(ls) != 1 || ls[0].ID != erp.ID {
		t.Fatalf("connector lists %v", ls)
	}
	if _, err := svc.Ingest(conn, prj.ID, wms.ID, 0); code(err) != service.CodeNotFound {
		t.Fatalf("connector ingests another source: %v", err)
	}
	if _, _, err := svc.ListFindings(conn, prj.ID, service.FindingFilter{}); code(err) != service.CodePolicyDenied {
		t.Fatalf("connector reads findings: %v", err)
	}
	if _, err := svc.StartReconciliation(conn, prj.ID, service.ReconcileRequest{RuleSetID: "rs"}, ""); code(err) != service.CodePolicyDenied {
		t.Fatalf("connector reconciles: %v", err)
	}
	if _, _, err := svc.IssueTokenFor(conn, service.TokenRequest{Sources: []string{wms.ID}}); code(err) != service.CodePolicyDenied {
		t.Fatalf("connector widened its sources: %v", err)
	}
	if _, err := svc.CreateProject(conn, service.CreateProject{Name: "x"}); code(err) != service.CodePolicyDenied {
		t.Fatalf("connector created a project: %v", err)
	}
	// Admins cannot mint tokens that impersonate OIDC users.
	if _, _, err := svc.IssueTokenFor(root, service.TokenRequest{Subject: "oidc:idp.example.test:alice"}); code(err) != service.CodePolicyDenied {
		t.Fatalf("admin impersonated an OIDC subject: %v", err)
	}
	// Lifetimes are bounded by the deployment maximum.
	if _, _, err := svc.IssueTokenFor(root, service.TokenRequest{Subject: "svc:x", TTL: 91 * 24 * time.Hour}); code(err) != service.CodeInvalidInput {
		t.Fatalf("token beyond the maximum lifetime: %v", err)
	}
	_, def, _ := svc.IssueTokenFor(writer, service.TokenRequest{})
	if d := time.Until(def.ExpiresAt); d > 7*24*time.Hour+time.Minute {
		t.Fatalf("default token lifetime %s exceeds 7 days", d)
	}
}

// SF-FR-01 / §17.3: the operations views are served by the service: a project operator
// (ops.read) sees its project, never another's; the deployment-wide view is for global
// administrators; developers without ops.read are refused.
func TestOpsViewsAreScopedToProjectOperators(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice, mallory, ops, dev := as("alice"), as("mallory"), as("ops"), as("dev")
	a := m(svc.CreateProject(alice, service.CreateProject{Name: "A"}))
	b := m(svc.CreateProject(mallory, service.CreateProject{Name: "B"}))
	_ = svc.AddMember(alice, a.ID, "ops", domain.RoleOperator)
	_ = svc.AddMember(alice, a.ID, "dev", domain.RoleDeveloper)
	m(svc.CreateSource(alice, a.ID, erpSpec()))
	m(svc.CreateSource(mallory, b.ID, wmsSpec()))
	ctx := context.Background()
	for _, j := range []domain.Job{{ID: "job_a", ProjectID: a.ID, Kind: "reconcile", State: domain.JobQueued}, {ID: "job_b1", ProjectID: b.ID, Kind: "reconcile", State: domain.JobQueued},
		{ID: "job_b2", ProjectID: b.ID, Kind: "ingest", State: domain.JobQueued}} {
		if err := svc.Store.Put(ctx, storage.KJob, storage.GlobalProject, j.ID, j); err != nil {
			t.Fatal(err)
		}
	}
	h := m(svc.ConnectorHealth(ops, a.ID))
	if len(h) != 1 || h[0]["project"] != a.ID {
		t.Fatalf("operator view: %v", h)
	}
	if _, err := svc.ConnectorHealth(ops, b.ID); code(err) != service.CodeNotFound {
		t.Fatalf("operator reads another project's ops: %v", err)
	}
	if _, err := svc.ConnectorHealth(ops, ""); code(err) != service.CodePolicyDenied {
		t.Fatalf("operator got the deployment-wide view: %v", err)
	}
	if _, err := svc.WorkerPools(dev, a.ID); code(err) != service.CodePolicyDenied {
		t.Fatalf("developer without ops.read: %v", err)
	}
	wp := m(svc.WorkerPools(ops, a.ID))
	raw, _ := json.Marshal(wp)
	if !strings.Contains(string(raw), `"QUEUED":1`) {
		t.Fatalf("operator pools must count only its project's jobs: %s", raw)
	}
	root := asTok(auth.Principal{Subject: "root", Kind: "user", Scopes: []string{"admin"}, Admin: true, Via: auth.ViaToken})
	if all := m(svc.ConnectorHealth(root, "")); len(all) != 2 {
		t.Fatalf("admin deployment view: %v", all)
	}
	raw, _ = json.Marshal(m(svc.WorkerPools(root, "")))
	if !strings.Contains(string(raw), `"QUEUED":3`) || !strings.Contains(string(raw), `"deployment"`) {
		t.Fatalf("admin pools: %s", raw)
	}
}

// SF-T-01: job results summarise evidence, so a member without evidence.read (an operator)
// sees job state but not the result; another project's job is not found at all.
func TestJobResultsNeedEvidenceRead(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice, ops := as("alice"), as("ops")
	a := m(svc.CreateProject(alice, service.CreateProject{Name: "A"}))
	_ = svc.AddMember(alice, a.ID, "ops", domain.RoleOperator)
	ctx := context.Background()
	rec := domain.Job{ID: "job_rec", ProjectID: a.ID, Kind: "reconcile", State: domain.JobSucceeded, Result: json.RawMessage(`{"by_category":{"CONFIRMED_MISMATCH":1}}`)}
	ing := domain.Job{ID: "job_ing", ProjectID: a.ID, Kind: "ingest", State: domain.JobSucceeded, Result: json.RawMessage(`{"events":2}`)}
	for _, j := range []domain.Job{rec, ing} {
		if err := svc.Store.Put(ctx, storage.KJob, storage.GlobalProject, j.ID, j); err != nil {
			t.Fatal(err)
		}
	}
	if j := m(svc.GetJob(alice, rec.ID)); len(j.Result) == 0 {
		t.Fatal("owner must see the result")
	}
	if j := m(svc.GetJob(ops, rec.ID)); len(j.Result) != 0 || j.State != domain.JobSucceeded {
		t.Fatalf("operator sees a reconciliation result: %s", j.Result)
	}
	if j := m(svc.GetJob(ops, ing.ID)); len(j.Result) == 0 {
		t.Fatal("ingest counts are operational and stay visible")
	}
	if _, err := svc.GetJob(as("mallory"), rec.ID); code(err) != service.CodeNotFound {
		t.Fatalf("foreign job: %v", err)
	}
}

// SF-T-01: listing a project's jobs applies the same read rules as GetJob: results of
// non-ingest jobs need evidence.read, and a source-restricted principal sees only the ingest
// jobs of its own sources (never another source's ingest or any reconciliation).
func TestListJobsAppliesJobReadRules(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice, ops := as("alice"), as("ops")
	a := m(svc.CreateProject(alice, service.CreateProject{Name: "A"}))
	_ = svc.AddMember(alice, a.ID, "ops", domain.RoleOperator)
	_ = svc.AddMember(alice, a.ID, "svc:erp-connector", domain.RoleService)
	erp := m(svc.CreateSource(alice, a.ID, erpSpec()))
	wms := m(svc.CreateSource(alice, a.ID, wmsSpec()))
	ctx := context.Background()
	jobs := []domain.Job{
		{ID: "job_rec", ProjectID: a.ID, Kind: "reconcile", State: domain.JobSucceeded, Result: json.RawMessage(`{"by_category":{"CONFIRMED_MISMATCH":1}}`)},
		{ID: "job_erp", ProjectID: a.ID, Kind: "ingest", State: domain.JobSucceeded, Input: json.RawMessage(`{"source_id":"` + erp.ID + `"}`), Result: json.RawMessage(`{"events":2}`)},
		{ID: "job_wms", ProjectID: a.ID, Kind: "ingest", State: domain.JobSucceeded, Input: json.RawMessage(`{"source_id":"` + wms.ID + `"}`), Result: json.RawMessage(`{"events":3}`)},
	}
	for _, j := range jobs {
		if err := svc.Store.Put(ctx, storage.KJob, storage.GlobalProject, j.ID, j); err != nil {
			t.Fatal(err)
		}
	}
	byID := func(ls []domain.Job) map[string]domain.Job {
		out := map[string]domain.Job{}
		for _, j := range ls {
			out[j.ID] = j
		}
		return out
	}
	own := byID(m(svc.ListJobs(alice, a.ID)))
	if len(own) != 3 || len(own["job_rec"].Result) == 0 {
		t.Fatalf("owner list: %+v", own)
	}
	op := byID(m(svc.ListJobs(ops, a.ID)))
	if len(op) != 3 || len(op["job_rec"].Result) != 0 || len(op["job_erp"].Result) == 0 {
		t.Fatalf("operator list must withhold the reconciliation result only: %+v", op)
	}
	conn := asTok(auth.Principal{Subject: "svc:erp-connector", Kind: "service", Scopes: []string{"read", "ingest"}, Projects: []string{a.ID}, Sources: []string{erp.ID}, Via: auth.ViaToken})
	cl := byID(m(svc.ListJobs(conn, a.ID)))
	if len(cl) != 1 || len(cl["job_erp"].Result) == 0 {
		t.Fatalf("source-restricted principal must list only its own ingest jobs: %+v", cl)
	}
	if _, err := svc.ListJobs(as("mallory"), a.ID); code(err) != service.CodeNotFound {
		t.Fatalf("foreign project jobs: %v", err)
	}
}
