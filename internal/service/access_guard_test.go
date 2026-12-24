package service_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// guardProject creates a project owned by alice on a fresh service with a fault store.
func guardProject(t *testing.T) (*service.Service, *guardFaults, string) {
	t.Helper()
	svc := newSvc(t)
	prj := m(svc.CreateProject(as("alice"), service.CreateProject{Name: "guard"}))
	return svc, guardWrap(svc), prj.ID
}

// §17.2: every entry point that needs a principal refuses an unauthenticated call.
func TestGuardUnauthenticatedCallsAreRefused(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	errs := map[string]error{}
	_, errs["ListTokens"] = svc.ListTokens(ctx, "")
	_, errs["RevokeToken"] = svc.RevokeToken(ctx, "tok_x")
	_, _, errs["CreateSession"] = svc.CreateSession(ctx, service.SessionRequest{})
	errs["EndSession"] = svc.EndSession(ctx)
	_, errs["BreakGlass"] = svc.BreakGlass(ctx, "prj_x", service.BreakGlassRequest{})
	_, errs["ConnectorHealth"] = svc.ConnectorHealth(ctx, "")
	_, errs["CreateProject"] = svc.CreateProject(ctx, service.CreateProject{Name: "x"})
	_, errs["ListProjects"] = svc.ListProjects(ctx)
	_, errs["ListPlugins"] = svc.ListPlugins(ctx)
	_, _, errs["IssueTokenFor"] = svc.IssueTokenFor(ctx, service.TokenRequest{})
	errs["Backup"] = svc.Backup(ctx, &strings.Builder{})
	for name, err := range errs {
		if code(err) != service.CodeUnauthenticated {
			t.Errorf("%s without a principal: %v", name, err)
		}
	}
}

// §17.2: token listing and revocation are owner- or admin-only and surface store failures.
func TestGuardTokenStoreFailures(t *testing.T) {
	svc, f, _ := guardProject(t)
	_, rec, _ := tokenCtx(t, svc, "alice", []string{"read"}, nil, time.Hour)
	if _, err := svc.ListTokens(as("bob"), "alice"); code(err) != service.CodePolicyDenied {
		t.Fatalf("bob listed alice's tokens: %v", err)
	}
	if _, err := svc.RevokeToken(as("bob"), rec.ID); code(err) != service.CodeNotFound {
		t.Fatalf("bob revoked alice's token: %v", err)
	}
	all := m(svc.ListTokens(admin(), "*"))
	if len(all) == 0 || all[0].Hash != "" {
		t.Fatalf("admin token list: %+v", all)
	}
	f.fail("List", storage.KToken, 0)
	if _, err := svc.ListTokens(as("alice"), ""); !guardIsInjected(err) {
		t.Fatalf("list failure: %v", err)
	}
	f.fail("Get", storage.KToken, 0)
	if _, err := svc.RevokeToken(as("alice"), rec.ID); !guardIsInjected(err) {
		t.Fatalf("token read failure: %v", err)
	}
	f.clear()
	f.always("Update", storage.KToken).always("Put", storage.KToken)
	if _, err := svc.RevokeToken(as("alice"), rec.ID); !guardIsInjected(err) {
		t.Fatalf("revoke failure: %v", err)
	}
	f.clear()
	f.fail("Get", storage.KToken, 1)
	if _, err := svc.RevokeToken(as("alice"), rec.ID); !guardIsInjected(err) {
		t.Fatalf("re-read failure after revoke: %v", err)
	}
	f.clear()
	got := m(svc.RevokeToken(as("alice"), rec.ID))
	if got.RevokedAt == nil || got.Hash != "" {
		t.Fatalf("revoked token: %+v", got)
	}
}

// §17.2: browser sessions never outlive their credential and are refused to sessions, admins
// and service principals.
func TestGuardSessionRules(t *testing.T) {
	svc, f, prj := guardProject(t)
	expired := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user", ExpiresAt: time.Now().Add(-time.Minute)})
	if _, _, err := svc.CreateSession(expired, service.SessionRequest{}); code(err) != service.CodeUnauthenticated {
		t.Fatalf("expired credential opened a session: %v", err)
	}
	cases := map[string]*auth.Principal{
		"session": {Subject: "alice", Kind: "user", Via: auth.ViaSession},
		"admin":   {Subject: "root", Kind: "user", Admin: true},
		"service": {Subject: "bot", Kind: "service"},
		"beyond":  {Subject: "alice", Kind: "user", Projects: []string{prj}},
	}
	for name, p := range cases {
		req := service.SessionRequest{}
		if name == "beyond" {
			req.Projects = []string{"prj_other"}
		}
		if _, _, err := svc.CreateSession(auth.With(context.Background(), p), req); code(err) != service.CodePolicyDenied {
			t.Errorf("%s: %v", name, err)
		}
	}
	scoped := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user", Projects: []string{prj}, ExpiresAt: time.Now().Add(time.Hour)})
	_, sess := func() (string, service.Session) {
		sec, s, err := svc.CreateSession(scoped, service.SessionRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return sec, s
	}()
	if len(sess.Projects) != 1 || sess.Projects[0] != prj || time.Until(sess.ExpiresAt) > time.Hour {
		t.Fatalf("scoped session: %+v", sess)
	}
	f.always("Create", storage.KToken).always("Put", storage.KToken)
	if _, _, err := svc.CreateSession(as("alice"), service.SessionRequest{}); !guardIsInjected(err) {
		t.Fatalf("mint failure: %v", err)
	}
	f.clear()
	if err := svc.EndSession(as("alice")); code(err) != service.CodeInvalidInput {
		t.Fatalf("sign-out without a session: %v", err)
	}
	f.always("Get", storage.KToken).always("Update", storage.KToken).always("List", storage.KToken).always("Put", storage.KToken)
	sessCtx := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user", Via: auth.ViaSession, TokenID: sess.ID})
	if err := svc.EndSession(sessCtx); !guardIsInjected(err) {
		t.Fatalf("revoke failure on sign-out: %v", err)
	}
}

// SF-FR-30: project policy reads and writes surface store failures.
func TestGuardPolicyStoreFailures(t *testing.T) {
	svc, f, prj := guardProject(t)
	alice := as("alice")
	if _, err := svc.GetPolicyVersion(as("mallory"), prj, 0); err == nil {
		t.Fatal("a non-member read the policy history")
	}
	f.always("Get", auth.KPolicy)
	if _, err := svc.GetPolicy(alice, prj); !guardIsInjected(err) {
		t.Fatalf("policy read failure: %v", err)
	}
	f.clear()
	f.fail("Put", auth.KPolicy, 0)
	if _, err := svc.SetPolicy(alice, prj, service.PolicyUpdate{ExportAllowed: guardPtr(false), AllowSelfApproval: guardPtr(false)}); !guardIsInjected(err) {
		t.Fatalf("policy version write failure: %v", err)
	}
}

// §3: break-glass access needs an admin token, a valid role, reason and TTL, an existing
// project, and is refused to an existing member.
func TestGuardBreakGlassRules(t *testing.T) {
	svc, f, prj := guardProject(t)
	reason := "incident INC-0001 synthetic investigation"
	cases := []struct {
		name string
		ctx  context.Context
		req  service.BreakGlassRequest
		want string
	}{
		{"not admin", as("alice"), service.BreakGlassRequest{Role: domain.RoleAuditor, Reason: reason}, service.CodePolicyDenied},
		{"role", admin(), service.BreakGlassRequest{Role: domain.RoleAdmin, Reason: reason}, service.CodeInvalidInput},
		{"reason", admin(), service.BreakGlassRequest{Role: domain.RoleAuditor, Reason: "short"}, service.CodeInvalidInput},
		{"ttl", admin(), service.BreakGlassRequest{Role: domain.RoleAuditor, Reason: reason, TTLHours: 25}, service.CodeInvalidInput},
	}
	for _, c := range cases {
		if _, err := svc.BreakGlass(c.ctx, prj, c.req); code(err) != c.want {
			t.Errorf("%s: %v, want %s", c.name, err, c.want)
		}
	}
	ok := service.BreakGlassRequest{Role: domain.RoleAuditor, Reason: reason}
	f.fail("Get", storage.KProject, 0)
	if _, err := svc.BreakGlass(admin(), prj, ok); !guardIsInjected(err) {
		t.Fatalf("project read failure: %v", err)
	}
	f.fail("AcquireLease", "", 0)
	if _, err := svc.BreakGlass(admin(), prj, ok); !guardIsInjected(err) {
		t.Fatalf("membership lock failure: %v", err)
	}
	f.clear()
	mem := m(svc.BreakGlass(admin(), prj, ok))
	if !mem.BreakGlass || mem.ExpiresAt == nil || !mem.ExpiresAt.Equal(fixed.Add(4*time.Hour)) {
		t.Fatalf("break-glass membership: %+v", mem)
	}
	if _, err := svc.BreakGlass(admin(), prj, ok); code(err) != service.CodeConflict {
		t.Fatalf("second break-glass: %v", err)
	}
}

// SF-FR-38: operator views are scoped (project ops.read or global admin) and surface store
// failures.
func TestGuardOperatorViews(t *testing.T) {
	svc, f, prj := guardProject(t)
	if _, err := svc.ConnectorHealth(as("alice"), ""); code(err) != service.CodePolicyDenied {
		t.Fatalf("deployment view for a project member: %v", err)
	}
	if _, err := svc.WorkerPools(as("mallory"), prj); err == nil {
		t.Fatal("a non-member saw the project's worker pools")
	}
	if _, err := svc.WorkerPools(context.Background(), prj); code(err) != service.CodeUnauthenticated {
		t.Fatalf("anonymous worker pools: %v", err)
	}
	wp := m(svc.WorkerPools(admin(), ""))
	if wp["scope"] != "deployment" {
		t.Fatalf("admin worker pools: %+v", wp)
	}
	src := m(svc.CreateSource(as("alice"), prj, erpSpec()))
	restricted := auth.With(context.Background(), &auth.Principal{Subject: "root", Kind: "user", Admin: true, Sources: []string{"src_other"}})
	if h := m(svc.ConnectorHealth(restricted, "")); len(h) != 0 {
		t.Fatalf("source-restricted caller saw other sources: %+v", h)
	}
	if h := m(svc.ConnectorHealth(as("alice"), prj)); len(h) != 1 || h[0]["source_id"] != src.ID {
		t.Fatalf("project connector health: %+v", h)
	}
	f.always("List", storage.KSource)
	if _, err := svc.ConnectorHealth(admin(), ""); !guardIsInjected(err) {
		t.Fatalf("deployment source list failure: %v", err)
	}
	if _, err := svc.ConnectorHealth(as("alice"), prj); !guardIsInjected(err) {
		t.Fatalf("project source list failure: %v", err)
	}
	f.clear()
	f.always("List", storage.KJob)
	if _, err := svc.WorkerPools(admin(), ""); !guardIsInjected(err) {
		t.Fatalf("job list failure: %v", err)
	}
}

// §3: project and membership operations validate input and surface store failures.
func TestGuardProjectAndMembershipFailures(t *testing.T) {
	svc, f, prj := guardProject(t)
	alice := as("alice")
	if _, err := svc.CreateProject(alice, service.CreateProject{Name: "  "}); code(err) != service.CodeInvalidInput {
		t.Fatalf("blank project name: %v", err)
	}
	ret := domain.DefaultRetention()
	ret.RawDays = 1
	if p := m(svc.CreateProject(alice, service.CreateProject{Name: "custom", Retention: &ret})); p.Retention.RawDays != 1 {
		t.Fatalf("custom retention not kept: %+v", p.Retention)
	}
	f.fail("Create", storage.KProject, 0)
	if _, err := svc.CreateProject(alice, service.CreateProject{Name: "x"}); !guardIsInjected(err) {
		t.Fatalf("project write failure: %v", err)
	}
	f.always("Put", storage.KMembership).always("Create", storage.KMembership)
	if _, err := svc.CreateProject(alice, service.CreateProject{Name: "y"}); !guardIsInjected(err) {
		t.Fatalf("owner membership failure: %v", err)
	}
	f.clear()
	f.fail("Get", storage.KProject, 0)
	if _, err := svc.GetProject(alice, prj); !guardIsInjected(err) {
		t.Fatalf("project read failure: %v", err)
	}
	f.fail("Get", "subject_index", 0)
	if _, err := svc.ListProjects(alice); !guardIsInjected(err) {
		t.Fatalf("subject index failure: %v", err)
	}
	if err := svc.AddMember(alice, prj, "bob", "emperor"); code(err) != service.CodeInvalidInput {
		t.Fatalf("invalid role: %v", err)
	}
	if err := svc.AddMember(alice, prj, "bob smith", domain.RoleAuditor); code(err) != service.CodeInvalidInput {
		t.Fatalf("subject with whitespace: %v", err)
	}
	if err := svc.AddMember(as("mallory"), prj, "bob", domain.RoleAuditor); err == nil {
		t.Fatal("a non-member added a member")
	}
	f.fail("AcquireLease", "", 0)
	if err := svc.AddMember(alice, prj, "bob", domain.RoleAuditor); !guardIsInjected(err) {
		t.Fatalf("lock failure: %v", err)
	}
	if err := svc.AddMember(alice, prj, "carol", domain.RoleOwner); err != nil {
		t.Fatal(err)
	}
	f.fail("List", storage.KMembership, 0)
	if err := svc.AddMember(alice, prj, "carol", domain.RoleAuditor); !guardIsInjected(err) {
		t.Fatalf("owner guard list failure: %v", err)
	}
	if err := svc.RemoveMember(as("mallory"), prj, "carol"); err == nil {
		t.Fatal("a non-member removed a member")
	}
	if _, err := svc.ListMembers(as("mallory"), prj); err == nil {
		t.Fatal("a non-member listed members")
	}
	if _, err := svc.Audit(as("mallory"), prj, 0, 10); err == nil {
		t.Fatal("a non-member read the audit trail")
	}
}

// §15: project deletion is refused under legal hold and surfaces store failures.
func TestGuardDeleteProjectFailures(t *testing.T) {
	svc, f, prj := guardProject(t)
	alice := as("alice")
	f.fail("Get", storage.KProject, 0)
	if err := svc.DeleteProject(alice, prj); !guardIsInjected(err) {
		t.Fatalf("project read failure: %v", err)
	}
	f.fail("List", storage.KArtifact, 0)
	if err := svc.DeleteProject(alice, prj); !guardIsInjected(err) {
		t.Fatalf("artifact list failure: %v", err)
	}
	f.fail("DeleteProject", "", 0)
	if err := svc.DeleteProject(alice, prj); !guardIsInjected(err) {
		t.Fatalf("delete failure: %v", err)
	}
	f.clear()
	setRetention(t, svc, prj, func(r *domain.Retention) { r.LegalHold = true })
	if err := svc.DeleteProject(alice, prj); code(err) != service.CodePolicyDenied {
		t.Fatalf("delete under legal hold: %v", err)
	}
}

// SF-FR-33/§17.1: job reads are scoped to the project; cancellation needs a run permission;
// waiting stops with the caller's context; store failures are returned.
func TestGuardJobVisibilityAndFailures(t *testing.T) {
	svc, f, prj := guardProject(t)
	alice := as("alice")
	if err := svc.AddMember(alice, prj, "vic", domain.RoleAuditor); err != nil {
		t.Fatal(err)
	}
	svc.Jobs.Inline = false
	svc.Jobs.Register("guard-noop", func(context.Context, *domain.Job) (any, error) { return map[string]string{"ok": "yes"}, nil })
	job := m(svc.Jobs.Submit(alice, prj, "guard-noop", map[string]string{"a": "b"}, ""))
	if _, err := svc.GetJob(as("mallory"), job.ID); code(err) != service.CodeNotFound {
		t.Fatalf("a non-member read a job: %v", err)
	}
	if _, err := svc.CancelJob(as("vic"), job.ID); code(err) != service.CodePolicyDenied {
		t.Fatalf("a viewer cancelled a job: %v", err)
	}
	ctx, cancel := context.WithCancel(alice)
	cancel()
	if _, err := svc.WaitJob(ctx, job.ID, time.Millisecond); err != context.Canceled {
		t.Fatalf("wait with a cancelled context: %v", err)
	}
	f.fail("Update", storage.KJob, 0)
	if _, err := svc.CancelJob(alice, job.ID); !guardIsInjected(err) {
		t.Fatalf("cancel update failure: %v", err)
	}
	f.fail("List", storage.KJob, 0)
	if _, err := svc.ListJobs(alice, prj); !guardIsInjected(err) {
		t.Fatalf("job list failure: %v", err)
	}
	f.fail("Get", storage.KJob, 0)
	if _, err := svc.WaitJob(alice, job.ID, time.Millisecond); !guardIsInjected(err) {
		t.Fatalf("wait read failure: %v", err)
	}
	f.fail("ClaimIdempotency", "", 0)
	if _, err := svc.Jobs.Submit(alice, prj, "guard-noop", map[string]string{}, "key-1"); !guardIsInjected(err) {
		t.Fatalf("idempotency failure: %v", err)
	}
	first := m(svc.Jobs.Submit(alice, prj, "guard-noop", map[string]string{}, "key-2"))
	f.fail("Get", storage.KJob, 0)
	if _, err := svc.Jobs.Submit(alice, prj, "guard-noop", map[string]string{}, "key-2"); !guardIsInjected(err) {
		t.Fatalf("existing job read failure: %v", err)
	}
	if again := m(svc.Jobs.Submit(alice, prj, "guard-noop", map[string]string{}, "key-2")); again.ID != first.ID {
		t.Fatalf("idempotent resubmit: %s != %s", again.ID, first.ID)
	}
	f.fail("Create", storage.KJob, 0)
	if _, err := svc.Jobs.Submit(alice, prj, "guard-noop", map[string]string{}, ""); !guardIsInjected(err) {
		t.Fatalf("job write failure: %v", err)
	}
	c := m(svc.CancelJob(alice, job.ID))
	if c.State != domain.JobCancelled || !c.CancelRequested {
		t.Fatalf("cancelled queued job: %+v", c)
	}
	if again := m(svc.CancelJob(alice, job.ID)); again.State != domain.JobCancelled {
		t.Fatalf("cancel is idempotent: %+v", again)
	}
	if w := m(svc.WaitJob(alice, job.ID, time.Millisecond)); w.State != domain.JobCancelled {
		t.Fatalf("wait on a cancelled job: %+v", w)
	}
}

// SF-FR-10: quarantine reprocessing skips unknown and already reprocessed records and
// surfaces store failures; raw reads of unknown records are NOT_FOUND.
func TestGuardReprocessQuarantineFailures(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "wms_reservations.jsonl", "{\"event_id\":\"W-1\",\"external_order_id\":\"10482\",\"line_no\":\"1\",\"reserved_qty\":\"8\",\"ts\":\"2026-12-19T10:00:05Z\",\"undeclared\":\"x\"}\n")
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "guard-reprocess"}))
	wms := m(svc.CreateSource(alice, prj.ID, wmsSpec()))
	if _, err := svc.ReprocessQuarantine(alice, prj.ID, wms.ID, service.ReprocessRequest{}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("reprocess before approval: %v", err)
	}
	approveSrc(t, svc, alice, prj.ID, wms.ID)
	m(svc.Ingest(alice, prj.ID, wms.ID, 0))
	qs := m(svc.ListQuarantine(alice, prj.ID, wms.ID))
	if len(qs) != 1 {
		t.Fatalf("quarantine: %+v", qs)
	}
	if _, err := svc.GetQuarantineRaw(alice, prj.ID, wms.ID, "qr_missing"); code(err) != service.CodeNotFound {
		t.Fatalf("raw read of an unknown record: %v", err)
	}
	f := guardWrap(svc)
	f.fail("Get", storage.KArtifact, 0)
	if _, err := svc.GetQuarantineRaw(alice, prj.ID, wms.ID, qs[0].ID); code(err) != service.CodeNotFound {
		t.Fatalf("raw read with a missing artifact: %v", err)
	}
	for i, c := range []struct {
		op, kind string
		skip     int
	}{
		{"Get", storage.KSource, 0},
		{"List", storage.KQuarantine, 0},
		{"Get", storage.KProject, 0},
		{"Create", storage.KGap, 0},
		{"Get", storage.KSource, 1},
		{"Create", storage.KBatch, 0},
	} {
		f.clear()
		f.fail(c.op, c.kind, c.skip)
		if _, err := svc.ReprocessQuarantine(alice, prj.ID, wms.ID, service.ReprocessRequest{}); !guardIsInjected(err) {
			t.Fatalf("case %d (%s %s): %v", i, c.op, c.kind, err)
		}
	}
	f.clear()
	f.fail("Get", storage.KArtifact, 0)
	// Nothing left to reprocess: the expired raw record and the foreign id are both skipped.
	if _, err := svc.ReprocessQuarantine(alice, prj.ID, wms.ID, service.ReprocessRequest{IDs: []string{qs[0].ID, "qr_foreign"}}); code(err) != service.CodeInvalidInput || !strings.Contains(err.Error(), "2 record(s) skipped") {
		t.Fatalf("all skipped: %v", err)
	}
	f.clear()
	res := m(svc.ReprocessQuarantine(alice, prj.ID, wms.ID, service.ReprocessRequest{IDs: []string{qs[0].ID}}))
	if res.Reprocessed != 1 || res.Batch.Quarantined != 1 {
		t.Fatalf("reprocess with the unchanged spec quarantines anew: %+v", res)
	}
	if _, err := svc.ReprocessQuarantine(alice, prj.ID, wms.ID, service.ReprocessRequest{IDs: []string{qs[0].ID}}); code(err) != service.CodeInvalidInput {
		t.Fatalf("second reprocess of the same record: %v", err)
	}
}

func guardPtr[T any](v T) *T { return &v }
