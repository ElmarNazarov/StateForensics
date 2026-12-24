package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

var fixed = time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)

func as(subject string) context.Context {
	return auth.With(context.Background(), &auth.Principal{Subject: subject, Kind: "user"})
}

func newSvc(t *testing.T) *service.Service {
	t.Helper()
	return newSvcAt(t, "testdata/s1")
}

func newSvcAt(t *testing.T, importRoot string) *service.Service {
	t.Helper()
	return newSvcOn(t, importRoot, nil)
}

// newSvcOn builds a service on st (a fresh file store when st is nil).
func newSvcOn(t *testing.T, importRoot string, st storage.Store) *service.Service {
	t.Helper()
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	dir := t.TempDir()
	if st == nil {
		fs, err := storage.NewFileStore(dir + "/meta")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fs.Close() })
		st = fs
	}
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: importRoot})
	svc.Now = func() time.Time { return fixed }
	svc.Jobs.Inline = true
	runner, stop, err := lab.StartInProcess()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	svc.Lab = runner
	return svc
}

func erpSpec() domain.SourceSpec {
	return domain.SourceSpec{SourceID: "erp", Adapter: "csv-v1", Location: "erp_order_lines.csv", SchemaVersion: "erp-v1",
		Scope: domain.SourceScope{EntityType: "order_line"}, Keys: map[string][]string{"order_line": {"order_no", "line"}},
		Fields: map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}, "qty": {Type: "integer"}, "status": {Type: "string"}},
		Time:   domain.TimeSpec{ObservedZone: "UTC", EventTimeField: "updated_at"}, Completeness: "declared-complete"}
}

func wmsSpec() domain.SourceSpec {
	return domain.SourceSpec{SourceID: "warehouse", Adapter: "jsonl-v1", Location: "wms_reservations.jsonl", SchemaVersion: "wms-v1",
		Scope: domain.SourceScope{EntityType: "reservation"}, Keys: map[string][]string{"reservation": {"external_order_id", "line_no"}},
		Fields:  map[string]domain.FieldDef{"external_order_id": {Type: "id"}, "line_no": {Type: "id"}, "reserved_qty": {Type: "integer"}},
		EventID: domain.EventIDSpec{Field: "event_id"}, Time: domain.TimeSpec{ObservedZone: "UTC", EventTimeField: "ts"}, Completeness: "declared-complete"}
}

func m[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func code(err error) string {
	if err == nil {
		return ""
	}
	return service.AsError(err).Code
}

// TestS1EndToEnd exercises the reference scenario through the service layer: onboarding,
// ingestion, four-eyes rule approval, reconciliation, investigation, planning, approval,
// lab rehearsal (LAB_VERIFIED), read-only current-state verification, signed bundle and
// offline replay, plus IDOR and idempotency guards.
func TestS1EndToEnd(t *testing.T) {
	svc := newSvc(t)
	alice, bob, mallory := as("alice"), as("bob"), as("mallory")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "S1 demo"}))
	if err := svc.AddMember(alice, prj.ID, "bob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	// Ingestion requires source-owner approval.
	erp := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	if _, err := svc.Ingest(alice, prj.ID, erp.ID, 0); code(err) != service.CodeApprovalRequired {
		t.Fatalf("ingest before approval: %v", err)
	}
	wms := m(svc.CreateSource(alice, prj.ID, wmsSpec()))
	for _, s := range []domain.Source{erp, wms} {
		m(svc.ValidateSource(alice, prj.ID, s.ID))
		approveSrc(t, svc, alice, prj.ID, s.ID)
		r := m(svc.Ingest(alice, prj.ID, s.ID, 0))
		if r.Batch.Accepted != 3 || r.Batch.Quarantined != 0 {
			t.Fatalf("ingest %s: %+v", s.Spec.SourceID, r.Batch)
		}
	}
	// Re-ingesting the same snapshot is idempotent in the ledger.
	again := m(svc.Ingest(alice, prj.ID, erp.ID, 0))
	if again.Batch.Accepted != 0 {
		t.Fatalf("re-ingest accepted %d new events", again.Batch.Accepted)
	}

	raw, _ := os.ReadFile("testdata/s1/rules.json")
	var doc service.RuleDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	rs := m(svc.CreateRuleSet(alice, prj.ID, doc))
	if _, err := svc.ApproveRuleSet(alice, prj.ID, rs.ID); code(err) != service.CodePolicyDenied {
		t.Fatalf("author self-approval must be denied, got %v", err)
	}
	if _, err := svc.StartReconciliation(alice, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID}, ""); code(err) != service.CodeApprovalRequired {
		t.Fatalf("unapproved rules must block: %v", err)
	}
	m(svc.ApproveRuleSet(bob, prj.ID, rs.ID))

	req := service.ReconcileRequest{RuleSetID: rs.ID, Cutoff: "2026-12-19T10:30:00Z"}
	job := m(svc.StartReconciliation(alice, prj.ID, req, "run-1"))
	if job.State != domain.JobSucceeded {
		t.Fatalf("job %s: %s %s", job.ID, job.State, job.Error)
	}
	if j2 := m(svc.StartReconciliation(alice, prj.ID, req, "run-1")); j2.ID != job.ID {
		t.Fatal("same idempotency key and input must return the same job")
	}
	if _, err := svc.StartReconciliation(alice, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID, Cutoff: "2026-12-19T10:40:00Z"}, "run-1"); code(err) != service.CodeConflict {
		t.Fatalf("idempotency key reuse with different input: %v", err)
	}
	fs, _ := must2(svc.ListFindings(alice, prj.ID, service.FindingFilter{Category: "CONFIRMED_MISMATCH"}))
	if len(fs) != 1 || fs[0].LogicalID != "order_line:10482|1" {
		t.Fatalf("expected exactly one confirmed mismatch for 10482/1, got %+v", fs)
	}
	f := fs[0]
	// IDOR: a non-member cannot even learn the finding exists.
	if _, err := svc.GetFinding(mallory, prj.ID, f.ID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("non-member must get not found, got %v", err)
	}

	inv := m(svc.Investigate(alice, prj.ID, f.ID, service.InvestigateRequest{}))
	if len(inv.Hypotheses) < 3 {
		t.Fatalf("no hypotheses: %s", inv.Hypotheses)
	}
	if _, err := svc.Investigate(alice, prj.ID, f.ID, service.InvestigateRequest{UseAI: true}); code(err) != service.CodePolicyDenied {
		t.Fatalf("AI must be off by default: %v", err)
	}
	// The project's provider choice travels with the request.
	rec := &recordingAI{supports: []string{"local"}}
	svc.AI = rec
	m(svc.SetAI(alice, prj.ID, true, "local"))
	m(svc.Investigate(alice, prj.ID, f.ID, service.InvestigateRequest{UseAI: true}))
	if len(rec.got) != 1 || rec.got[0].Provider != "local" || !rec.got[0].Redacted {
		t.Fatalf("AI request must carry the project provider: %+v", rec.got)
	}
	m(svc.SetAI(alice, prj.ID, false, "off"))
	svc.AI = nil

	plan := m(svc.CreatePlan(alice, prj.ID, f.ID))
	if plan.Verdict != domain.VerdictModelOnly {
		t.Fatalf("model verdict = %s (%s)", plan.Verdict, plan.ModelResult)
	}
	if _, err := svc.StartRehearsal(alice, prj.ID, service.RehearseRequest{PlanID: plan.ID}, ""); code(err) != service.CodeApprovalRequired {
		t.Fatalf("rehearsal without approval: %v", err)
	}
	if _, err := svc.ApprovePlan(alice, prj.ID, plan.ID, service.ApprovalRequest{Decision: "approve"}); code(err) != service.CodePolicyDenied {
		t.Fatalf("plan author approval: %v", err)
	}
	m(svc.ApprovePlan(bob, prj.ID, plan.ID, service.ApprovalRequest{Decision: "approve", Comment: "lab only"}))
	rj := m(svc.StartRehearsal(alice, prj.ID, service.RehearseRequest{PlanID: plan.ID}, "rh-1"))
	if rj.State != domain.JobSucceeded {
		t.Fatalf("rehearsal job: %s %s", rj.State, rj.Error)
	}
	plan = m(svc.GetPlan(alice, prj.ID, plan.ID))
	if plan.Verdict != domain.VerdictLabVerified {
		trials, _ := svc.ListTrials(alice, prj.ID, plan.ID)
		b, _ := json.MarshalIndent(trials, "", " ")
		t.Fatalf("lab verdict = %s\n%s", plan.Verdict, b)
	}
	// Nothing was changed outside the lab: the current state still mismatches.
	vr := m(svc.VerifyCurrentState(alice, prj.ID, plan.ID))
	if vr.Status != service.StatusUnknown || vr.Reason != "STILL_MISMATCHED" {
		t.Fatalf("verify-current-state = %s/%s %s", vr.Status, vr.Reason, vr.Details)
	}

	if _, err := svc.ExportBundle(alice, prj.ID, service.ExportRequest{PlanID: plan.ID}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("export without an export-scope approval: %v", err)
	}
	m(svc.ApprovePlan(bob, prj.ID, plan.ID, service.ApprovalRequest{Decision: "approve", Scope: "export"}))
	b := m(svc.ExportBundle(alice, prj.ID, service.ExportRequest{PlanID: plan.ID}))
	zip, _, err := svc.DownloadBundle(alice, prj.ID, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	rep := m(svc.Replay(alice, zip, nil))
	if !rep.Valid || !rep.Trusted || !rep.FindingReproduced || !rep.GraphDigestMatch {
		t.Fatalf("replay: %+v", rep)
	}
	zip[len(zip)/2] ^= 0xff
	if _, err := svc.Replay(alice, zip, nil); err == nil {
		t.Fatal("tampered bundle must be rejected")
	}
	audit := m(svc.Audit(alice, prj.ID, 0, 0))
	if len(audit) < 10 {
		t.Fatalf("audit trail too short: %d", len(audit))
	}
}

func must2[T any](v T, next string, err error) (T, string) {
	if err != nil {
		panic(err)
	}
	return v, next
}
