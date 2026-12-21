package service_test

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

type checkRow struct {
	Name     string `json:"name"`
	Passed   bool   `json:"passed"`
	Executed *bool  `json:"executed"`
	Detail   string `json:"detail"`
}

func checksOf(t *testing.T, raw json.RawMessage) map[string]checkRow {
	t.Helper()
	var rows []checkRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	out := map[string]checkRow{}
	for _, r := range rows {
		out[r.Name] = r
	}
	return out
}

func labTrialOf(t *testing.T, c s1Case) domain.LabTrial {
	t.Helper()
	for _, tr := range m(c.svc.ListTrials(c.alice, c.prj, c.plan.ID)) {
		if tr.Mode == "lab" {
			return tr
		}
	}
	t.Fatal("no lab trial")
	return domain.LabTrial{}
}

// SF-FR-28/29, SF-T-26/28, SF-NFR-13: a rehearsal sends only synthetic tokenized state, reads
// the baseline back from the lab, checks unaffected controls, runs a negative control that
// cannot pass vacuously and the restart / out-of-order / newer-version cases, and stores the
// after-states, effect diff, digests and environment fingerprint as re-derivable evidence that
// feeds the ValidatedPlan manifest (§7).
func TestRehearsalEvidenceTokenizedControlsAndManifest(t *testing.T) {
	c := setupS1Plan(t)
	m(c.svc.ApprovePlan(c.bob, c.prj, c.plan.ID, service.ApprovalRequest{Decision: "approve"}))
	job := m(c.svc.StartRehearsal(c.alice, c.prj, service.RehearseRequest{PlanID: c.plan.ID}, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("rehearsal: %s %s", job.State, job.Error)
	}
	tr := labTrialOf(t, c)
	if tr.Verdict != domain.VerdictLabVerified {
		t.Fatalf("verdict %s: %s", tr.Verdict, tr.Checks)
	}
	checks := checksOf(t, tr.Checks)
	for _, name := range []string{"baseline_mismatch_observed", "controls_unchanged", "unaffected_entities_unchanged", "negative_control_fails", "restart_safe", "out_of_order_safe", "newer_version_conflict_safe"} {
		r, ok := checks[name]
		if !ok || !r.Passed || (r.Executed != nil && !*r.Executed) {
			t.Fatalf("check %s = %+v (all: %s)", name, r, tr.Checks)
		}
	}
	if !strings.Contains(checks["baseline_mismatch_observed"].Detail, "read from the lab") {
		t.Fatalf("baseline not read from the lab: %s", checks["baseline_mismatch_observed"].Detail)
	}
	labID := regexp.MustCompile(`^order_line:lab-[0-9a-f]{24}$`)
	var target string
	for lab, real := range tr.LabTargets {
		if labID.MatchString(lab) && real == c.finding.LogicalID {
			target = lab
		}
	}
	if target == "" || len(tr.LabTargets) != 1 {
		t.Fatalf("lab targets = %v", tr.LabTargets)
	}
	var env service.LabEnvironment
	if err := json.Unmarshal(tr.Environment, &env); err != nil || env.FixtureVersion != "compose-demo@1+fixture.3" || !strings.HasPrefix(env.Fingerprint, "sha256:") ||
		env.Network != "isolated" || env.Auth != "hmac-sha256/sf-lab/v1" {
		t.Fatalf("environment = %s (%v)", tr.Environment, err)
	}
	var digests map[string]string
	if err := json.Unmarshal(tr.StateDigests, &digests); err != nil || len(digests) < 2 {
		t.Fatalf("state digests = %s", tr.StateDigests)
	}
	var diff []struct {
		LogicalID string `json:"logical_id"`
		Source    string `json:"source"`
		Field     string `json:"field"`
	}
	_ = json.Unmarshal(tr.EffectDiff, &diff)
	sawReserved := false
	for _, d := range diff {
		sawReserved = sawReserved || (d.LogicalID == target && d.Source == "warehouse" && d.Field == "reserved")
	}
	if !sawReserved {
		t.Fatalf("effect diff = %s", tr.EffectDiff)
	}
	// The stored evidence holds lab state only: no real logical id or business key.
	ev, err := c.svc.CAS.Get(context.Background(), "sanitized", tr.Artifact)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ev), c.finding.LogicalID) || strings.Contains(string(ev), "10482|1") || !strings.Contains(string(ev), "lab_before") {
		t.Fatalf("trial evidence is not synthetic lab state: %.400s", ev)
	}
	re := m(c.svc.ReverifyTrial(c.bob, c.prj, tr.ID))
	if re["verdict_reproduced"] != true {
		t.Fatalf("offline re-verification: %v", re)
	}

	mf := m(c.svc.PlanManifest(c.bob, c.prj, c.plan.ID))
	if mf.Schema != "validated-plan/v1" || mf.Verdict != domain.VerdictLabVerified || mf.Trial["id"] != tr.ID || len(mf.ActionGraph) == 0 || mf.ActionGraph[0]["kind"] != "replay_event" {
		t.Fatalf("manifest: %+v", mf)
	}
	if string(mf.EffectDiff) == "[]" || mf.Checks["restart_safe"] == nil || mf.EvidenceDigests["lab_trial"] != tr.Artifact || mf.Versions["catalog_version"] != 1 {
		t.Fatalf("manifest evidence: diff=%s checks=%v digests=%v versions=%v", mf.EffectDiff, mf.Checks, mf.EvidenceDigests, mf.Versions)
	}
	if cmd, _ := mf.ValidationRecipe["command"].(string); !strings.Contains(cmd, c.plan.ID) {
		t.Fatalf("validation recipe = %v", mf.ValidationRecipe)
	}
	claims := strings.Join(mf.Claims, "; ")
	if !strings.Contains(claims, "not a globally minimal correction") || !strings.Contains(claims, "no source state was changed") {
		t.Fatalf("claims = %v", mf.Claims)
	}
	for _, r := range mf.Risks {
		if strings.Contains(r, "no unaffected control entity") {
			t.Fatalf("controls were not captured: %v", mf.Risks)
		}
	}
}

// SF-FR-32: verify-current-state re-checks the unaffected invariants (the plan's control
// entities included). A repaired target with a regression elsewhere is PARTIAL with reason
// UNAFFECTED_REGRESSION, never VERIFIED_CURRENT_STATE.
func TestVerifyCurrentStatePartialOnUnaffectedRegression(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"erp_order_lines.csv", "wms_reservations.jsonl", "rules.json"} {
		b, err := os.ReadFile("testdata/s1/" + f)
		if err != nil {
			t.Fatal(err)
		}
		put(t, root, f, string(b))
	}
	c := setupS1PlanWith(t, root, erpSpec(), wmsSpec())
	now := fixed.Add(2 * time.Minute)
	c.svc.Now = func() time.Time { return now }
	// Someone repairs the target and, in the same change, breaks the unaffected line 10483.
	fh, err := os.OpenFile(root+"/wms_reservations.jsonl", os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fh.WriteString(`{"event_id":"W-4","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:40:00Z"}
{"event_id":"W-5","external_order_id":"10483","line_no":"1","reserved_qty":"4","ts":"2026-12-19T10:41:00Z"}
`)
	_ = fh.Close()
	vr := m(c.svc.VerifyCurrentState(c.alice, c.prj, c.plan.ID))
	if vr.Status != service.StatusPartial || vr.Reason != "UNAFFECTED_REGRESSION" {
		t.Fatalf("status %s/%s details=%s unaffected=%s", vr.Status, vr.Reason, vr.Details, vr.Unaffected)
	}
	var un []map[string]string
	_ = json.Unmarshal(vr.Unaffected, &un)
	found := false
	for _, u := range un {
		found = found || (u["logical_id"] == "order_line:10483|1" && u["before"] == "MATCHED" && u["after"] != "MATCHED")
	}
	if !found {
		t.Fatalf("regressed control not reported: %s", vr.Unaffected)
	}
}

// causeFixture writes a synthetic ERP/warehouse case where the warehouse handler recorded a
// FAILED reservation explicitly caused by the ERP event (downstream_processing_failure).
func causeFixture(t *testing.T) (*service.Service, context.Context, context.Context, string, domain.FindingRecord) {
	t.Helper()
	root := t.TempDir()
	put(t, root, "erp_order_lines.csv", "event_id,order_no,line,qty,status,updated_at\nE-1,10482,1,10,APPROVED,2026-12-19T10:00:00Z\nE-2,10483,1,5,APPROVED,2026-12-19T10:00:00Z\nE-3,10485,1,4,APPROVED,2026-12-19T10:00:00Z\n")
	put(t, root, "wms_reservations.jsonl", `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","status":"FAILED","causation_id":"E-1","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","status":"RESERVED","causation_id":"E-2","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-3","external_order_id":"10485","line_no":"1","reserved_qty":"4","status":"RESERVED","causation_id":"E-3","ts":"2026-12-19T10:00:05Z"}
`)
	b, err := os.ReadFile("testdata/s1/rules.json")
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "rules.json", string(b))
	erp := erpSpec()
	erp.EventID = domain.EventIDSpec{Field: "event_id"}
	wms := wmsSpec()
	wms.Fields["status"] = domain.FieldDef{Type: "string"}
	wms.Fields["causation_id"] = domain.FieldDef{Type: "id"}
	wms.EventID = domain.EventIDSpec{Field: "event_id", CausationField: "causation_id"}
	c := setupS1PlanWith(t, root, erp, wms)
	return c.svc, c.alice, c.bob, c.prj, c.finding
}

func hypothesisOf(t *testing.T, inv domain.Investigation, kind string) map[string]any {
	t.Helper()
	var hs []map[string]any
	if err := json.Unmarshal(inv.Hypotheses, &hs); err != nil {
		t.Fatal(err)
	}
	for _, h := range hs {
		if h["kind"] == kind {
			return h
		}
	}
	t.Fatalf("no %s hypothesis in %s", kind, inv.Hypotheses)
	return nil
}

// SF-FR-22, SF-T-21: EXPERIMENT_SUPPORTED is reachable only through an approved controlled
// cause-injection experiment: the typed lab fault reproduces the same violation from a
// synthetic pre-fault state while the control run without it does not. It is bound to the
// finding signature, lab profile and fixture version and is never a historical claim.
func TestCauseInjectionExperimentEndToEnd(t *testing.T) {
	svc, alice, bob, prj, f := causeFixture(t)
	const hyp = "downstream_processing_failure"
	inv := m(svc.Investigate(alice, prj, f.ID, service.InvestigateRequest{}))
	if h := hypothesisOf(t, inv, hyp); h["evidence_class"] == "EXPERIMENT_SUPPORTED" {
		t.Fatalf("supported before any experiment: %v", h)
	}
	req := service.ExperimentRequest{HypothesisKind: hyp}
	// Denials: no approval; self-approval; a fault that does not test the hypothesis; an
	// outsider; a hypothesis the investigation did not raise.
	if _, err := svc.StartExperiment(alice, prj, f.ID, req, ""); code(err) != service.CodeApprovalRequired {
		t.Fatalf("experiment without approval: %v", err)
	}
	m(svc.ApproveExperiment(alice, prj, f.ID, service.ExperimentApprovalRequest{HypothesisKind: hyp, Decision: "approve"}))
	if _, err := svc.StartExperiment(alice, prj, f.ID, req, ""); code(err) != service.CodeApprovalRequired {
		t.Fatalf("self-approved experiment: %v", err)
	}
	if _, err := svc.ApproveExperiment(bob, prj, f.ID, service.ExperimentApprovalRequest{HypothesisKind: hyp, Fault: "duplicate_delivery", Decision: "approve"}); code(err) != service.CodeInvalidInput {
		t.Fatalf("fault that does not test the hypothesis: %v", err)
	}
	if _, err := svc.ApproveExperiment(bob, prj, f.ID, service.ExperimentApprovalRequest{HypothesisKind: "clock_skew_invented", Decision: "approve"}); code(err) != service.CodeInvalidInput {
		t.Fatalf("hypothesis not raised by the investigation: %v", err)
	}
	if _, err := svc.StartExperiment(as("mallory"), prj, f.ID, req, ""); err == nil {
		t.Fatal("outsider started an experiment")
	}

	// A fixture that does not model this system cannot provision a consistent pre-fault
	// state: the experiment runs but reproduces nothing and supports nothing.
	ship := service.ExperimentRequest{HypothesisKind: hyp, Fault: "handler_failure", Profile: "shipping-demo@1"}
	m(svc.ApproveExperiment(bob, prj, f.ID, service.ExperimentApprovalRequest{HypothesisKind: hyp, Fault: "handler_failure", Profile: "shipping-demo@1", Decision: "approve"}))
	sj := m(svc.StartExperiment(alice, prj, f.ID, ship, ""))
	if sj.State != domain.JobSucceeded {
		t.Fatalf("shipping experiment job: %s %s", sj.State, sj.Error)
	}
	if h := hypothesisOf(t, m(svc.Investigate(alice, prj, f.ID, service.InvestigateRequest{})), hyp); h["evidence_class"] == "EXPERIMENT_SUPPORTED" {
		t.Fatalf("a non-reproducing experiment supported the hypothesis: %v", h)
	}

	m(svc.ApproveExperiment(bob, prj, f.ID, service.ExperimentApprovalRequest{HypothesisKind: hyp, Decision: "approve", Comment: "lab only"}))
	job := m(svc.StartExperiment(alice, prj, f.ID, req, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("experiment job: %s %s", job.State, job.Error)
	}
	exps := m(svc.ListExperiments(bob, prj, f.ID))
	var got, shipExp *domain.Experiment
	for i := range exps {
		switch exps[i].Profile {
		case "compose-demo@1":
			got = &exps[i]
		case "shipping-demo@1":
			shipExp = &exps[i]
		}
	}
	if got == nil || shipExp == nil || len(exps) != 2 {
		t.Fatalf("experiments = %+v", exps)
	}
	if shipExp.Reproduced || shipExp.Status != "COMPLETED" {
		t.Fatalf("shipping experiment = %+v %s", shipExp, shipExp.Checks)
	}
	if !got.Reproduced || got.Fault != "handler_failure" || got.FixtureVersion != "compose-demo@1+fixture.3" || got.FindingSignature != f.Signature || got.ApprovalID == "" ||
		!strings.Contains(got.Note, "not a claim about what happened historically") || got.Artifact == "" {
		t.Fatalf("experiment = %+v %s", got, got.Checks)
	}
	ch := checksOf(t, got.Checks)
	for _, name := range []string{"pre_fault_consistent", "matching_preconditions", "fault_injected", "effect_reproduced", "control_not_reproduced", "no_live_side_effects"} {
		if !ch[name].Passed {
			t.Fatalf("experiment check %s: %+v", name, ch[name])
		}
	}
	h := hypothesisOf(t, m(svc.Investigate(alice, prj, f.ID, service.InvestigateRequest{})), hyp)
	refs, _ := json.Marshal(h["supporting_refs"])
	if h["evidence_class"] != "EXPERIMENT_SUPPORTED" || !strings.Contains(string(refs), "trial:"+got.ID) || !strings.Contains(h["statement"].(string), "not a historical fact") {
		t.Fatalf("hypothesis after a reproduced experiment: %v", h)
	}
}

// SF-T-28, SF-NFR-06: zero false LAB_VERIFIED where a guard fails. A catalog that mis-declares
// the naive redelivery adapter as keyed gets it selected; the lab run adds the quantity on top
// of the existing reservation and the repeat adds it again, so the rehearsal is FAILED.
func TestRehearsalOfUnsafeAdapterFails(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"erp_order_lines.csv", "wms_reservations.jsonl"} {
		b, err := os.ReadFile("testdata/s1/" + f)
		if err != nil {
			t.Fatal(err)
		}
		put(t, root, f, string(b))
	}
	raw, err := os.ReadFile("testdata/s1/rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	cat := doc["catalog"].(map[string]any)
	var keep []any
	for _, a := range cat["actions"].([]any) {
		def := a.(map[string]any)
		if def["adapter"] == "warehouse.naive-redelivery@1" {
			def["idempotency"] = "keyed" // mis-declared: the adapter does not deduplicate
			def["lab_profile"] = "compose-demo@1"
			keep = append(keep, def)
		}
	}
	cat["actions"] = keep
	b, _ := json.Marshal(doc)
	put(t, root, "rules.json", string(b))
	c := setupS1PlanWith(t, root, erpSpec(), wmsSpec())
	if c.plan.Selected == "" {
		t.Fatalf("the mis-declared adapter was not selected: %s", c.plan.Rejected)
	}
	m(c.svc.ApprovePlan(c.bob, c.prj, c.plan.ID, service.ApprovalRequest{Decision: "approve"}))
	job := m(c.svc.StartRehearsal(c.alice, c.prj, service.RehearseRequest{PlanID: c.plan.ID}, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("rehearsal: %s %s", job.State, job.Error)
	}
	tr := labTrialOf(t, c)
	if tr.Verdict != domain.VerdictFailed {
		t.Fatalf("unsafe adapter verdict = %s: %s", tr.Verdict, tr.Checks)
	}
	checks := checksOf(t, tr.Checks)
	if checks["target_invariants_pass"].Passed || checks["idempotent_repeat"].Passed {
		t.Fatalf("guards did not catch the unsafe adapter: %s", tr.Checks)
	}
	if p := m(c.svc.GetPlan(c.alice, c.prj, c.plan.ID)); p.Verdict == domain.VerdictLabVerified {
		t.Fatal("plan marked LAB_VERIFIED")
	}
}
