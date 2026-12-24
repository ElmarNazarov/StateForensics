package service_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/plugins"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// svc2CAS is a file CAS whose reads can fail or return other bytes.
type svc2CAS struct {
	cas.FS
	putErr, getErr error
	corrupt        bool
}

func (c *svc2CAS) Put(ctx context.Context, ns string, b []byte) (string, error) {
	if c.putErr != nil {
		return "", c.putErr
	}
	return c.FS.Put(ctx, ns, b)
}

func (c *svc2CAS) Get(ctx context.Context, ns, digest string) ([]byte, error) {
	if c.getErr != nil {
		return nil, c.getErr
	}
	if c.corrupt {
		return []byte("svc2 corrupted bytes"), nil
	}
	return c.FS.Get(ctx, ns, digest)
}

// svc2KeyedSvc is a service with a synthetic signing key on a fault-wrapped file store.
func svc2KeyedSvc(t *testing.T) (*service.Service, *svc2Faults, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.NewFileStore(filepath.Join(dir, "meta"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	seed, _ := testKeyPair(t)
	svc := svcWithKey(t, st, dir, seed)
	return svc, svc2Wrap(svc), dir
}

// §17.3: anchoring and verifying the audit trail surface store failures; a forged anchor is
// reported as tampered; administrators only.
func TestSvc2AuditAnchorAndVerify(t *testing.T) {
	svc, f, _ := svc2KeyedSvc(t)
	ctx := context.Background()
	if _, err := svc.AnchorAuditNow(as("alice")); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin anchor: %v", err)
	}
	if _, err := svc.VerifyAuditNow(as("alice")); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin verify: %v", err)
	}
	if _, err := svc.AnchorAuditNow(admin()); code(err) != service.CodeConflict {
		t.Fatalf("anchor of an empty chain: %v", err)
	}
	auditSome(t, svc, 3)
	for _, op := range []string{"ListAuditAnchors", "AppendAuditAnchor"} {
		f.fail(op, "", 0)
		if _, err := svc.AnchorAuditNow(admin()); !svc2IsInjected(err) {
			t.Fatalf("%s failure: %v", op, err)
		}
	}
	for _, op := range []string{"AuditCheckpoint", "ListAudit", "ListAuditAnchors"} {
		f.fail(op, "", 0)
		if _, err := svc.VerifyAudit(ctx); !svc2IsInjected(err) {
			t.Fatalf("verify with %s failure: %v", op, err)
		}
	}
	f.fail("ListAudit", "", 0)
	if err := svc.VerifyAuditTrail(ctx); !svc2IsInjected(err) {
		t.Fatalf("trail with a read failure: %v", err)
	}
	a := m(svc.AnchorAuditNow(admin()))
	if again := m(svc.AnchorAudit(ctx, "interval")); again.Seq != a.Seq || again.Signature != a.Signature {
		t.Fatalf("re-anchoring the same head must return the stored anchor: %+v vs %+v", again, a)
	}
	rep := m(svc.VerifyAuditNow(admin()))
	if !rep.OK || rep.AnchoredSeq != a.Seq || rep.UnanchoredEvents != 0 {
		t.Fatalf("verified report: %+v", rep)
	}
	forged := a
	forged.Reason, forged.Signature = "on_demand", "AAAA"
	forged.Time = forged.Time.Add(time.Second)
	if err := svc.Store.AppendAuditAnchor(ctx, forged); err != nil {
		t.Fatal(err)
	}
	rep = m(svc.VerifyAudit(ctx))
	if rep.OK || rep.Status != service.AuditTampered {
		t.Fatalf("forged anchor: %+v", rep)
	}
	if err := svc.VerifyAuditTrail(ctx); err == nil || !strings.Contains(err.Error(), service.AuditTampered) {
		t.Fatalf("trail with a forged anchor: %v", err)
	}
}

// §17.3: audit retention failures are recorded as retention.error and never prune silently.
func TestSvc2AuditRetentionFailures(t *testing.T) {
	cases := []struct {
		name, op, kind string
		skip           int
	}{
		{"projects", "List", storage.KProject, 1},
		{"chain read", "ListAudit", "", 0},
		{"redact", "RedactAudit", "", 0},
		{"checkpoint", "AuditCheckpoint", "", 0},
		{"prune", "PruneAudit", "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc, f, _ := svc2KeyedSvc(t)
			svc.Cfg.AuditDays = 1
			alice := as("alice")
			old := fixed.Add(-48 * time.Hour)
			// Expired deployment-wide events at the head are pruned; expired project events
			// behind unexpired ones are redacted.
			appendAudit(t, svc, storage.GlobalProject, "test.first", old)
			prj := m(svc.CreateProject(alice, service.CreateProject{Name: "svc2-audit"}))
			setRetention(t, svc, prj.ID, func(r *domain.Retention) { r.AuditDays = 1 })
			held := m(svc.CreateProject(alice, service.CreateProject{Name: "svc2-held"}))
			setRetention(t, svc, held.ID, func(r *domain.Retention) { r.LegalHold = true })
			appendAudit(t, svc, prj.ID, "test.old", old)
			appendAudit(t, svc, held.ID, "test.held", old)
			appendAudit(t, svc, prj.ID, "test.old.behind", old)
			f.fail(c.op, c.kind, c.skip)
			out := svc.PurgeExpired(as("system"))
			f.clear()
			if out["audit_pruned"] > 0 && (c.op == "PruneAudit" || c.op == "AuditCheckpoint") {
				t.Fatalf("pruned despite the failure: %v", out)
			}
			found := false
			for _, e := range auditBySeq(t, svc) {
				found = found || (e.Action == "retention.error" && e.Object == "audit")
			}
			if !found {
				t.Fatalf("%s failure not recorded as retention.error (purge %v)", c.name, out)
			}
		})
	}
}

// §17.3: scheduled backups surface store and CAS failures and leave no partial manifest;
// restores reject malformed manifests and objects that do not hold their digest.
func TestSvc2ScheduledBackupFailures(t *testing.T) {
	svc := newSvc(t)
	f := svc2Wrap(svc)
	dir := t.TempDir()
	svc.Cfg.BackupDir = dir
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "svc2-backup"}))
	if _, err := svc.CAS.Put(context.Background(), "sanitized", []byte("svc2 evidence object")); err != nil {
		t.Fatal(err)
	}
	fs := svc.CAS.(cas.FS)
	svc.CAS = &svc2CAS{FS: fs, getErr: errors.New("svc2 disk read error")}
	if _, err := svc.ScheduledBackup(context.Background()); err == nil || !strings.Contains(err.Error(), "svc2 disk read error") {
		t.Fatalf("object copy failure: %v", err)
	}
	svc.CAS = &svc2CAS{FS: fs, corrupt: true}
	if _, err := svc.ScheduledBackup(context.Background()); err == nil || !strings.Contains(err.Error(), "does not match its digest") {
		t.Fatalf("corrupt object: %v", err)
	}
	svc.CAS = fs
	f.fail("Backup", "", 0)
	if _, err := svc.ScheduledBackup(context.Background()); !svc2IsInjected(err) {
		t.Fatalf("metadata backup failure: %v", err)
	}
	if names, _ := filepath.Glob(filepath.Join(dir, "sf-backup-*")); len(names) != 0 {
		t.Fatalf("a failed backup left files: %v", names)
	}
	info := m(svc.ScheduledBackup(context.Background()))
	if info.Objects == 0 || info.Path == "" {
		t.Fatalf("backup info: %+v", info)
	}
	if _, err := svc.RestoreScheduledBackup(alice, info.Path); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin restore: %v", err)
	}
	if _, err := svc.RestoreScheduledBackup(admin(), filepath.Join(dir, "sf-backup-missing.json")); code(err) != service.CodeInvalidInput {
		t.Fatalf("missing manifest: %v", err)
	}
	manifest := strings.TrimSuffix(info.Path, ".json") + ".cas"
	orig, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	digest := cas.Digest([]byte("svc2 evidence object"))
	hexd := strings.TrimPrefix(digest, "sha256:")
	other := "sha256:" + strings.Repeat("b", 64)
	if err := os.WriteFile(filepath.Join(dir, "cas", "sanitized", strings.Repeat("b", 64)), []byte("svc2 evidence object"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ line, frag string }{
		{"no-separator", "manifest line"},
		{"secrets " + digest, "manifest line"},
		{"sanitized sha256:XYZ", "unexpected CAS digest"},
		{"sanitized sha256:" + strings.Repeat("c", 64), "backup object"},
		{"sanitized " + other, "holds bytes of"},
	} {
		if err := os.WriteFile(manifest, []byte(c.line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.RestoreScheduledBackup(admin(), info.Path); err == nil || !strings.Contains(err.Error(), c.frag) {
			t.Fatalf("manifest %q: %v", c.line, err)
		}
	}
	if err := os.WriteFile(manifest, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	svc.CAS = &svc2CAS{FS: fs, putErr: errors.New("svc2 disk full")}
	if _, err := svc.RestoreScheduledBackup(admin(), info.Path); err == nil || !strings.Contains(err.Error(), "svc2 disk full") {
		t.Fatalf("CAS write failure on restore: %v", err)
	}
	svc.CAS = fs
	if err := os.Remove(info.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RestoreScheduledBackup(admin(), info.Path); err == nil {
		t.Fatal("restore without the metadata file must fail")
	}
	_ = hexd
	_ = prj
}

// §17.3: API backups and restores are admin-only and surface store failures.
func TestSvc2BackupRestoreFailures(t *testing.T) {
	svc := newSvc(t)
	f := svc2Wrap(svc)
	auditSome(t, svc, 2)
	var buf bytes.Buffer
	f.fail("Backup", "", 0)
	if err := svc.Backup(admin(), &buf); !svc2IsInjected(err) {
		t.Fatalf("backup failure: %v", err)
	}
	if err := svc.Backup(admin(), &buf); err != nil {
		t.Fatal(err)
	}
	snapshot := buf.Bytes()
	if err := svc.Restore(as("alice"), bytes.NewReader(snapshot)); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin restore: %v", err)
	}
	f.fail("ListAudit", "", 0)
	if err := svc.Restore(admin(), bytes.NewReader(snapshot)); !svc2IsInjected(err) {
		t.Fatalf("audit read failure: %v", err)
	}
	f.fail("Restore", "", 0)
	if err := svc.Restore(admin(), bytes.NewReader(snapshot)); !svc2IsInjected(err) {
		t.Fatalf("store restore failure: %v", err)
	}
	svc.CAS = &svc2CAS{FS: svc.CAS.(cas.FS), putErr: errors.New("svc2 archive write failed")}
	if err := svc.Restore(admin(), bytes.NewReader(snapshot)); err == nil || !strings.Contains(err.Error(), "svc2 archive write failed") {
		t.Fatalf("archive failure: %v", err)
	}
	if err := svc.Restore(admin(), errReaderSvc2{}); err == nil {
		t.Fatal("unreadable input accepted")
	}
}

type errReaderSvc2 struct{}

func (errReaderSvc2) Read([]byte) (int, error) { return 0, errors.New("svc2 read error") }

// §17.2: token issuance only narrows the caller's rights and validates its input.
func TestSvc2IssueTokenRules(t *testing.T) {
	svc, f, prj := svc2Project(t)
	src := m(svc.CreateSource(as("alice"), prj, erpSpec()))
	scoped := func(p auth.Principal) context.Context { return auth.With(context.Background(), &p) }
	user := auth.Principal{Subject: "alice", Kind: "user", Scopes: []string{"read"}, Projects: []string{prj}, Sources: []string{src.ID}}
	cases := []struct {
		name string
		ctx  context.Context
		req  service.TokenRequest
		want string
	}{
		{"other subject", as("alice"), service.TokenRequest{Subject: "bob"}, service.CodePolicyDenied},
		{"oidc subject", admin(), service.TokenRequest{Subject: auth.OIDCSubjectPrefix + "someone"}, service.CodePolicyDenied},
		{"bad subject", admin(), service.TokenRequest{Subject: "a b"}, service.CodeInvalidInput},
		{"admin scope", as("alice"), service.TokenRequest{Scopes: []string{"admin"}}, service.CodePolicyDenied},
		{"unknown scope", as("alice"), service.TokenRequest{Scopes: []string{"root"}}, service.CodeInvalidInput},
		{"wider scope", scoped(user), service.TokenRequest{Scopes: []string{"write"}}, service.CodePolicyDenied},
		{"wider project", scoped(user), service.TokenRequest{Projects: []string{"prj_other"}}, service.CodePolicyDenied},
		{"wider source", scoped(user), service.TokenRequest{Sources: []string{"src_other"}}, service.CodePolicyDenied},
		{"sources without projects", admin(), service.TokenRequest{Subject: "bot", Sources: []string{src.ID}}, service.CodeInvalidInput},
		{"foreign source", admin(), service.TokenRequest{Subject: "bot", Projects: []string{prj}, Sources: []string{"src_other"}}, service.CodeInvalidInput},
		{"ttl", admin(), service.TokenRequest{Subject: "bot", TTL: 10000 * time.Hour}, service.CodeInvalidInput},
	}
	for _, c := range cases {
		if _, _, err := svc.IssueTokenFor(c.ctx, c.req); code(err) != c.want {
			t.Errorf("%s: %v, want %s", c.name, err, c.want)
		}
	}
	expired := user
	expired.ExpiresAt = time.Now().Add(-time.Minute)
	if _, _, err := svc.IssueTokenFor(scoped(expired), service.TokenRequest{}); code(err) != service.CodeUnauthenticated {
		t.Fatalf("expired caller: %v", err)
	}
	_, tok, err := svc.IssueTokenFor(scoped(user), service.TokenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tok.Scopes) != 1 || tok.Scopes[0] != "read" || len(tok.Sources) != 1 || tok.Sources[0] != src.ID {
		t.Fatalf("inherited restrictions: %+v", tok)
	}
	_, forAlice, err := svc.IssueTokenFor(admin(), service.TokenRequest{Subject: "alice", Scopes: []string{"read"}, Projects: []string{prj}, Sources: []string{src.ID}})
	if err != nil || forAlice.Subject != "alice" {
		t.Fatalf("admin token for a member: %+v %v", forAlice, err)
	}
	if !hasAction(auditActions(t, svc, as("alice"), prj), "token.issue.for_member") {
		t.Fatal("token issued for a member is not visible in the member's project audit")
	}
	f.always("Create", storage.KToken).always("Put", storage.KToken)
	if _, _, err := svc.IssueTokenFor(as("alice"), service.TokenRequest{}); !svc2IsInjected(err) {
		t.Fatalf("mint failure: %v", err)
	}
}

// SF-FR-37: plugin registry operations surface store failures and refuse unknown, revoked or
// unexecutable plugins.
func TestSvc2PluginRegistryFailures(t *testing.T) {
	svc, _ := newLiteSvc(t)
	f := svc2Wrap(svc)
	man := installTransform(t, svc)
	root, other := asAdmin("admin-a"), asAdmin("admin-b")
	id := plugins.ID(man)
	if _, err := svc.RunPluginConformance(root, "nope@1.0.0"); code(err) != service.CodeNotFound {
		t.Fatalf("conformance of an unknown plugin: %v", err)
	}
	f.fail("Create", storage.KPlugin, 0)
	if _, err := svc.RegisterPlugin(root, man); !svc2IsInjected(err) {
		t.Fatalf("registration write failure: %v", err)
	}
	m(svc.RegisterPlugin(root, man))
	if _, err := svc.ListPluginConformance(as("alice"), id); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin conformance list: %v", err)
	}
	f.fail("Create", storage.KPluginConformance, 0)
	if _, err := svc.RunPluginConformance(root, id); !svc2IsInjected(err) {
		t.Fatalf("conformance write failure: %v", err)
	}
	run := m(svc.RunPluginConformance(root, id))
	f.fail("Get", storage.KPlugin, 0)
	if _, err := svc.ApprovePlugin(other, id, run.Digest); !svc2IsInjected(err) {
		t.Fatalf("approval read failure: %v", err)
	}
	f.fail("List", storage.KPluginConformance, 0)
	if _, err := svc.ApprovePlugin(other, id, run.Digest); !svc2IsInjected(err) {
		t.Fatalf("approval run lookup failure: %v", err)
	}
	if ps := m(svc.ListPlugins(as("alice"))); len(ps) != 1 {
		t.Fatalf("plugins: %+v", ps)
	}
	f.fail("List", storage.KPlugin, 0)
	if _, err := svc.LabPlugin(context.Background(), "svc2.action@1"); !svc2IsInjected(err) {
		t.Fatalf("lab plugin list failure: %v", err)
	}
	if _, err := svc.LabPlugin(context.Background(), "svc2.action@1"); code(err) != service.CodeNotFound {
		t.Fatalf("no lab plugin for the action: %v", err)
	}
	hostless := svc.Plugins
	svc.Plugins = nil
	if _, err := svc.RunPluginConformance(root, id); code(err) != service.CodeUnsupported {
		t.Fatalf("conformance without a plugin host: %v", err)
	}
	svc.Plugins = hostless
	m(svc.RevokePlugin(root, id))
	if _, err := svc.RunPluginConformance(root, id); code(err) != service.CodeConflict {
		t.Fatalf("conformance of a revoked plugin: %v", err)
	}
}

// §17.4: doctor reports an unreachable store, a store without schema and clock information,
// and CAS write, read and corruption failures.
func TestSvc2DoctorStoreAndCASFailures(t *testing.T) {
	svc, _ := doctorSvc(t)
	f := svc2Wrap(svc)
	byName := checksByName(svc.Doctor(context.Background()))
	if byName["schema-migrations"].Level != service.LevelWarn || byName["clock-skew"].Level != service.LevelWarn || byName["metadata-store"].Level != service.LevelOK {
		t.Fatalf("store without info: %+v %+v %+v", byName["metadata-store"], byName["schema-migrations"], byName["clock-skew"])
	}
	f.fail("Ping", "", 0)
	byName = checksByName(svc.Doctor(context.Background()))
	for _, n := range []string{"metadata-store", "schema-migrations", "clock-skew"} {
		if byName[n].Level != service.LevelFail {
			t.Errorf("%s with an unreachable store: %+v", n, byName[n])
		}
	}
	fs := svc.CAS.(cas.FS)
	for _, c := range []struct {
		cas  *svc2CAS
		frag string
	}{
		{&svc2CAS{FS: fs, putErr: errors.New("svc2 put")}, "write failed"},
		{&svc2CAS{FS: fs, getErr: errors.New("svc2 get")}, "read-back failed"},
		{&svc2CAS{FS: fs, corrupt: true}, "corruption"},
	} {
		svc.CAS = c.cas
		got := checksByName(svc.Doctor(context.Background()))["cas"]
		if got.Level != service.LevelFail || !strings.Contains(got.Detail, c.frag) {
			t.Errorf("cas %q: %+v", c.frag, got)
		}
	}
}

// §17.4: doctor reports the store schema level (newer than the build) and a large clock skew.
func TestSvc2DoctorSchemaAndSkew(t *testing.T) {
	svc, _ := doctorSvc(t)
	base := svc.Store
	svc.Store = infoStore{Store: base, info: storage.Info{Backend: "postgres", ServerVersion: "17.2", SchemaVersion: storage.ExpectedSchemaVersion() + 1, Now: time.Now().Add(-10 * time.Minute)}}
	byName := checksByName(svc.Doctor(context.Background()))
	if c := byName["schema-migrations"]; c.Level != service.LevelFail || !strings.Contains(c.Detail, "newer than this build") {
		t.Fatalf("newer schema: %+v", c)
	}
	if c := byName["clock-skew"]; c.Level != service.LevelFail {
		t.Fatalf("10 minute skew: %+v", c)
	}
}

// SF-FR-38: alert listing validates filters and surfaces store failures; alert counters read
// every project.
func TestSvc2AlertListingAndCounters(t *testing.T) {
	svc, f, prj := svc2Project(t)
	alice := as("alice")
	if _, _, err := svc.ListAlerts(alice, prj, service.AlertFilter{Severity: "fatal"}); code(err) != service.CodeInvalidInput {
		t.Fatalf("unknown severity: %v", err)
	}
	if _, _, err := svc.ListAlerts(alice, prj, service.AlertFilter{After: "bogus"}); code(err) != service.CodeInvalidInput {
		t.Fatalf("bad cursor: %v", err)
	}
	if as, _, err := svc.ListAlerts(alice, prj, service.AlertFilter{ScheduleID: "sch_x", Severity: domain.SeverityWarning, Limit: 1000}); err != nil || len(as) != 0 {
		t.Fatalf("filtered alerts: %v %v", as, err)
	}
	if _, _, err := svc.ListAlerts(as("mallory"), prj, service.AlertFilter{}); err == nil {
		t.Fatal("a non-member listed alerts")
	}
	f.fail("List", storage.KProject, 0)
	if _, err := svc.AlertCounters(context.Background()); !svc2IsInjected(err) {
		t.Fatalf("project list failure: %v", err)
	}
	f.fail("List", storage.KScheduleAlert, 0)
	if _, err := svc.AlertCounters(context.Background()); !svc2IsInjected(err) {
		t.Fatalf("alert list failure: %v", err)
	}
	if cs, err := svc.AlertCounters(context.Background()); err != nil || len(cs) != 0 {
		t.Fatalf("counters without alerts: %v %v", cs, err)
	}
}

// SF-FR-38: the last successful backup is recorded once and never moves backwards; a store
// failure is returned.
func TestSvc2RecordBackupSuccess(t *testing.T) {
	svc, f, _ := svc2Project(t)
	ctx := context.Background()
	f.fail("Update", "", 0)
	if err := svc.RecordBackupSuccess(ctx, fixed); !svc2IsInjected(err) {
		t.Fatalf("marker update failure: %v", err)
	}
	f.clear()
	f.fail("Create", "", 0)
	if err := svc.RecordBackupSuccess(ctx, fixed); !svc2IsInjected(err) {
		t.Fatalf("marker create failure: %v", err)
	}
	f.clear()
	if err := svc.RecordBackupSuccess(ctx, fixed); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordBackupSuccess(ctx, fixed.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
}

// Project limits: invalid budgets are refused and a store failure is returned.
func TestSvc2ProjectLimitsFailures(t *testing.T) {
	svc, f, prj := svc2Project(t)
	alice := as("alice")
	if _, err := svc.GetProjectLimits(as("mallory"), prj); err == nil {
		t.Fatal("a non-member read project limits")
	}
	if _, err := svc.SetProjectLimits(alice, prj, domain.ProjectLimits{ReconcileEventBudget: -1}); code(err) != service.CodeInvalidInput {
		t.Fatalf("negative budget: %v", err)
	}
	f.fail("Update", storage.KProject, 0)
	if _, err := svc.SetProjectLimits(alice, prj, domain.ProjectLimits{ReconcileEventBudget: 10}); !svc2IsInjected(err) {
		t.Fatalf("limits write failure: %v", err)
	}
}
