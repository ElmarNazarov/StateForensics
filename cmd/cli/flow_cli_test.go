package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// §9 / §17.1, reference scenario S1 through the CLI in local personal mode: onboarding,
// snapshot, reconciliation gate (exit 3 on a confirmed mismatch), investigation, a MODEL_ONLY
// plan, approval, a LAB_VERIFIED rehearsal, the read-only current-state check (exit 3, still
// mismatched), a signed bundle that replays offline, and the audit trail.
func TestCLIS1FlowLocal(t *testing.T) {
	cliNeedEngine(t)
	cliEnv(t)
	demo := cliDemo(t)
	dd := t.TempDir()
	g := []string{"--data-dir", dd, "--import-root", demo}
	run := func(args ...string) cliResult {
		t.Helper()
		return cliExec(t, append(append([]string{}, g...), args...)...)
	}

	// No project selected yet: commands that need one fail as invalid input (exit 2).
	r := run("findings")
	cliWant(t, "findings before init", r, 2)

	r = run("init", "--name", "erp-demo", "-o", "json")
	cliWant(t, "init", r, 0)
	prj, _ := r.json(t)["id"].(string)
	if prj == "" {
		t.Fatalf("init printed no project id: %s", r.out)
	}
	cfg, err := os.ReadFile(filepath.Join(dd, "cli.json"))
	if err != nil || !strings.Contains(string(cfg), prj) {
		t.Fatalf("cli.json does not select the project: %s %v", cfg, err)
	}

	for _, s := range []string{"erp", "warehouse"} {
		r = run("source", "validate", "--spec", filepath.Join(demo, s+".source.yaml"))
		cliWant(t, "validate "+s, r, 0)
		cliContains(t, "validate "+s, r, "source approve "+s)
	}
	// Re-validating a registered source reuses it instead of registering a duplicate.
	r = run("source", "validate", "--spec", filepath.Join(demo, "erp.source.yaml"), "-o", "json")
	cliWant(t, "revalidate erp", r, 0)
	if r.json(t)["source"] == "" {
		t.Fatalf("validate json: %s", r.out)
	}
	r = run("source", "validate", "--spec", filepath.Join(dd, "missing.yaml"))
	cliWant(t, "validate missing spec", r, 2)

	for _, s := range []string{"erp", "warehouse"} {
		cliWant(t, "approve "+s, run("source", "approve", s), 0)
	}
	cliWant(t, "approve unknown source", run("source", "approve", "nope"), cliExitNotFound)
	r = run("source", "list")
	cliWant(t, "source list", r, 0)
	cliContains(t, "source list", r, "ADAPTER", "csv-v1", "jsonl-v1")
	r = run("source", "list", "--limit", "1", "-o", "json")
	cliWant(t, "source list page", r, 0)
	if pg := r.json(t); len(pg["items"].([]any)) != 1 || pg["next"] == "" {
		t.Fatalf("one page with a next cursor expected: %s", r.out)
	}

	for _, s := range []string{"erp", "warehouse"} {
		r = run("snapshot", "pull", "--source", s)
		cliWant(t, "snapshot "+s, r, 0)
		cliContains(t, "snapshot "+s, r, "accepted", "completeness")
	}
	cliWant(t, "snapshot unknown source", run("snapshot", "pull", "--source", "nope"), cliExitNotFound)

	rules := filepath.Join(demo, "rules.json")
	r = run("reconcile", "run", "--spec", rules, "--cutoff", "2026-12-19T12:00:00Z")
	cliWant(t, "reconcile", r, 3)
	cliContains(t, "reconcile", r, "CONFIRMED_MISMATCH", "digest")
	// --fail-on none turns the mismatch gate off; the UNKNOWN_RULE result (an order line
	// outside the authority's lifecycle) is still inconclusive: exit 4.
	r = run("reconcile", "run", "--spec", rules, "--cutoff", "2026-12-19T12:00:00Z", "--fail-on", "none", "-o", "json")
	cliWant(t, "reconcile fail-on none", r, 4)
	rec, _ := r.json(t)["id"].(string)
	if rec == "" {
		t.Fatalf("reconciliation id missing: %s", r.out)
	}
	r = run("reconcile", "run", "--spec", rules, "--no-wait", "-o", "json")
	cliWant(t, "reconcile no-wait", r, 0)
	job, _ := r.json(t)["id"].(string)
	if !strings.HasPrefix(job, "job_") {
		t.Fatalf("no-wait printed no job: %s", r.out)
	}
	r = run("status", job)
	cliWant(t, "status job", r, 0)
	cliContains(t, "status job", r, job, "state")
	r = run("status", rec, "-o", "json")
	cliWant(t, "status reconciliation", r, 0)
	// Cancel is idempotent: a finished job is reported in its final state.
	r = run("cancel", job)
	cliWant(t, "cancel finished job", r, 0)
	cliContains(t, "cancel", r, job, "SUCCEEDED")

	r = run("findings", "--status", "confirmed", "-o", "id")
	cliWant(t, "findings confirmed", r, 0)
	finding := strings.TrimSpace(strings.Split(strings.TrimSpace(r.out), "\n")[0])
	if finding == "" {
		t.Fatal("no confirmed finding")
	}
	r = run("findings", rec)
	cliWant(t, "findings of reconciliation", r, 0)
	cliContains(t, "findings of reconciliation", r, "CATEGORY", finding)
	r = run("findings", "--status", "MATCHED", "--limit", "1", "-o", "json")
	cliWant(t, "findings matched page", r, 0)
	r = run("finding", finding)
	cliWant(t, "finding", r, 0)
	cliContains(t, "finding", r, "CONFIRMED_MISMATCH", "rule_id")
	cliWant(t, "finding unknown", run("finding", "f_missing"), cliExitNotFound)

	r = run("explain", finding)
	cliWant(t, "explain", r, 0)
	cliContains(t, "explain", r, "investigation", "[CORRELATED]", "timing_only", "missing:", "impact")

	r = run("-o", "id", "plan", finding)
	cliWant(t, "plan", r, 0)
	plan := strings.TrimSpace(r.out)
	if !strings.HasPrefix(plan, "plan_") {
		t.Fatalf("plan id: %q", plan)
	}
	r = run("plan", finding)
	cliWant(t, "plan text", r, 0)
	cliContains(t, "plan text", r, "verdict", "MODEL_ONLY", "candidate", "rejected")

	r = run("approve", plan, "--comment", "lab only")
	cliWant(t, "approve plan", r, 0)
	cliContains(t, "approve plan", r, "lab_rehearsal")
	r = run("rehearse", plan)
	cliWant(t, "rehearse", r, 0)
	cliContains(t, "rehearse", r, "LAB_VERIFIED", "pass")
	r = run("verify-current-state", plan)
	cliWant(t, "verify-current-state", r, 3)
	cliContains(t, "verify-current-state", r, "STILL_MISMATCHED")
	r = run("manifest", plan)
	cliWant(t, "manifest", r, 0)
	cliContains(t, "manifest", r, plan, "trial", "validate")

	cliWant(t, "approve export", run("approve", plan, "--scope", "export"), 0)
	zip := filepath.Join(dd, "case.zip")
	r = run("export", plan, "--out", zip, "-o", "json")
	cliWant(t, "export plan", r, 0)
	if r.json(t)["file"] != zip {
		t.Fatalf("export json: %s", r.out)
	}
	r = run("replay", zip)
	cliWant(t, "replay", r, 0)
	cliContains(t, "replay", r, "signature valid", "true")
	// Without the deployment's key the signer is untrusted (exit 4).
	r = cliExec(t, "--data-dir", t.TempDir(), "replay", zip)
	cliWant(t, "replay untrusted", r, 4)
	cliWant(t, "replay missing file", run("replay", filepath.Join(dd, "nope.zip")), 2)

	// A finding can be exported once an export approval is recorded on it.
	r = run("approve", "--finding", finding)
	cliWant(t, "approve finding", r, 0)
	cliContains(t, "approve finding", r, "export")
	fzip := filepath.Join(dd, "finding.zip")
	cliWant(t, "export finding", run("export", finding, "--out", fzip), 0)
	if st, err := os.Stat(fzip); err != nil || st.Size() == 0 {
		t.Fatalf("finding bundle not written: %v", err)
	}
	r = run("detokenize", "idt_not_a_token")
	cliWant(t, "detokenize unknown", r, cliExitNotFound)
	cliContains(t, "detokenize unknown", r, "(unresolved)")

	r = run("audit")
	cliWant(t, "audit", r, 0)
	cliContains(t, "audit", r, "plan")
	r = run("audit", "anchor")
	cliWant(t, "audit anchor", r, 0)
	cliContains(t, "audit anchor", r, "seq", "hash")
	r = run("audit", "verify")
	cliWant(t, "audit verify", r, 0)
	cliContains(t, "audit verify", r, "status", "verified", "trusted anchors")
}
