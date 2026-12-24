package main

import (
	"path/filepath"
	"testing"
)

// cliJob is a terminal job document as GET /v1/jobs/{id} returns it.
func cliJob(id, state, code string, result any) map[string]any {
	return map[string]any{"id": id, "kind": "test", "state": state, "error": "synthetic", "error_code": code, "result": result}
}

// Exit codes from server outcomes (§17.1): gaps and inconclusive verdicts exit 4, FAILED and
// still-mismatched exit 3, policy denial exits 2, a failed job surfaces its error code.
func TestCLIExitCodesFromServerOutcomes(t *testing.T) {
	cliEnv(t)
	const P = "/v1/projects/prj_t"
	srcs := map[string]any{"items": []any{map[string]any{"id": "src_1", "spec": map[string]any{"sourceId": "erp"}}}}
	cases := []struct {
		name   string
		routes map[string]any
		args   []string
		exit   int
		code   string
		out    []string
	}{
		{"snapshot with gaps", map[string]any{
			"GET " + P + "/sources":                 srcs,
			"POST " + P + "/sources/src_1/snapshot": map[string]any{"id": "job_s"},
			"GET /v1/jobs/job_s":                    cliJob("job_s", "SUCCEEDED", "", map[string]any{"batch": map[string]any{"id": "b1", "accepted": 3}, "gaps": []any{map[string]any{"id": "gap_1"}}, "completeness": "gapped"}),
		}, []string{"snapshot", "pull", "--source", "erp"}, 4, "", []string{"gaps", "1", "gapped"}},
		{"snapshot job failed", map[string]any{
			"GET " + P + "/sources":                 srcs,
			"POST " + P + "/sources/src_1/snapshot": map[string]any{"id": "job_s"},
			"GET /v1/jobs/job_s":                    cliJob("job_s", "FAILED", "SOURCE_UNAVAILABLE", nil),
		}, []string{"snapshot", "pull", "--source", "erp"}, 5, "SOURCE_UNAVAILABLE", nil},
		{"reconcile job blocked by policy", map[string]any{
			"POST " + P + "/reconciliations": map[string]any{"id": "job_r"},
			"GET /v1/jobs/job_r":             cliJob("job_r", "BLOCKED", "POLICY_DENIED", nil),
		}, []string{"reconcile", "run", "--ruleset", "rs_1"}, 2, "POLICY_DENIED", nil},
		{"reconcile possible mismatch gate", map[string]any{
			"POST " + P + "/reconciliations":   map[string]any{"id": "job_r"},
			"GET /v1/jobs/job_r":               cliJob("job_r", "SUCCEEDED", "", map[string]any{"reconciliation_id": "rec_1"}),
			"GET " + P + "/reconciliations/rec_1": map[string]any{"id": "rec_1", "state": "COMPLETED", "summary": map[string]any{"by_category": map[string]any{"POSSIBLE_MISMATCH": 2, "MATCHED": 5}}},
		}, []string{"reconcile", "run", "--ruleset", "rs_1", "--fail-on", "possible"}, 3, "", []string{"POSSIBLE_MISMATCH", "MATCHED"}},
		{"reconcile consistent", map[string]any{
			"POST " + P + "/reconciliations":   map[string]any{"id": "job_r"},
			"GET /v1/jobs/job_r":               cliJob("job_r", "SUCCEEDED", "", map[string]any{"reconciliation_id": "rec_1"}),
			"GET " + P + "/reconciliations/rec_1": map[string]any{"id": "rec_1", "state": "COMPLETED", "summary": map[string]any{"by_category": map[string]any{"MATCHED": 5}}},
		}, []string{"reconcile", "run", "--ruleset", "rs_1"}, 0, "", []string{"rec_1", "MATCHED"}},
		{"reconcile reads its result", map[string]any{
			"POST " + P + "/reconciliations": map[string]any{"id": "job_r"},
			"GET /v1/jobs/job_r":             cliJob("job_r", "SUCCEEDED", "", map[string]any{"reconciliation_id": "rec_1"}),
		}, []string{"reconcile", "run", "--ruleset", "rs_1"}, 2, "CONFLICT", nil},
		{"plan FAILED", map[string]any{
			"POST " + P + "/findings/f_1/recovery-plans": map[string]any{"id": "plan_1", "verdict": "FAILED", "rejected": []any{map[string]any{"id": "c2", "reasons": []any{"unsafe", "irreversible"}}}},
		}, []string{"plan", "f_1"}, 3, "", []string{"rejected c2", "unsafe; irreversible"}},
		{"plan POLICY_DENIED", map[string]any{
			"POST " + P + "/findings/f_1/recovery-plans": map[string]any{"id": "plan_1", "verdict": "POLICY_DENIED"},
		}, []string{"plan", "f_1"}, 2, "", nil},
		{"plan INCONCLUSIVE", map[string]any{
			"POST " + P + "/findings/f_1/recovery-plans": map[string]any{"id": "plan_1", "verdict": "INCONCLUSIVE"},
		}, []string{"plan", "f_1"}, 4, "", nil},
		{"rehearse FAILED", map[string]any{
			"POST " + P + "/recovery-plans/plan_1/lab-rehearse": map[string]any{"id": "job_l"},
			"GET /v1/jobs/job_l":                                cliJob("job_l", "SUCCEEDED", "", map[string]any{"trial_id": "trl_1", "verdict": "FAILED"}),
			"GET " + P + "/recovery-plans/plan_1/trials":        map[string]any{"items": []any{map[string]any{"id": "trl_1", "profile": "compose-demo@1", "checks": []any{map[string]any{"name": "target_invariants_pass", "passed": false, "detail": "still 8"}}}}},
		}, []string{"rehearse", "plan_1"}, 3, "", []string{"FAIL", "target_invariants_pass", "still 8"}},
		{"rehearse job cancelled", map[string]any{
			"POST " + P + "/recovery-plans/plan_1/lab-rehearse": map[string]any{"id": "job_l"},
			"GET /v1/jobs/job_l":                                cliJob("job_l", "CANCELLED", "", nil),
		}, []string{"rehearse", "plan_1"}, 5, "INTERNAL_ERROR", nil},
		{"rehearse trials unavailable", map[string]any{
			"POST " + P + "/recovery-plans/plan_1/lab-rehearse": map[string]any{"id": "job_l"},
			"GET /v1/jobs/job_l":                                cliJob("job_l", "SUCCEEDED", "", map[string]any{"trial_id": "trl_1", "verdict": "LAB_VERIFIED"}),
		}, []string{"rehearse", "plan_1"}, 2, "CONFLICT", nil},
		{"verify verified", map[string]any{
			"POST " + P + "/recovery-plans/plan_1/verify-current-state": map[string]any{"status": "VERIFIED_CURRENT_STATE", "snapshot_digest": "sha256:x", "note": "n"},
		}, []string{"verify-current-state", "plan_1"}, 0, "", []string{"VERIFIED_CURRENT_STATE"}},
		{"verify partial", map[string]any{
			"POST " + P + "/recovery-plans/plan_1/verify-current-state": map[string]any{"status": "PARTIAL", "reason": "SOURCE_GAP"},
		}, []string{"verify-current-state", "plan_1"}, 4, "", []string{"PARTIAL", "SOURCE_GAP"}},
		{"manifest with risks", map[string]any{
			"GET " + P + "/recovery-plans/plan_1/manifest": map[string]any{"plan_id": "plan_1", "verdict": "LAB_VERIFIED", "selected": "c1", "trial": map[string]any{"id": "trl_1", "verdict": "LAB_VERIFIED"},
				"risks": []any{"live state may have moved"}, "validation_recipe": map[string]any{"command": "stateforensics verify-current-state plan_1"}},
		}, []string{"manifest", "plan_1"}, 0, "", []string{"risk", "live state may have moved", "validate", "trl_1"}},
		{"detokenize resolved", map[string]any{
			"POST " + P + "/bundles/detokenize": map[string]any{"identifiers": map[string]any{"idt_a": "10482"}, "unresolved": []any{}},
		}, []string{"detokenize", "idt_a"}, 0, "", []string{"idt_a", "10482"}},
		{"audit verify broken", map[string]any{
			"GET /v1/ops/audit/verify": map[string]any{"ok": false, "status": "broken", "reason": "hash mismatch at 7"},
		}, []string{"audit", "verify"}, 2, "CONFLICT", []string{"broken", "hash mismatch at 7"}},
		{"audit long hashes", map[string]any{
			"GET " + P + "/audit": map[string]any{"items": []any{map[string]any{"seq": 1, "actor": "alice", "action": "rules.create", "hash": "sha256:0123456789abcdef"}}},
		}, []string{"audit"}, 0, "", []string{"rules.create", "sha256:01234"}},
		{"doctor failing check", map[string]any{
			"GET /v1/ops/doctor": []any{map[string]any{"name": "store", "ok": false, "detail": "unreachable"}, map[string]any{"name": "lab", "ok": true, "level": "warn", "detail": "no lab"}},
		}, []string{"doctor"}, 5, "", []string{"FAIL", "store", "WARN", "lab"}},
		{"doctor warnings only", map[string]any{
			"GET /v1/ops/doctor": []any{map[string]any{"name": "lab", "ok": true, "level": "warn", "detail": "no lab"}},
		}, []string{"doctor"}, 0, "", []string{"WARN"}},
		{"experiment job failed", map[string]any{
			"POST " + P + "/findings/f_1/experiments": map[string]any{"id": "job_e"},
			"GET /v1/jobs/job_e":                      cliJob("job_e", "FAILED", "", nil),
		}, []string{"experiment", "run", "f_1", "--hypothesis", "h"}, 5, "INTERNAL_ERROR", nil},
		{"experiment list unavailable", map[string]any{
			"POST " + P + "/findings/f_1/experiments": map[string]any{"id": "job_e"},
			"GET /v1/jobs/job_e":                      cliJob("job_e", "SUCCEEDED", "", map[string]any{"experiment_id": "exp_1"}),
		}, []string{"experiment", "run", "f_1", "--hypothesis", "h"}, 2, "CONFLICT", nil},
		{"export download refused", map[string]any{
			"POST " + P + "/recovery-plans/plan_1/export": map[string]any{"id": "bnd_1", "case_id": "case_1"},
		}, []string{"export", "plan_1", "--out", filepath.Join(t.TempDir(), "x.zip")}, 2, "CONFLICT", nil},
		{"export unwritable output", map[string]any{
			"POST " + P + "/recovery-plans/plan_1/export": map[string]any{"id": "bnd_1", "case_id": "case_1"},
			"GET " + P + "/bundles/bnd_1/download":        []byte("PK"),
		}, []string{"export", "plan_1", "--out", filepath.Join(t.TempDir(), "missing", "x.zip")}, 5, "", nil},
		{"backup unwritable output", map[string]any{
			"GET /v1/ops/backup": []byte("{}"),
		}, []string{"backup", "--out", filepath.Join(t.TempDir(), "missing", "b.json")}, 5, "", nil},
		{"token list kinds", map[string]any{
			"GET /v1/tokens": map[string]any{"items": []any{map[string]any{"id": "ses_1", "kind": "session", "subject": "alice", "revoked_at": "2026-12-01T00:00:00Z"}}},
		}, []string{"token", "list"}, 0, "", []string{"ses_1", "session", "revoked"}},
		{"project list marks nothing remote", map[string]any{
			"GET /v1/projects": map[string]any{"items": []any{map[string]any{"id": "prj_a", "name": "a"}}},
		}, []string{"project", "list", "--cursor", "c1"}, 0, "", []string{"prj_a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := cliNewFake(t, tc.routes)
			r := cliExec(t, append([]string{"--server", f.srv.URL, "--token", "t", "-p", "prj_t", "--data-dir", t.TempDir()}, tc.args...)...)
			if r.exit() != tc.exit {
				t.Fatalf("exit %d (err %v), want %d; stdout:\n%s", r.exit(), r.err, tc.exit, r.out)
			}
			if tc.code != "" && r.code() != tc.code {
				t.Fatalf("error code %s (%v), want %s", r.code(), r.err, tc.code)
			}
			cliContains(t, tc.name, r, tc.out...)
		})
	}
}
