package service_test

import (
	"context"
	"encoding/json"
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
	t.Cleanup(func() { _ = st.Close() })
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir})
	now := fixed
	svc.Now = func() time.Time { return now }
	return svc, &now
}

func asTok(p auth.Principal) context.Context { return auth.With(context.Background(), &p) }

// A token can only mint tokens within its own scopes, projects and lifetime.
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

// An admin cannot demote or remove an owner; the last owner cannot be removed.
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

func putRuleSet(t *testing.T, svc *service.Service, project, id, status string) {
	t.Helper()
	rs := domain.RuleSet{ID: id, ProjectID: project, Name: id, Version: 1, Status: status, CreatedBy: "dev", CreatedAt: fixed}
	if err := svc.Store.Put(context.Background(), storage.KRuleSet, project, id, rs); err != nil {
		t.Fatal(err)
	}
}

func queuedReconciles(t *testing.T, svc *service.Service, project string) int {
	t.Helper()
	var jobs []domain.Job
	if _, err := svc.Store.List(context.Background(), storage.KJob, storage.GlobalProject, storage.ListQuery{Limit: 1000}, &jobs); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, j := range jobs {
		if j.ProjectID == project && j.Kind == "reconcile" {
			n++
		}
	}
	return n
}

// Schedules only run approved rule sets,
// only while the creator and approver still hold their rights, and reject alert webhooks.
func TestSchedulesRunOnlyApprovedRulesUnderCurrentAuthority(t *testing.T) {
	svc, now := newLiteSvc(t)
	alice, dev, rev := as("alice"), as("dev"), as("rev")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "sched"}))
	_ = svc.AddMember(alice, prj.ID, "dev", domain.RoleDeveloper)
	_ = svc.AddMember(alice, prj.ID, "rev", domain.RoleReviewer)
	putRuleSet(t, svc, prj.ID, "rs_draft", "draft")
	putRuleSet(t, svc, prj.ID, "rs_invalid", "invalid")
	putRuleSet(t, svc, prj.ID, "rs_ok", "approved")

	for _, id := range []string{"rs_draft", "rs_invalid"} {
		if _, err := svc.CreateSchedule(dev, prj.ID, service.ScheduleRequest{RuleSetID: id, IntervalSeconds: 60, BudgetRuns: 5}); code(err) != service.CodeApprovalRequired {
			t.Fatalf("schedule on %s: %v", id, err)
		}
	}
	if _, err := svc.CreateSchedule(dev, prj.ID, service.ScheduleRequest{RuleSetID: "rs_ok", IntervalSeconds: 60, BudgetRuns: 5, AlertWebhook: "https://hooks.example.test/x"}); code(err) != service.CodeUnsupported {
		t.Fatalf("alert_webhook must be rejected until alert delivery exists: %v", err)
	}

	// A schedule stored before the gate existed (draft rule set, valid signature) is
	// refused at approval and skipped at run time.
	legacy := domain.Schedule{ID: "sch_legacy", ProjectID: prj.ID, RuleSetID: "rs_draft", IntervalSeconds: 60, BudgetRuns: 5, NextRun: fixed, CreatedBy: "dev", CreatedAt: fixed}
	if err := svc.Store.Put(context.Background(), storage.KSchedule, prj.ID, legacy.ID, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApproveSchedule(rev, prj.ID, legacy.ID); code(err) != service.CodeApprovalRequired {
		t.Fatalf("approving a schedule on a draft rule set: %v", err)
	}

	sc := m(svc.CreateSchedule(dev, prj.ID, service.ScheduleRequest{RuleSetID: "rs_ok", IntervalSeconds: 60, BudgetRuns: 5}))
	m(svc.ApproveSchedule(rev, prj.ID, sc.ID))

	*now = now.Add(2 * time.Minute)
	if n := svc.TickSchedules(context.Background()); n != 1 {
		t.Fatalf("approved schedule should run once, ran %d", n)
	}
	if q := queuedReconciles(t, svc, prj.ID); q != 1 {
		t.Fatalf("queued reconciles = %d", q)
	}

	// The approver loses membership: further ticks are skipped and audited.
	if err := svc.RemoveMember(alice, prj.ID, "rev"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * time.Minute)
	if n := svc.TickSchedules(context.Background()); n != 0 {
		t.Fatalf("schedule ran after its approver was removed: %d", n)
	}
	_ = svc.AddMember(alice, prj.ID, "rev", domain.RoleReviewer)
	// The creator loses reconcile rights (demoted to auditor): skipped too.
	_ = svc.AddMember(alice, prj.ID, "dev", domain.RoleAuditor)
	*now = now.Add(2 * time.Minute)
	if n := svc.TickSchedules(context.Background()); n != 0 {
		t.Fatalf("schedule ran after its creator lost reconcile rights: %d", n)
	}
	if q := queuedReconciles(t, svc, prj.ID); q != 1 {
		t.Fatalf("queued reconciles = %d", q)
	}
	audit := m(svc.Audit(alice, prj.ID, 0, 0))
	skips := 0
	for _, e := range audit {
		if e.Action == "schedule.skip" {
			skips++
		}
	}
	if skips < 2 {
		t.Fatalf("skipped ticks must be audited, got %d", skips)
	}
}

// recordingAI captures requests; it supports only the providers listed.
type recordingAI struct {
	got      []service.AIRequest
	supports []string
}

func (r *recordingAI) Name() string                  { return "recording" }
func (r *recordingAI) Supports(provider string) bool { return slices.Contains(r.supports, provider) }
func (r *recordingAI) Propose(_ context.Context, req service.AIRequest) ([]json.RawMessage, error) {
	r.got = append(r.got, req)
	return nil, nil
}

// A project cannot select a provider the operator did not configure.
func TestSetAIRejectsProviderTheRuntimeDoesNotOffer(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "ai"}))
	svc.AI = &recordingAI{supports: []string{"local"}}
	if _, err := svc.SetAI(alice, prj.ID, true, "openai"); code(err) != service.CodeInvalidInput {
		t.Fatalf("unconfigured provider must be rejected: %v", err)
	}
	pr := m(svc.SetAI(alice, prj.ID, true, "local"))
	if !pr.AIEnabled || pr.AIProvider != "local" {
		t.Fatalf("local provider: %+v", pr)
	}
	pr = m(svc.SetAI(alice, prj.ID, true, "off"))
	if pr.AIEnabled {
		t.Fatal("provider off must disable AI")
	}
}

// A service principal whose token carries no scopes is authorised
// for nothing (Authorize scopes every service action), so it cannot mint scopes either.
func TestScopelessServiceTokenCannotMintScopes(t *testing.T) {
	svc, _ := newLiteSvc(t)
	mon := asTok(auth.Principal{Subject: "svc:mon", Kind: "service", ExpiresAt: time.Now().Add(time.Hour)})
	if _, _, err := svc.IssueToken(mon, "svc:mon", []string{"read", "write", "ingest", "reconcile", "lab", "export"}, nil, time.Hour); code(err) != service.CodePolicyDenied {
		t.Fatalf("scopeless service token minted scopes: %v", err)
	}
	if _, _, err := svc.IssueToken(mon, "svc:mon", []string{"read"}, nil, time.Hour); code(err) != service.CodePolicyDenied {
		t.Fatalf("scopeless service token minted read: %v", err)
	}
	_, tk, err := svc.IssueToken(mon, "svc:mon", nil, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(tk.Scopes) != 0 {
		t.Fatalf("inherited scopes from nothing: %v", tk.Scopes)
	}
}

// The last-owner check and the membership change are one atomic step,
// serialised by a per-project membership lease, so two owners demoting each other at the
// same time cannot leave the project without an owner.
func TestOwnerChangesAreSerialised(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "owners2"}))
	if err := svc.AddMember(alice, prj.ID, "bob", domain.RoleOwner); err != nil {
		t.Fatal(err)
	}
	// Another replica is in the middle of a membership change: this one must not interleave.
	if ok, err := svc.Store.AcquireLease(context.Background(), "members:"+prj.ID, "other-replica", time.Minute); !ok || err != nil {
		t.Fatalf("lease: %v %v", ok, err)
	}
	if err := svc.RemoveMember(alice, prj.ID, "bob"); code(err) != service.CodeConflict {
		t.Fatalf("membership change must wait for the project lock, got %v", err)
	}
	_ = svc.Store.ReleaseLease(context.Background(), "members:"+prj.ID, "other-replica")

	// Concurrent mutual demotion always leaves an owner.
	bob := as("bob")
	done := make(chan error, 2)
	go func() { done <- svc.RemoveMember(alice, prj.ID, "bob") }()
	go func() { done <- svc.RemoveMember(bob, prj.ID, "alice") }()
	<-done
	<-done
	var owners int
	var all []domain.Membership
	if _, err := svc.Store.List(context.Background(), storage.KMembership, prj.ID, storage.ListQuery{Limit: 100}, &all); err != nil {
		t.Fatal(err)
	}
	for _, mb := range all {
		if mb.Role == domain.RoleOwner {
			owners++
		}
	}
	if owners == 0 {
		t.Fatal("project left without an owner")
	}
}
