package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// pathsCode returns the service error code err maps to ("" for nil).
func pathsCode(err error) string {
	if err == nil {
		return ""
	}
	return AsError(err).Code
}

func pathsAs(subject string) context.Context {
	return auth.With(context.Background(), &auth.Principal{Subject: subject, Kind: "user"})
}

// pathsRuleSpec is a rule document that reads the given sources through one entity type.
func pathsRuleSpec(t *testing.T, sources ...string) json.RawMessage {
	t.Helper()
	srcs := map[string]any{}
	for _, s := range sources {
		srcs[s] = map[string]any{"type": "x"}
	}
	et, _ := json.Marshal(map[string]any{"order_line": map[string]any{"sources": srcs}})
	spec, err := json.Marshal(RuleDoc{Name: "r", EntityTypes: et, Invariants: json.RawMessage("[]")})
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

// pathsSchedEnv is a project with an owner (alice), a developer (dev) and a reviewer (rev), an
// approved rule set reading source "erp", and an approved source "erp". Jobs are queued.
type pathsSchedEnv struct {
	s       *Service
	now     *time.Time
	project string
	rs      domain.RuleSet
	src     domain.Source
}

func pathsNewSchedEnv(t *testing.T) *pathsSchedEnv {
	t.Helper()
	s := newBareSvc(t)
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	ctx := context.Background()
	prj, err := s.CreateProject(pathsAs("alice"), CreateProject{Name: "paths-sched"})
	if err != nil {
		t.Fatal(err)
	}
	for sub, role := range map[string]domain.Role{"dev": domain.RoleDeveloper, "rev": domain.RoleReviewer} {
		if err := s.AddMember(pathsAs("alice"), prj.ID, sub, role); err != nil {
			t.Fatal(err)
		}
	}
	rs := domain.RuleSet{ID: "rs_paths", ProjectID: prj.ID, Name: "r", Version: 1, Status: "approved", Spec: pathsRuleSpec(t, "erp"), Hash: "h1", CreatedBy: "dev", CreatedAt: now}
	if err := s.Store.Put(ctx, storage.KRuleSet, prj.ID, rs.ID, rs); err != nil {
		t.Fatal(err)
	}
	src := domain.Source{ID: "src_paths", ProjectID: prj.ID, Spec: domain.SourceSpec{SourceID: "erp"}, Approved: true}
	if err := s.Store.Put(ctx, storage.KSource, prj.ID, src.ID, src); err != nil {
		t.Fatal(err)
	}
	return &pathsSchedEnv{s: s, now: &now, project: prj.ID, rs: rs, src: src}
}

// approved creates a schedule as dev and approves it as rev.
func (e *pathsSchedEnv) approved(t *testing.T) domain.Schedule {
	t.Helper()
	sc, err := e.s.CreateSchedule(pathsAs("dev"), e.project, ScheduleRequest{RuleSetID: e.rs.ID, IntervalSeconds: 60, BudgetRuns: 3})
	if err != nil {
		t.Fatal(err)
	}
	sc, err = e.s.ApproveSchedule(pathsAs("rev"), e.project, sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

func (e *pathsSchedEnv) schedule(t *testing.T, id string) domain.Schedule {
	t.Helper()
	var sc domain.Schedule
	if err := e.s.Store.Get(context.Background(), storage.KSchedule, e.project, id, &sc); err != nil {
		t.Fatal(err)
	}
	return sc
}

func (e *pathsSchedEnv) auditCount(t *testing.T, action string) int {
	t.Helper()
	evs, err := e.s.Audit(pathsAs("alice"), e.project, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Action == action {
			n++
		}
	}
	return n
}

// CreateSchedule validates authority, interval, budget and the rule set (SF-FR-37).
func TestPathsCreateScheduleValidation(t *testing.T) {
	e := pathsNewSchedEnv(t)
	dev := pathsAs("dev")
	cases := []struct {
		name string
		ctx  context.Context
		req  ScheduleRequest
		want string
	}{
		{"non-member", pathsAs("mallory"), ScheduleRequest{RuleSetID: e.rs.ID, IntervalSeconds: 60, BudgetRuns: 1}, CodeNotFound},
		{"interval too short", dev, ScheduleRequest{RuleSetID: e.rs.ID, IntervalSeconds: 59, BudgetRuns: 1}, CodeInvalidInput},
		{"interval too long", dev, ScheduleRequest{RuleSetID: e.rs.ID, IntervalSeconds: 31*24*3600 + 1, BudgetRuns: 1}, CodeInvalidInput},
		{"zero budget", dev, ScheduleRequest{RuleSetID: e.rs.ID, IntervalSeconds: 60, BudgetRuns: 0}, CodeInvalidInput},
		{"budget too large", dev, ScheduleRequest{RuleSetID: e.rs.ID, IntervalSeconds: 60, BudgetRuns: 100001}, CodeInvalidInput},
		{"unknown rule set", dev, ScheduleRequest{RuleSetID: "rs_missing", IntervalSeconds: 60, BudgetRuns: 1}, CodeNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := e.s.CreateSchedule(c.ctx, e.project, c.req)
			if got := pathsCode(err); got != c.want {
				t.Fatalf("code = %q (%v), want %q", got, err, c.want)
			}
		})
	}
	sc, err := e.s.CreateSchedule(dev, e.project, ScheduleRequest{RuleSetID: e.rs.ID, IntervalSeconds: 120, BudgetRuns: 2})
	if err != nil {
		t.Fatal(err)
	}
	if sc.RunAs != "svc:schedule:"+sc.ID || sc.CreatedBy != "dev" || !sc.NextRun.Equal(e.now.Add(2*time.Minute)) || sc.Approved {
		t.Fatalf("created schedule: %+v", sc)
	}
	// A non-member cannot even learn that the project exists.
	if _, err := e.s.ListSchedules(pathsAs("mallory"), e.project); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member listing schedules: %v", err)
	}
}

// The schedule HMAC key comes from SF_SCHEDULE_SIGNING_KEY, else is derived from the bundle
// signing seed, else is a key file under the data directory; malformed keys are refused.
func TestPathsScheduleKeySources(t *testing.T) {
	key32 := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	short := base64.StdEncoding.EncodeToString([]byte("short"))
	mk := func(cfg Config) *Service { s := newBareSvc(t); s.Cfg = cfg; return s }

	k, err := mk(Config{ScheduleKey: key32}).scheduleKey()
	if err != nil || string(k) != strings.Repeat("k", 32) {
		t.Fatalf("explicit key: %q %v", k, err)
	}
	for _, bad := range []string{short, "not base64!"} {
		if _, err := mk(Config{ScheduleKey: bad}).scheduleKey(); err == nil || !strings.Contains(err.Error(), "SF_SCHEDULE_SIGNING_KEY") {
			t.Fatalf("bad schedule key %q: %v", bad, err)
		}
		if _, err := mk(Config{SigningKey: bad}).scheduleKey(); err == nil || !strings.Contains(err.Error(), "SF_BUNDLE_SIGNING_KEY") {
			t.Fatalf("bad signing seed %q: %v", bad, err)
		}
	}
	d1, err := mk(Config{SigningKey: key32}).scheduleKey()
	if err != nil || len(d1) != 32 || string(d1) == strings.Repeat("k", 32) {
		t.Fatalf("derived key must be an HMAC of the seed, not the seed: %x %v", d1, err)
	}
	d2, _ := mk(Config{SigningKey: key32}).scheduleKey()
	if string(d1) != string(d2) {
		t.Fatal("derived key must be deterministic across replicas")
	}
	if _, err := mk(Config{}).scheduleKey(); err == nil || !strings.Contains(err.Error(), "no schedule signing key") {
		t.Fatalf("no key source: %v", err)
	}
	// Without a key, approval fails and the signature cannot be computed.
	s := mk(Config{})
	if _, err := s.scheduleSig(domain.Schedule{ID: "x"}); err == nil {
		t.Fatal("signature without a key must fail")
	}
	if s.scheduleSigValid(domain.Schedule{ID: "x", Signature: "hmac-sha256:00"}) {
		t.Fatal("signature must not validate without a key")
	}
	// A data-directory key is generated once and reused (cached on the service too).
	dir := t.TempDir()
	s1 := mk(Config{DataDir: dir})
	a, err := s1.scheduleKey()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s1.scheduleKey()
	c, err := mk(Config{DataDir: dir}).scheduleKey()
	if err != nil || string(a) != string(b) || string(a) != string(c) {
		t.Fatalf("data-dir key not stable: %v", err)
	}
	// A data directory whose keys path is a file cannot hold the key.
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, "keys"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mk(Config{DataDir: blocked}).scheduleKey(); err == nil {
		t.Fatal("key under a non-directory must fail")
	}
}

// A truncated or garbled key file is reported, never silently replaced.
func TestPathsKeyFileUnreadableIsAnError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "k.key")
	if err := os.WriteFile(p, []byte(base64.StdEncoding.EncodeToString([]byte("tiny"))+"\r\n "), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateKeyFile(p); err == nil || !strings.Contains(err.Error(), "unreadable or too short") {
		t.Fatalf("short key file: %v", err)
	}
	raw, _ := os.ReadFile(p)
	if !strings.HasSuffix(string(raw), "\r\n ") {
		t.Fatal("an unreadable key file must be left untouched")
	}
	if got := string(trimNL([]byte("ab\n\r \n"))); got != "ab" {
		t.Fatalf("trimNL = %q", got)
	}
}

// Approval requires authority, an existing schedule, approved and unrevoked sources, a key
// and an unrevoked schedule.
func TestPathsApproveScheduleRefusals(t *testing.T) {
	e := pathsNewSchedEnv(t)
	sc, err := e.s.CreateSchedule(pathsAs("dev"), e.project, ScheduleRequest{RuleSetID: e.rs.ID, IntervalSeconds: 60, BudgetRuns: 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.ApproveSchedule(pathsAs("dev"), e.project, sc.ID); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("developer approving: %v", err)
	}
	if _, err := e.s.ApproveSchedule(pathsAs("rev"), e.project, "sch_missing"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing schedule: %v", err)
	}
	ctx := context.Background()
	// Source unapproved, then revoked: approval refused naming the reason.
	for _, c := range []struct {
		mut  func(*domain.Source)
		want string
	}{
		{func(s *domain.Source) { s.Approved = false }, reasonSourceUnavailable},
		{func(s *domain.Source) { s.Approved, s.Revoked = true, true }, reasonSourceRevoked},
	} {
		src := e.src
		c.mut(&src)
		if err := e.s.Store.Put(ctx, storage.KSource, e.project, src.ID, src); err != nil {
			t.Fatal(err)
		}
		_, err := e.s.ApproveSchedule(pathsAs("rev"), e.project, sc.ID)
		if pathsCode(err) != CodeApprovalRequired || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("source problem %s: %v", c.want, err)
		}
	}
	if err := e.s.Store.Put(ctx, storage.KSource, e.project, e.src.ID, e.src); err != nil {
		t.Fatal(err)
	}
	// Revoked schedules cannot be re-approved.
	if _, err := e.s.RevokeSchedule(pathsAs("dev"), e.project, sc.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.ApproveSchedule(pathsAs("rev"), e.project, sc.ID); pathsCode(err) != CodeConflict {
		t.Fatalf("approving a revoked schedule: %v", err)
	}
	// Without any signing key the approval fails before anything is stored.
	sc2, err := e.s.CreateSchedule(pathsAs("dev"), e.project, ScheduleRequest{RuleSetID: e.rs.ID, IntervalSeconds: 60, BudgetRuns: 3})
	if err != nil {
		t.Fatal(err)
	}
	e.s.Cfg.DataDir = ""
	e.s.schedKey = nil
	if _, err := e.s.ApproveSchedule(pathsAs("rev"), e.project, sc2.ID); err == nil || !strings.Contains(err.Error(), "no schedule signing key") {
		t.Fatalf("approval without key: %v", err)
	}
	if got := e.schedule(t, sc2.ID); got.Approved || got.Signature != "" {
		t.Fatalf("schedule changed without a key: %+v", got)
	}
}

// Revoking cancels queued runs of that schedule only, is idempotent and needs authority.
func TestPathsRevokeScheduleCancelsItsQueuedRuns(t *testing.T) {
	e := pathsNewSchedEnv(t)
	ctx := context.Background()
	if _, err := e.s.RevokeSchedule(pathsAs("mallory"), e.project, "x"); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member revoke: %v", err)
	}
	if _, err := e.s.RevokeSchedule(pathsAs("dev"), e.project, "sch_missing"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("revoke missing: %v", err)
	}
	sc := e.approved(t)
	*e.now = e.now.Add(2 * time.Minute)
	if n := e.s.TickSchedules(ctx); n != 1 {
		t.Fatalf("tick ran %d", n)
	}
	// An unrelated queued reconcile job and a finished one must not be touched.
	other, err := e.s.Jobs.Submit(pathsAs("dev"), e.project, "reconcile", ReconcileRequest{RuleSetID: e.rs.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	done := domain.Job{ID: "job_paths_done", ProjectID: e.project, Kind: "reconcile", State: domain.JobSucceeded, Input: json.RawMessage(`{"schedule_id":"` + sc.ID + `"}`)}
	if err := e.s.Store.Put(ctx, storage.KJob, storage.GlobalProject, done.ID, done); err != nil {
		t.Fatal(err)
	}
	// A running run of the schedule gets a cancel request and its in-process cancel is fired.
	running := domain.Job{ID: "job_paths_running", ProjectID: e.project, Kind: "reconcile", State: domain.JobRunning, Input: json.RawMessage(`{"schedule_id":"` + sc.ID + `"}`)}
	if err := e.s.Store.Put(ctx, storage.KJob, storage.GlobalProject, running.ID, running); err != nil {
		t.Fatal(err)
	}
	fired := false
	e.s.Jobs.mu.Lock()
	e.s.Jobs.cancels[running.ID] = func() { fired = true }
	e.s.Jobs.mu.Unlock()

	got, err := e.s.RevokeSchedule(pathsAs("dev"), e.project, sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Revoked || got.RevokedBy != "dev" || got.RevokedAt == nil {
		t.Fatalf("revoked schedule: %+v", got)
	}
	var jobs []domain.Job
	if err := listAll(ctx, e.s.Store, storage.KJob, storage.GlobalProject, map[string]any{"project_id": e.project}, &jobs); err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		var in ReconcileRequest
		_ = json.Unmarshal(j.Input, &in)
		switch {
		case j.ID == other.ID || j.ID == done.ID:
			if j.CancelRequested {
				t.Fatalf("unrelated job %s cancelled", j.ID)
			}
		case j.ID == running.ID:
			if !j.CancelRequested || j.State != domain.JobRunning {
				t.Fatalf("running run: %+v", j)
			}
		case in.ScheduleID == sc.ID:
			if j.State != domain.JobCancelled || j.ErrorCode != CodeInconclusive || !strings.Contains(j.Error, reasonScheduleRevoked) {
				t.Fatalf("queued run: %+v", j)
			}
		}
	}
	if !fired {
		t.Fatal("in-process cancel of the running run was not fired")
	}
	if e.auditCount(t, "job.cancel") != 2 {
		t.Fatalf("job.cancel audits = %d", e.auditCount(t, "job.cancel"))
	}
	// The worker observes the cancellation; revoking again then keeps the first revoker and
	// cancels nothing more.
	running.State, running.CancelRequested = domain.JobCancelled, true
	if err := e.s.Store.Put(ctx, storage.KJob, storage.GlobalProject, running.ID, running); err != nil {
		t.Fatal(err)
	}
	again, err := e.s.RevokeSchedule(pathsAs("alice"), e.project, sc.ID)
	if err != nil || again.RevokedBy != "dev" {
		t.Fatalf("second revoke: %+v %v", again, err)
	}
	if e.auditCount(t, "job.cancel") != 2 {
		t.Fatal("second revoke cancelled jobs again")
	}
}

// Revoking a source suspends every unrevoked schedule reading it, alerts, and approving the
// schedule again resumes it (SF-FR-37).
func TestPathsSourceRevocationSuspendsDependentSchedules(t *testing.T) {
	e := pathsNewSchedEnv(t)
	ctx := context.Background()
	sc := e.approved(t)
	// A schedule on a rule set reading another source, and one on an unreadable rule set.
	other := domain.RuleSet{ID: "rs_paths_other", ProjectID: e.project, Name: "o", Version: 1, Status: "approved", Spec: pathsRuleSpec(t, "wms"), Hash: "h2", CreatedBy: "dev", CreatedAt: *e.now}
	broken := domain.RuleSet{ID: "rs_paths_broken", ProjectID: e.project, Name: "b", Version: 1, Status: "approved", Spec: json.RawMessage(`{"entityTypes":5}`), CreatedBy: "dev", CreatedAt: *e.now}
	for _, rs := range []domain.RuleSet{other, broken} {
		if err := e.s.Store.Put(ctx, storage.KRuleSet, e.project, rs.ID, rs); err != nil {
			t.Fatal(err)
		}
	}
	for _, rsID := range []string{other.ID, broken.ID, "rs_paths_gone"} {
		x := domain.Schedule{ID: "sch_paths_" + rsID, ProjectID: e.project, RuleSetID: rsID, IntervalSeconds: 60, BudgetRuns: 1, NextRun: *e.now}
		if err := e.s.Store.Put(ctx, storage.KSchedule, e.project, x.ID, x); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.s.suspendSchedulesForSource(ctx, e.project, "erp", reasonSourceRevoked); n != 1 {
		t.Fatalf("suspended %d schedules, want 1", n)
	}
	got := e.schedule(t, sc.ID)
	if !got.Suspended || got.SuspendedReason != reasonSourceRevoked || got.SuspendedAt == nil {
		t.Fatalf("schedule not suspended: %+v", got)
	}
	// Suspending twice changes nothing.
	if n := e.s.suspendSchedulesForSource(ctx, e.project, "erp", reasonSourceRevoked); n != 0 {
		t.Fatalf("second suspension counted %d", n)
	}
	alerts, _, err := e.s.ListAlerts(pathsAs("alice"), e.project, AlertFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].Status != domain.AlertSuspended || alerts[0].Reason != reasonSourceRevoked {
		t.Fatalf("suspension alert: %+v", alerts)
	}
	// A suspended schedule is not run by the ticker.
	*e.now = e.now.Add(5 * time.Minute)
	if n := e.s.TickSchedules(ctx); n != 0 {
		t.Fatalf("suspended schedule ran %d", n)
	}
	resumed, err := e.s.ApproveSchedule(pathsAs("rev"), e.project, sc.ID)
	if err != nil || resumed.Suspended || resumed.SuspendedReason != "" {
		t.Fatalf("re-approval must resume: %+v %v", resumed, err)
	}
}

// ruleSetSources and scheduleSourcesProblem: empty specs read nothing, malformed specs are
// unreadable, missing sources are unavailable.
func TestPathsRuleSetSourcesAndProblems(t *testing.T) {
	e := pathsNewSchedEnv(t)
	ctx := context.Background()
	if n, err := ruleSetSources(domain.RuleSet{}); err != nil || n != nil {
		t.Fatalf("empty spec: %v %v", n, err)
	}
	if n, err := ruleSetSources(domain.RuleSet{Spec: json.RawMessage(`{"name":"x"}`)}); err != nil || n != nil {
		t.Fatalf("no entity types: %v %v", n, err)
	}
	if _, err := ruleSetSources(domain.RuleSet{Spec: json.RawMessage("{")}); err == nil {
		t.Fatal("malformed spec must fail")
	}
	if _, err := ruleSetSources(domain.RuleSet{Spec: json.RawMessage(`{"entityTypes":[1]}`)}); err == nil {
		t.Fatal("entity types of the wrong shape must fail")
	}
	if r := e.s.scheduleSourcesProblem(ctx, e.project, domain.RuleSet{Spec: json.RawMessage("{")}); r != reasonRuleSetUnreadable {
		t.Fatalf("unreadable: %q", r)
	}
	if r := e.s.scheduleSourcesProblem(ctx, e.project, domain.RuleSet{Spec: pathsRuleSpec(t, "erp", "nowhere")}); r != reasonSourceUnavailable {
		t.Fatalf("missing source: %q", r)
	}
	if r := e.s.scheduleSourcesProblem(ctx, e.project, e.rs); r != "" {
		t.Fatalf("usable sources: %q", r)
	}
	if !contains([]string{"a", "b"}, "b") || contains(nil, "a") {
		t.Fatal("contains")
	}
}

// Every due tick re-checks signature, rule approval and pinned hash, sources, authority and
// the self-approval policy; a blocked slot is skipped, audited and alerted, spending no budget.
func TestPathsTickSkipsBlockedSchedules(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		mut  func(t *testing.T, e *pathsSchedEnv, sc *domain.Schedule)
		want string
	}{
		{"tampered signature", func(t *testing.T, e *pathsSchedEnv, sc *domain.Schedule) {
			sc.BudgetRuns = 99
			if err := e.s.Store.Put(ctx, storage.KSchedule, e.project, sc.ID, *sc); err != nil {
				t.Fatal(err)
			}
		}, reasonSignatureInvalid},
		{"rule set no longer approved", func(t *testing.T, e *pathsSchedEnv, _ *domain.Schedule) {
			rs := e.rs
			rs.Status = "draft"
			if err := e.s.Store.Put(ctx, storage.KRuleSet, e.project, rs.ID, rs); err != nil {
				t.Fatal(err)
			}
		}, reasonRuleSetUnapproved},
		{"rule set content changed", func(t *testing.T, e *pathsSchedEnv, _ *domain.Schedule) {
			rs := e.rs
			rs.Hash = "h-changed"
			if err := e.s.Store.Put(ctx, storage.KRuleSet, e.project, rs.ID, rs); err != nil {
				t.Fatal(err)
			}
		}, reasonRuleSetChanged},
		{"source revoked", func(t *testing.T, e *pathsSchedEnv, _ *domain.Schedule) {
			src := e.src
			src.Revoked = true
			if err := e.s.Store.Put(ctx, storage.KSource, e.project, src.ID, src); err != nil {
				t.Fatal(err)
			}
		}, reasonSourceRevoked},
		{"self-approval withdrawn", func(t *testing.T, e *pathsSchedEnv, sc *domain.Schedule) {
			// A schedule its creator approved under a policy that no longer allows it.
			sc.CreatedBy, sc.ApprovedBy = "alice", "alice"
			sig, err := e.s.scheduleSig(*sc)
			if err != nil {
				t.Fatal(err)
			}
			sc.Signature = sig
			if err := e.s.Store.Put(ctx, storage.KSchedule, e.project, sc.ID, *sc); err != nil {
				t.Fatal(err)
			}
		}, reasonSelfApprovalWithdrawn},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := pathsNewSchedEnv(t)
			sc := e.approved(t)
			c.mut(t, e, &sc)
			*e.now = e.now.Add(2 * time.Minute)
			if n := e.s.TickSchedules(ctx); n != 0 {
				t.Fatalf("blocked schedule ran %d", n)
			}
			got := e.schedule(t, sc.ID)
			if got.RunsUsed != 0 || !got.NextRun.Equal(e.now.Add(time.Minute)) {
				t.Fatalf("skip must move the slot without spending budget: %+v", got)
			}
			alerts, _, err := e.s.ListAlerts(pathsAs("alice"), e.project, AlertFilter{})
			if err != nil {
				t.Fatal(err)
			}
			if len(alerts) != 1 || alerts[0].Status != domain.AlertSkipped || alerts[0].Reason != c.want {
				t.Fatalf("skip alert: %+v", alerts)
			}
			if e.auditCount(t, "schedule.skip") != 1 {
				t.Fatal("skip not audited")
			}
		})
	}
}

// A revocation landing between listing and claiming wins: the slot is not claimed.
func TestPathsTickClaimLosesToConcurrentRevocation(t *testing.T) {
	e := pathsNewSchedEnv(t)
	ctx := context.Background()
	sc := e.approved(t)
	e.s.beforeScheduleClaim = func(x domain.Schedule) {
		if _, err := e.s.RevokeSchedule(pathsAs("dev"), e.project, x.ID); err != nil {
			t.Error(err)
		}
	}
	*e.now = e.now.Add(2 * time.Minute)
	if n := e.s.TickSchedules(ctx); n != 0 {
		t.Fatalf("revoked schedule claimed: %d", n)
	}
	if got := e.schedule(t, sc.ID); got.RunsUsed != 0 || got.LastRun != nil {
		t.Fatalf("claim after revocation: %+v", got)
	}
	// A slot moved forward concurrently is not claimed either.
	e2 := pathsNewSchedEnv(t)
	sc2 := e2.approved(t)
	e2.s.beforeScheduleClaim = func(x domain.Schedule) {
		var cur domain.Schedule
		_ = e2.s.Store.Update(ctx, storage.KSchedule, e2.project, x.ID, &cur, func() error {
			cur.NextRun = e2.now.Add(time.Hour)
			return nil
		})
	}
	*e2.now = e2.now.Add(2 * time.Minute)
	if n := e2.s.TickSchedules(ctx); n != 0 {
		t.Fatalf("not-yet-due slot claimed: %d", n)
	}
	if got := e2.schedule(t, sc2.ID); got.RunsUsed != 0 {
		t.Fatalf("budget spent: %+v", got)
	}
}

// A queued scheduled run re-checks its schedule when it starts: only the scheduler's
// principal may run it, and a revoked, suspended, unapproved or deleted schedule blocks it.
func TestPathsScheduledRunRechecksAtExecution(t *testing.T) {
	e := pathsNewSchedEnv(t)
	ctx := context.Background()
	sc := e.approved(t)
	req := ReconcileRequest{RuleSetID: e.rs.ID, ScheduleID: sc.ID}

	forged := &domain.Job{ID: "job_paths_forged", ProjectID: e.project, CreatedBy: "dev"}
	if _, err := e.s.runScheduledReconciliation(ctx, forged, req); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("run not submitted by the scheduler: %v", err)
	}
	cases := []struct {
		name string
		mut  func(*domain.Schedule)
		want string
	}{
		{"suspended", func(x *domain.Schedule) { x.Suspended = true }, reasonScheduleSuspended},
		{"unapproved", func(x *domain.Schedule) { x.Approved = false }, reasonRuleSetUnapproved},
		{"revoked", func(x *domain.Schedule) { x.Revoked = true }, reasonScheduleRevoked},
	}
	for i, c := range cases {
		job := &domain.Job{ID: fmt.Sprintf("job_paths_run%d", i), ProjectID: e.project, CreatedBy: schedulePrincipalName(sc.ID)}
		x := e.schedule(t, sc.ID)
		x.Suspended, x.Approved, x.Revoked = false, true, false
		c.mut(&x)
		if err := e.s.Store.Put(ctx, storage.KSchedule, e.project, x.ID, x); err != nil {
			t.Fatal(err)
		}
		_, err := e.s.runScheduledReconciliation(ctx, job, req)
		if pathsCode(err) != CodeApprovalRequired || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	alerts, _, err := e.s.ListAlerts(pathsAs("alice"), e.project, AlertFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != len(cases) {
		t.Fatalf("blocked runs must alert: %d alerts", len(alerts))
	}
	for _, a := range alerts {
		if !strings.HasPrefix(a.JobID, "job_paths_run") || a.Status != domain.AlertSkipped {
			t.Fatalf("blocked-run alert: %+v", a)
		}
	}
	// An unknown schedule blocks without an alert (there is nothing to attribute it to).
	gone := ReconcileRequest{RuleSetID: e.rs.ID, ScheduleID: "sch_paths_gone"}
	gjob := &domain.Job{ID: "job_paths_gone", ProjectID: e.project, CreatedBy: schedulePrincipalName("sch_paths_gone")}
	if _, err := e.s.runScheduledReconciliation(ctx, gjob, gone); err == nil || !strings.Contains(err.Error(), reasonScheduleUnknown) {
		t.Fatalf("unknown schedule: %v", err)
	}
	after, _, _ := e.s.ListAlerts(pathsAs("alice"), e.project, AlertFilter{})
	if len(after) != len(cases) {
		t.Fatal("unknown schedule must not alert")
	}
	if e.auditCount(t, "schedule.blocked") != len(cases)+1 {
		t.Fatalf("blocked runs audited %d times", e.auditCount(t, "schedule.blocked"))
	}
}
