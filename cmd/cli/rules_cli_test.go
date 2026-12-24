package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Applying an unchanged rules file again reuses the approved version instead of approving a
// new one per run (the server numbers every version, so the comparison ignores the version).
func TestCLIRulesReuseApprovedLocal(t *testing.T) {
	run, dd := cliLocalProject(t)
	rules := filepath.Join(cliDemo(t), "rules.json")
	r := run("rules", "apply", "--spec", rules, "-o", "json")
	cliWant(t, "rules apply", r, 0)
	rsID, _ := r.json(t)["id"].(string)
	cliWant(t, "rules approve", run("rules", "approve", rsID), 0)
	// Applying identical rules again reuses the approved version.
	r = run("rules", "apply", "--spec", rules)
	cliWant(t, "rules apply again", r, 0)
	cliContains(t, "rules apply again", r, rsID, "approved")
	bad := filepath.Join(dd, "bad.yaml")
	if err := os.WriteFile(bad, []byte("name: x\nnot_a_field: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cliWant(t, "rules apply unknown field", run("rules", "apply", "--spec", bad), 2)
	broken := filepath.Join(dd, "broken.yaml")
	if err := os.WriteFile(broken, []byte("name: [x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cliWant(t, "rules apply unparsable", run("rules", "apply", "--spec", broken), 2)

	// A reconciliation from the same file uses the approved version as well.
	r = run("reconcile", "run", "--spec", rules, "--cutoff", "2026-12-19T12:00:00Z", "--fail-on", "none", "-o", "json")
	cliWant(t, "reconcile", r, 4)
	if got := r.json(t)["ruleset_id"]; got != rsID {
		t.Fatalf("reconcile used rule set %v, want the approved %s", got, rsID)
	}
}
