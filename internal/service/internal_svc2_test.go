package service

import (
	"context"
	"encoding/json"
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
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

var errSvc2Store = errors.New("svc2: store failure")

// svc2InStore fails the calls for which fail returns an error.
type svc2InStore struct {
	storage.Store
	fail func(op, kind string) error
}

func (f *svc2InStore) check(op, kind string) error {
	if f.fail == nil {
		return nil
	}
	return f.fail(op, kind)
}

func (f *svc2InStore) Create(ctx context.Context, kind, project, id string, v any) error {
	if err := f.check("Create", kind); err != nil {
		return err
	}
	return f.Store.Create(ctx, kind, project, id, v)
}

func (f *svc2InStore) List(ctx context.Context, kind, project string, q storage.ListQuery, out any) (string, error) {
	if err := f.check("List", kind); err != nil {
		return "", err
	}
	return f.Store.List(ctx, kind, project, q, out)
}

func (f *svc2InStore) Update(ctx context.Context, kind, project, id string, out any, fn func() error) error {
	if err := f.check("Update", kind); err != nil {
		return err
	}
	return f.Store.Update(ctx, kind, project, id, out, fn)
}

func (f *svc2InStore) Delete(ctx context.Context, kind, project, id string) error {
	if err := f.check("Delete", kind); err != nil {
		return err
	}
	return f.Store.Delete(ctx, kind, project, id)
}

// svc2FailingCAS refuses every write.
type svc2FailingCAS struct{ cas.Store }

func (svc2FailingCAS) Put(context.Context, string, []byte) (string, error) {
	return "", errors.New("svc2: cas write refused")
}

func svc2Only(op, kind string, err error) func(string, string) error {
	return func(o, k string) error {
		if o == op && (kind == "" || k == kind) {
			return err
		}
		return nil
	}
}

// SF-FR-38: alert severity: failures and confirmed mismatches are critical; incomplete
// coverage, open gaps, cancelled runs and warning categories are warnings; else info.
func TestSvc2AlertSeverity(t *testing.T) {
	cases := []struct {
		a    domain.ScheduleAlert
		want string
	}{
		{domain.ScheduleAlert{Status: domain.AlertFailed}, domain.SeverityCritical},
		{domain.ScheduleAlert{Status: domain.AlertCompleted, ByCategory: map[string]int{"CONFIRMED_MISMATCH": 1}}, domain.SeverityCritical},
		{domain.ScheduleAlert{Status: domain.AlertCancelled}, domain.SeverityWarning},
		{domain.ScheduleAlert{Status: domain.AlertCompleted, Coverage: domain.AlertCoverage{OpenGaps: 1}}, domain.SeverityWarning},
		{domain.ScheduleAlert{Status: domain.AlertCompleted, ByCategory: map[string]int{warnCategories[0]: 2}}, domain.SeverityWarning},
		{domain.ScheduleAlert{Status: domain.AlertCompleted}, domain.SeverityInfo},
	}
	for i, c := range cases {
		if got := alertSeverity(c.a); got != c.want {
			t.Errorf("case %d: %s, want %s", i, got, c.want)
		}
	}
}

// SF-FR-38: alert sequence allocation surfaces store failures, retries on conflicts and
// gives up with a CONFLICT; a failed alert write is audited; a repeated alert of one job and
// status is recorded once.
func TestSvc2AppendAlertFailures(t *testing.T) {
	s := newBareSvc(t)
	base := s.Store
	f := &svc2InStore{Store: base}
	s.Store = f
	ctx := context.Background()
	a := domain.ScheduleAlert{ProjectID: "prj_svc2", ScheduleID: "sch_1", JobID: "job_1", Status: domain.AlertCompleted, Severity: domain.SeverityInfo}
	f.fail = svc2Only("List", storage.KScheduleAlert, errSvc2Store)
	if _, err := s.appendAlert(ctx, a); !errors.Is(err, errSvc2Store) {
		t.Fatalf("list failure: %v", err)
	}
	f.fail = svc2Only("Create", storage.KScheduleAlert, errSvc2Store)
	if _, err := s.appendAlert(ctx, a); !errors.Is(err, errSvc2Store) {
		t.Fatalf("create failure: %v", err)
	}
	s.recordScheduleAlert(ctx, a)
	audit, _ := base.ListAudit(ctx, "*", 0, 0)
	found := false
	for _, e := range audit {
		found = found || e.Action == "schedule.alert_error"
	}
	if !found {
		t.Fatal("failed alert write not audited")
	}
	f.fail = svc2Only("Create", storage.KScheduleAlert, storage.ErrConflict)
	if _, err := s.appendAlert(ctx, a); svc2Code(err) != CodeConflict {
		t.Fatalf("persistent conflicts: %v", err)
	}
	f.fail = nil
	s.recordScheduleAlert(ctx, a)
	s.recordScheduleAlert(ctx, a)
	var got []domain.ScheduleAlert
	if _, err := base.List(ctx, storage.KScheduleAlert, "prj_svc2", storage.ListQuery{Limit: 10}, &got); err != nil || len(got) != 1 {
		t.Fatalf("deduplicated alerts: %d %v", len(got), err)
	}
	if got[0].Rules == nil || got[0].ByCategory == nil || got[0].Coverage.Incomplete == nil {
		t.Fatalf("alert collections must be empty, not null: %+v", got[0])
	}
}

// SF-FR-38: a run alert reports cancelled and failed runs, fills the rule version and hash
// from the rule set, and summarises coverage with sanitized source names and open gaps.
func TestSvc2RunAlertAndCoverage(t *testing.T) {
	s := newBareSvc(t)
	ctx := context.Background()
	prj := "prj_svc2"
	if err := s.Store.Put(ctx, storage.KRuleSet, prj, "rs_1", domain.RuleSet{ID: "rs_1", ProjectID: prj, Version: 3, Hash: "sha256:rules"}); err != nil {
		t.Fatal(err)
	}
	job := &domain.Job{ID: "job_1", ProjectID: prj}
	sc := domain.Schedule{ID: "sch_1", ProjectID: prj}
	req := ReconcileRequest{RuleSetID: "rs_1", Cutoff: "2026-12-19T10:00:00Z"}
	a := s.runAlert(ctx, sc, job, req, nil, context.Canceled)
	if a.Status != domain.AlertCancelled || a.ErrorCode != CodeInconclusive || a.RuleVersion != 3 || a.RuleHash != "sha256:rules" {
		t.Fatalf("cancelled run alert: %+v", a)
	}
	a = s.runAlert(ctx, sc, job, req, nil, Invalid("bad cutoff"))
	if a.Status != domain.AlertFailed || a.ErrorCode != CodeInvalidInput || a.Severity != domain.SeverityCritical {
		t.Fatalf("failed run alert: %+v", a)
	}
	if err := s.Store.Create(ctx, storage.KGap, prj, "gap_1", domain.Gap{ID: "gap_1", Source: "erp"}); err != nil {
		t.Fatal(err)
	}
	rec := domain.Reconciliation{Sources: []string{"erp"}, Completeness: map[string]any{
		"erp":          map[string]any{"status": "complete"},
		"Bad Name!":    map[string]any{"status": "partial"},
		"warehouse_01": "not-a-map",
	}}
	c := s.alertCoverage(ctx, prj, rec)
	if c.SourcesTotal != 3 || c.SourcesComplete != 1 || c.OpenGaps != 1 || len(c.Incomplete) != 2 {
		t.Fatalf("coverage: %+v", c)
	}
	names := map[string]string{}
	for _, x := range c.Incomplete {
		names[x.Source] = x.Status
	}
	if names["invalid-source-name"] != "partial" || names["warehouse_01"] != "unknown" {
		t.Fatalf("sanitized coverage: %+v", c.Incomplete)
	}
}

// Job handlers reject malformed stored input; a job without a principal runs as its
// creator; a queued job with a cancel request is cancelled instead of run; a handler panic
// fails the job; a draining worker claims nothing.
func TestSvc2JobExecutionEdges(t *testing.T) {
	s := newBareSvc(t)
	ctx := context.Background()
	for _, kind := range []string{"reconcile", "ingest", "rehearse", "experiment"} {
		if _, err := s.Jobs.handlers[kind](ctx, &domain.Job{Input: json.RawMessage("{")}); err == nil {
			t.Errorf("%s handler accepted malformed input", kind)
		}
	}
	if p := auth.From(s.systemCtx(ctx, &domain.Job{CreatedBy: "carol"})); p == nil || p.Subject != "carol" {
		t.Fatalf("system context principal: %+v", p)
	}
	if subject(ctx) != "system" {
		t.Fatal("calls without a principal act as system")
	}
	alice := auth.With(ctx, &auth.Principal{Subject: "alice", Kind: "user"})
	ran := false
	s.Jobs.Register("svc2-edge", func(context.Context, *domain.Job) (any, error) { ran = true; return nil, nil })
	job, err := s.Jobs.Submit(alice, "prj_svc2", "svc2-edge", map[string]string{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Store.Update(ctx, storage.KJob, storage.GlobalProject, job.ID, &job, func() error { job.CancelRequested = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if s.Jobs.execute(ctx, job.ID, "worker-svc2") || ran {
		t.Fatal("a cancelled queued job must not run")
	}
	var got domain.Job
	_ = s.Store.Get(ctx, storage.KJob, storage.GlobalProject, job.ID, &got)
	if got.State != domain.JobCancelled {
		t.Fatalf("state %s, want cancelled", got.State)
	}
	s.Jobs.Register("svc2-panic", func(context.Context, *domain.Job) (any, error) { panic("svc2 boom") })
	pj, err := s.Jobs.Submit(alice, "prj_svc2", "svc2-panic", map[string]string{}, "")
	if err != nil {
		t.Fatal(err)
	}
	draining, cancel := context.WithCancel(ctx)
	cancel()
	if s.Jobs.execute(draining, pj.ID, "worker-svc2") {
		t.Fatal("a draining worker claimed a job")
	}
	s.Jobs.execute(ctx, pj.ID, "worker-svc2")
	_ = s.Store.Get(ctx, storage.KJob, storage.GlobalProject, pj.ID, &got)
	if got.State != domain.JobFailed || !strings.Contains(got.Error, "handler panic") {
		t.Fatalf("panicking job: %s %q", got.State, got.Error)
	}
	if s.Jobs.execute(ctx, "job_missing", "worker-svc2") {
		t.Fatal("a missing job was claimed")
	}
}

// SF-FR-6: snapshot dedup rejects malformed canonical events; a complete read lists keys of
// the previous snapshot it no longer contains as deletions (by digest when unreferenced); a
// manifest that cannot be stored fails the read.
func TestSvc2SnapshotDedupEdges(t *testing.T) {
	if _, _, _, err := snapshotRowDigest(json.RawMessage("{"), false); err == nil {
		t.Fatal("malformed event accepted")
	}
	dd := &snapshotDedup{baseline: map[string]string{}, refs: map[string]string{}, seen: map[string]string{}, prev: map[string]bool{"order\x1fk-gone": true}}
	if _, err := dd.observe(json.RawMessage("["), false); err == nil {
		t.Fatal("malformed row accepted")
	}
	s := newBareSvc(t)
	batch := domain.IngestBatch{Boundary: map[string]string{}}
	if err := s.finishSnapshotDedup(context.Background(), "prj_svc2", dd, &batch, true); err != nil {
		t.Fatal(err)
	}
	if batch.Deleted != 1 || batch.Boundary["membership_digest"] == "" {
		t.Fatalf("deletion of an unreferenced key: %+v", batch)
	}
	s.CAS = svc2FailingCAS{Store: s.CAS}
	if err := s.finishSnapshotDedup(context.Background(), "prj_svc2", dd, &batch, true); err == nil {
		t.Fatal("membership manifest write failure ignored")
	}
}

// SF-FR-37: a plugin is usable only when registered, not revoked, approved, of the right
// kind, matching its pin, enabled for the project and executable by a configured host.
func TestSvc2UsablePlugin(t *testing.T) {
	s := newBareSvc(t)
	ctx := context.Background()
	put := func(m domain.PluginManifest) string {
		id := plugins.ID(m)
		if err := s.Store.Put(ctx, storage.KPlugin, storage.GlobalProject, id, m); err != nil {
			t.Fatal(err)
		}
		return id
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	ok := domain.PluginManifest{Name: "mapper", Version: "1.0.0", Kind: plugins.KindTransform, Digest: digest, Approved: true, ConformanceDigest: "sha256:c", Projects: []string{"prj_a"}}
	revoked := ok
	revoked.Name, revoked.Revoked = "revoked", true
	unapproved := ok
	unapproved.Name, unapproved.Approved = "unapproved", false
	idOK, idRev, idUn := put(ok), put(revoked), put(unapproved)
	cases := []struct {
		id, kind, project, pin, want string
	}{
		{"missing@1.0.0", plugins.KindTransform, "", "", CodeApprovalRequired},
		{idRev, plugins.KindTransform, "", "", CodePolicyDenied},
		{idUn, plugins.KindTransform, "", "", CodeApprovalRequired},
		{idOK, plugins.KindLabAdapter, "", "", CodePolicyDenied},
		{idOK, plugins.KindTransform, "", "sha256:" + strings.Repeat("b", 64), CodePolicyDenied},
		{idOK, plugins.KindTransform, "prj_b", "", CodePolicyDenied},
		{idOK, plugins.KindTransform, "prj_a", digest, CodeUnsupported},
	}
	for i, c := range cases {
		if _, err := s.usablePlugin(ctx, c.id, c.kind, c.project, c.pin); svc2Code(err) != c.want {
			t.Errorf("case %d: %v, want %s", i, err, c.want)
		}
	}
	lab := domain.PluginManifest{Name: "labby", Version: "1.0.0", Kind: plugins.KindLabAdapter, Digest: digest, Approved: true, ConformanceDigest: "sha256:c", Actions: []string{"svc2.retry@1"}}
	put(lab)
	if _, err := s.LabPlugin(ctx, "svc2.retry@1"); svc2Code(err) != CodeUnsupported {
		t.Fatalf("lab plugin without a host: %v", err)
	}
}

// The engine record schema carries units, scales, raw source names, null tokens and
// collection item types; defaults are UTC and dst=reject.
func TestSvc2RecordSchema(t *testing.T) {
	two, three := 2, 3
	spec := domain.SourceSpec{SchemaVersion: "v1", Keys: map[string][]string{"o": {"id"}}, Fields: map[string]domain.FieldDef{
		"id":     {Type: "id"},
		"amount": {Type: "decimal", Unit: "EUR", Scale: &two, Source: "AMT", NullTokens: []string{"-"}},
		"sizes":  {Type: "list", Items: &domain.FieldDef{Type: "decimal", Unit: "cm", Scale: &three, NullTokens: []string{"n/a"}}},
	}}
	rs := recordSchema(spec, "o")
	fields := rs["fields"].(map[string]any)
	amt := fields["amount"].(map[string]any)
	if amt["unit"] != "EUR" || amt["scale"] != 2 || amt["source"] != "AMT" || len(amt["nullTokens"].([]string)) != 1 {
		t.Fatalf("amount schema: %+v", amt)
	}
	item := fields["sizes"].(map[string]any)["items"].(map[string]any)
	if item["unit"] != "cm" || item["scale"] != 3 || len(item["nullTokens"].([]string)) != 1 {
		t.Fatalf("item schema: %+v", item)
	}
	pol := rs["policy"].(map[string]any)
	if pol["zone"] != "UTC" || pol["dst"] != "reject" {
		t.Fatalf("policy defaults: %+v", pol)
	}
}

// §17.4: the source secrets check names stored sources whose secretRef cannot resolve and
// reports a store failure.
func TestSvc2SourceSecretsCheck(t *testing.T) {
	s := newBareSvc(t)
	ctx := context.Background()
	prj := "prj_01jabcdefghjkmnpqrstvwxyz0"
	mk := func(id, ref string, revoked bool) {
		src := domain.Source{ID: id, ProjectID: prj, Revoked: revoked, Spec: domain.SourceSpec{SourceID: id, SecretRef: ref}}
		if err := s.Store.Put(ctx, storage.KSource, prj, id, src); err != nil {
			t.Fatal(err)
		}
	}
	mk("missing_file", "file://wh.key", false)
	mk("escape", "file://../../etc/passwd", false)
	mk("revoked", "env://SF_SECRET_OTHER", true)
	mk("none", "", false)
	name, ok, detail := s.sourceSecretsCheck(ctx)
	if name != "source-secrets" || ok || !strings.Contains(detail, "missing_file") || !strings.Contains(detail, "escape") || strings.Contains(detail, "revoked") {
		t.Fatalf("secrets check: %v %q", ok, detail)
	}
	for i := 0; i < 22; i++ {
		mk("bad_"+string(rune('a'+i)), "file://absent-"+string(rune('a'+i)), false)
	}
	if _, _, detail := s.sourceSecretsCheck(ctx); !strings.Contains(detail, "more") {
		t.Fatalf("long list is truncated: %q", detail)
	}
	s.Store = &svc2InStore{Store: s.Store, fail: svc2Only("List", storage.KSource, errSvc2Store)}
	if _, ok, detail := s.sourceSecretsCheck(ctx); ok || !strings.Contains(detail, "cannot list sources") {
		t.Fatalf("list failure: %v %q", ok, detail)
	}
}

// Service plumbing: connector environments of invalid project ids get no file secrets; a
// configured nonce store wins; artifacts are not recorded when the CAS or the store fails;
// a temp directory needs a writable data directory.
func TestSvc2ServicePlumbing(t *testing.T) {
	s := newBareSvc(t)
	ctx := context.Background()
	for _, p := range []string{"", "a/b", "x.y"} {
		if es := s.sourceEnv(p).Secrets.(sources.EnvSecrets); es.FileRoot != "" || !es.Scoped {
			t.Fatalf("project %q: file secrets root %q", p, es.FileRoot)
		}
	}
	custom := storeNonces{st: s.Store, project: "custom"}
	s.Nonces = custom
	if s.nonceStore("prj_x") != custom {
		t.Fatal("configured nonce store not used")
	}
	s.Nonces = nil
	orig := s.CAS
	s.CAS = svc2FailingCAS{Store: orig}
	if _, err := s.putArtifact(ctx, "prj_svc2", "test", "sanitized", []byte("x"), time.Hour); err == nil {
		t.Fatal("CAS failure ignored")
	}
	s.CAS = orig
	s.Store = &svc2InStore{Store: s.Store, fail: svc2Only("Create", storage.KArtifact, errSvc2Store)}
	if _, err := s.putArtifact(ctx, "prj_svc2", "test", "sanitized", []byte("x"), time.Hour); !errors.Is(err, errSvc2Store) {
		t.Fatalf("artifact record failure: %v", err)
	}
	f := filepath.Join(t.TempDir(), "data-file")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Cfg.DataDir = f
	if _, err := s.tempDir(); err == nil {
		t.Fatal("temp dir under a file must fail")
	}
}

// SF-FR-9: webhook replay records: a fresh key is recorded, a repeat within its TTL is a
// replay, an expired key is renewed, store failures are returned, releasing an unknown key
// is not an error, and expired records are purged.
func TestSvc2WebhookNonces(t *testing.T) {
	s := newBareSvc(t)
	ctx := context.Background()
	n := storeNonces{st: s.Store, project: "prj_svc2"}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	if seen, err := n.Seen(ctx, "k1", time.Minute, now); seen || err != nil {
		t.Fatalf("fresh key: %v %v", seen, err)
	}
	if seen, err := n.Seen(ctx, "k1", time.Minute, now.Add(time.Second)); !seen || err != nil {
		t.Fatalf("replay: %v %v", seen, err)
	}
	if seen, err := n.Seen(ctx, "k1", time.Minute, now.Add(2*time.Minute)); seen || err != nil {
		t.Fatalf("expired key renewed: %v %v", seen, err)
	}
	if err := n.Release(ctx, "never-recorded"); err != nil {
		t.Fatalf("release of an unknown key: %v", err)
	}
	bad := storeNonces{st: &svc2InStore{Store: s.Store, fail: svc2Only("Create", "", errSvc2Store)}, project: "prj_svc2"}
	if _, err := bad.Seen(ctx, "k2", time.Minute, now); !errors.Is(err, errSvc2Store) {
		t.Fatalf("create failure: %v", err)
	}
	bad.st = &svc2InStore{Store: s.Store, fail: svc2Only("Update", "", errSvc2Store)}
	if _, err := bad.Seen(ctx, "k1", time.Minute, now); !errors.Is(err, errSvc2Store) {
		t.Fatalf("renew failure: %v", err)
	}
	bad.st = &svc2InStore{Store: s.Store, fail: svc2Only("Delete", "", errSvc2Store)}
	if err := bad.Release(ctx, "k1"); !errors.Is(err, errSvc2Store) {
		t.Fatalf("release failure: %v", err)
	}
	s.Now = func() time.Time { return now.Add(time.Hour) }
	if got := s.purgeWebhookNonces(ctx, "prj_svc2"); got != 1 {
		t.Fatalf("purged %d expired nonces, want 1", got)
	}
}

// SF-FR-38: store-derived gauges report the collection as down when the store cannot be read.
func TestSvc2StateMetricsStoreFailure(t *testing.T) {
	s := newBareSvc(t)
	s.Store = &svc2InStore{Store: s.Store, fail: svc2Only("List", "", errSvc2Store)}
	if err := s.EnableStateMetrics(0); err != nil {
		t.Fatal(err)
	}
	if v := telemetrytest.Value(t, s.Metrics.Registry(), telemetry.MStateUp, nil); v != 0 {
		t.Fatalf("state metrics up = %v with an unreadable store", v)
	}
}
