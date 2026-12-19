package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// storeTrial records a plan (selected candidate with one action of kind actionKind and the
// given frozen hypotheses) and a lab trial with the engine's real check names.
func storeTrial(t *testing.T, s *Service, project, finding, actionKind string, hyps []map[string]any, verdict string, checks []map[string]any) {
	t.Helper()
	ctx := context.Background()
	hb, _ := json.Marshal(hyps)
	in, _ := json.Marshal(planInputs{Hypotheses: hb})
	art, err := s.putArtifact(ctx, project, "plan-inputs.json", "sanitized", in, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cands, _ := json.Marshal([]map[string]any{{"id": "c1", "actions": []map[string]any{{"kind": actionKind, "adapter": "x@1", "logical_id": "ol:1"}}}})
	mr, _ := json.Marshal(map[string]any{"inputs_artifact": art.Digest})
	plan := domain.RecoveryPlan{ID: domain.NewID("plan"), ProjectID: project, FindingIDs: []string{finding}, Selected: "c1", Candidates: cands, ModelResult: mr}
	if err := s.Store.Create(ctx, storage.KPlan, project, plan.ID, plan); err != nil {
		t.Fatal(err)
	}
	cb, _ := json.Marshal(checks)
	tr := domain.LabTrial{ID: domain.NewID("trl"), ProjectID: project, PlanID: plan.ID, Mode: "lab", Profile: "compose-demo@1", Verdict: verdict, Checks: cb}
	if err := s.Store.Create(ctx, storage.KTrial, project, tr.ID, tr); err != nil {
		t.Fatal(err)
	}
}

func passed(names ...string) []map[string]any {
	out := []map[string]any{}
	for _, n := range names {
		out = append(out, map[string]any{"name": n, "passed": true})
	}
	return out
}

// Experiment evidence reads the check names verify actually emits, and is keyed to the
// hypothesis whose intervention the lab trial exercised.
func TestExperimentsUseRealCheckNamesAndTestedHypothesis(t *testing.T) {
	s := newBareSvc(t)
	ctx := context.Background()
	hyps := []map[string]any{
		{"kind": "downstream_processing_failure", "intervention_candidates": []string{"replay_event", "rerun_backfill"}},
		{"kind": "unknown_cause", "intervention_candidates": []string{}},
	}
	storeTrial(t, s, "p1", "f1", "replay_event", hyps, domain.VerdictLabVerified, passed("baseline_mismatch_observed", "target_invariants_pass", "negative_control_fails"))
	got := s.experimentsFor(ctx, "p1", "f1")
	// A recovery trial that reached LAB_VERIFIED shows the fix works in
	// the lab, not that the hypothesised cause produced the mismatch (the lab replay adapter
	// copies the authority value whatever the cause). It is recorded as recovery evidence
	// and never raises a hypothesis to EXPERIMENT_SUPPORTED.
	if len(got) != 1 || got[0]["hypothesis_kind"] != "downstream_processing_failure" || got[0]["reproduced"] != false || got[0]["evidence"] != "recovery_trial" {
		t.Fatalf("experiments = %v", got)
	}

	// A duplicate-processing case: the replay trial does not test that hypothesis, so no
	// experiment upgrades anything.
	dup := []map[string]any{{"kind": "duplicate_processing", "intervention_candidates": []string{"compensating_event"}}}
	storeTrial(t, s, "p2", "f2", "replay_event", dup, domain.VerdictLabVerified, passed("baseline_mismatch_observed", "negative_control_fails"))
	if got := s.experimentsFor(ctx, "p2", "f2"); len(got) != 0 {
		t.Fatalf("replay trial must not support duplicate_processing: %v", got)
	}

	// Without a discriminating negative control the trial reproduces nothing.
	storeTrial(t, s, "p3", "f3", "replay_event", hyps, domain.VerdictLabVerified, passed("baseline_mismatch_observed"))
	for _, x := range s.experimentsFor(ctx, "p3", "f3") {
		if x["reproduced"] == true {
			t.Fatalf("trial without a failing negative control counted as reproduction: %v", x)
		}
	}
}

// SF-FR-22: a completed cause-injection experiment bound to the finding's current signature
// is reported with its outcome (a reproduced one is what raises a hypothesis to
// EXPERIMENT_SUPPORTED); an experiment of an older finding revision, a failed run, or one
// that did not reproduce the violation supports nothing.
func TestExperimentsForReportsCauseInjectionBoundToSignature(t *testing.T) {
	s := newBareSvc(t)
	ctx := context.Background()
	f := domain.FindingRecord{ID: "f9", ProjectID: "p9", Category: "CONFIRMED_MISMATCH", Signature: "sig-now"}
	if err := s.Store.Create(ctx, storage.KFinding, "p9", f.ID, f); err != nil {
		t.Fatal(err)
	}
	put := func(id, sig, status string, reproduced bool) {
		e := domain.Experiment{ID: id, ProjectID: "p9", FindingID: "f9", FindingSignature: sig, HypothesisKind: "downstream_processing_failure", Fault: "handler_failure",
			Profile: "compose-demo@1", FixtureVersion: "compose-demo@1+fixture.3", Status: status, Reproduced: reproduced}
		if err := s.Store.Create(ctx, storage.KExperiment, "p9", id, e); err != nil {
			t.Fatal(err)
		}
	}
	put("exp_ok", "sig-now", "COMPLETED", true)
	put("exp_old", "sig-before", "COMPLETED", true)
	put("exp_err", "sig-now", "ERROR", false)
	put("exp_no", "sig-now", "COMPLETED", false)
	got := s.experimentsFor(ctx, "p9", "f9")
	byID := map[string]map[string]any{}
	for _, x := range got {
		byID[fmt.Sprint(x["trial_id"])] = x
	}
	if len(got) != 2 || byID["exp_ok"] == nil || byID["exp_no"] == nil {
		t.Fatalf("experiments = %v", got)
	}
	ok := byID["exp_ok"]
	if ok["reproduced"] != true || ok["evidence"] != "cause_injection" || ok["profile"] != "compose-demo@1" || ok["fixture_version"] != "compose-demo@1+fixture.3" {
		t.Fatalf("reproduced experiment = %v", ok)
	}
	if byID["exp_no"]["reproduced"] != false {
		t.Fatalf("non-reproduced experiment = %v", byID["exp_no"])
	}
}
