package service_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// newLiteSvc is a service over a file store for governance checks that never call the
// engine or the lab (no SF_ENGINE_BIN needed). Jobs are queued, not executed.
func newLiteSvc(t *testing.T) (*service.Service, *time.Time) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir})
	now := fixed
	svc.Now = func() time.Time { return now }
	return svc, &now
}

func asTok(p auth.Principal) context.Context { return auth.With(context.Background(), &p) }

// a token can only mint tokens within its own scopes, projects and lifetime.
func TestIssueTokenCannotExceedCallerToken(t *testing.T) {
	svc, _ := newLiteSvc(t)
	exp := time.Now().Add(2 * time.Hour)
	ci := asTok(auth.Principal{Subject: "svc:ci", Kind: "service", Scopes: []string{"read"}, Projects: []string{"prj_A"}, ExpiresAt: exp})

	if _, _, err := svc.IssueToken(ci, "svc:ci", []string{"read", "write", "reconcile"}, []string{"prj_A"}, time.Hour); code(err) != service.CodePolicyDenied {
		t.Fatalf("scope escalation must be denied, got %v", err)
	}
	if _, _, err := svc.IssueToken(ci, "svc:ci", []string{"read"}, []string{"prj_B"}, time.Hour); code(err) != service.CodePolicyDenied {
		t.Fatalf("project escalation must be denied, got %v", err)
	}
	// Omitted scopes/projects inherit the caller's restrictions instead of lifting them.
	_, tk, err := svc.IssueToken(ci, "svc:ci", nil, nil, 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tk.Scopes, []string{"read"}) || !slices.Equal(tk.Projects, []string{"prj_A"}) {
		t.Fatalf("restrictions not inherited: scopes=%v projects=%v", tk.Scopes, tk.Projects)
	}
	if tk.ExpiresAt.After(exp) {
		t.Fatalf("minted token outlives its parent: %s > %s", tk.ExpiresAt, exp)
	}
	// A write-scoped token may mint a narrower read token.
	wr := asTok(auth.Principal{Subject: "alice", Kind: "user", Scopes: []string{"write"}, ExpiresAt: exp})
	if _, _, err := svc.IssueToken(wr, "alice", []string{"read"}, nil, time.Hour); err != nil {
		t.Fatalf("narrowing must be allowed: %v", err)
	}
	// An expired parent cannot mint.
	old := asTok(auth.Principal{Subject: "svc:ci", Kind: "service", Scopes: []string{"read"}, ExpiresAt: time.Now().Add(-time.Minute)})
	if _, _, err := svc.IssueToken(old, "svc:ci", []string{"read"}, nil, time.Hour); err == nil {
		t.Fatal("expired parent token must not mint")
	}
}

// an admin cannot demote or remove an owner; the last owner cannot be removed.
func TestOwnerProtectedFromAdminsAndLastOwnerKept(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice, bob := as("alice"), as("bob")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "owners"}))
	if err := svc.AddMember(alice, prj.ID, "bob", domain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddMember(bob, prj.ID, "alice", domain.RoleAuditor); code(err) != service.CodePolicyDenied {
		t.Fatalf("admin demoting owner: %v", err)
	}
	if err := svc.RemoveMember(bob, prj.ID, "alice"); code(err) != service.CodePolicyDenied {
		t.Fatalf("admin removing owner: %v", err)
	}
	if err := svc.AddMember(alice, prj.ID, "alice", domain.RoleAdmin); code(err) != service.CodeConflict {
		t.Fatalf("demoting the last owner: %v", err)
	}
	if err := svc.RemoveMember(alice, prj.ID, "alice"); code(err) != service.CodeConflict {
		t.Fatalf("removing the last owner: %v", err)
	}
	if err := svc.AddMember(alice, prj.ID, "carol", domain.RoleOwner); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddMember(alice, prj.ID, "alice", domain.RoleAdmin); err != nil {
		t.Fatalf("owner may step down when another owner remains: %v", err)
	}
	// Admins still manage non-owner members.
	if err := svc.AddMember(bob, prj.ID, "dave", domain.RoleDeveloper); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemoveMember(bob, prj.ID, "dave"); err != nil {
		t.Fatal(err)
	}
}
