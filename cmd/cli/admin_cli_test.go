package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cliLocalProject initialises a local data directory over the synthetic S1 example with both
// sources approved and snapshotted, and returns the global flags for further commands.
func cliLocalProject(t *testing.T) (run func(args ...string) cliResult, dd string) {
	t.Helper()
	cliNeedEngine(t)
	cliEnv(t)
	demo := cliDemo(t)
	dd = t.TempDir()
	g := []string{"--data-dir", dd, "--import-root", demo}
	run = func(args ...string) cliResult {
		t.Helper()
		return cliExec(t, append(append([]string{}, g...), args...)...)
	}
	cliWant(t, "init", run("init"), 0)
	for _, s := range []string{"erp", "warehouse"} {
		cliWant(t, "validate "+s, run("source", "validate", "--spec", filepath.Join(demo, s+".source.yaml")), 0)
		cliWant(t, "approve "+s, run("source", "approve", s), 0)
	}
	return run, dd
}

// Project administration in local mode (§9): create, list (current project marked), select,
// policy, AI toggle, membership and the break-glass reason check.
func TestCLIProjectCommandsLocal(t *testing.T) {
	run, dd := cliLocalProject(t)
	r := run("project", "create", "second", "-o", "json")
	cliWant(t, "project create", r, 0)
	second, _ := r.json(t)["id"].(string)
	if second == "" {
		t.Fatalf("project create: %s", r.out)
	}
	r = run("project", "create", "third")
	cliWant(t, "project create text", r, 0)
	cliContains(t, "project create text", r, "third")

	r = run("project", "list")
	cliWant(t, "project list", r, 0)
	cliContains(t, "project list", r, "* ", "second", "third")
	r = run("project", "list", "-o", "id")
	cliWant(t, "project list ids", r, 0)
	if n := len(strings.Fields(r.out)); n != 3 {
		t.Fatalf("project list -o id printed %d ids: %q", n, r.out)
	}
	r = run("project", "list", "--limit", "1", "-o", "json")
	cliWant(t, "project list page", r, 0)
	if pg := r.json(t); len(pg["items"].([]any)) != 1 || pg["next"] == "" {
		t.Fatalf("one project page with next expected: %s", r.out)
	}
	r = run("project", "list", "--limit", "1")
	cliContains(t, "project list page text", r, "next")

	cliWant(t, "project use", run("project", "use", second), 0)
	b, _ := os.ReadFile(filepath.Join(dd, "cli.json"))
	if !strings.Contains(string(b), second) {
		t.Fatalf("project use did not select %s: %s", second, b)
	}
	r = run("source", "list", "-o", "json")
	cliWant(t, "source list of the new project", r, 0)
	if items := r.json(t)["items"].([]any); len(items) != 0 {
		t.Fatalf("a new project has no sources: %s", r.out)
	}

	r = run("project", "policy")
	cliWant(t, "policy", r, 0)
	cliContains(t, "policy", r, "version", "hash", "allow_self_approval", "export_allowed")
	r = run("project", "ai", "on")
	cliWant(t, "ai on", r, 0)
	if m := r.json(t); m["ai_enabled"] != true || m["ai_provider"] != "local" {
		t.Fatalf("ai on: %s", r.out)
	}
	r = run("project", "ai", "off")
	cliWant(t, "ai off", r, 0)
	if m := r.json(t); m["ai_enabled"] != false {
		t.Fatalf("ai off: %s", r.out)
	}
	cliWant(t, "add member", run("project", "add-member", "bob", "reviewer"), 0)
	cliWant(t, "add member bad role", run("project", "add-member", "bob", "emperor"), 2)
	// Break-glass needs a reason of 10..500 characters.
	cliWant(t, "break-glass without reason", run("project", "break-glass"), 2)
	cliWant(t, "unknown project", run("-p", "prj_missing", "project", "policy"), cliExitNotFound)
}

// Tokens in local mode: the local administrator issues, lists (all subjects) and revokes.
func TestCLITokenCommandsLocal(t *testing.T) {
	run, _ := cliLocalProject(t)
	r := run("token", "create", "--subject", "ci-bot", "--scopes", "read", "--ttl-hours", "2", "-o", "json")
	cliWant(t, "token create", r, 0)
	tok := r.json(t)
	id, _ := tok["id"].(string)
	if id == "" || tok["token"] == "" {
		t.Fatalf("token create: %s", r.out)
	}
	r = run("token", "create", "--scopes", "read")
	cliWant(t, "token create text", r, 0)
	cliContains(t, "token create text", r, "shown once", "token revoke")
	r = run("token", "list", "--subject", "*")
	cliWant(t, "token list all", r, 0)
	cliContains(t, "token list all", r, id, "ci-bot", "active")
	r = run("token", "revoke", id)
	cliWant(t, "token revoke", r, 0)
	cliContains(t, "token revoke", r, "revoked", id)
	r = run("token", "list", "--subject", "ci-bot")
	cliWant(t, "token list subject", r, 0)
	cliContains(t, "token list subject", r, "revoked")
	cliWant(t, "token revoke unknown", run("token", "revoke", "tok_missing"), cliExitNotFound)
}

// Rule set approval, schedules, crosswalk revisions and checkpoint resets in local mode.
func TestCLIScheduleCrosswalkLocal(t *testing.T) {
	run, dd := cliLocalProject(t)
	rules := filepath.Join(cliDemo(t), "rules.json")
	r := run("rules", "apply", "--spec", rules, "-o", "json")
	cliWant(t, "rules apply", r, 0)
	rs := r.json(t)
	rsID, _ := rs["id"].(string)
	if rs["status"] != "draft" || rsID == "" {
		t.Fatalf("rules apply: %s", r.out)
	}
	r = run("rules", "approve", rsID)
	cliWant(t, "rules approve", r, 0)
	cliContains(t, "rules approve", r, "approved", rsID)

	r = run("schedule", "create", "--ruleset", rsID, "--interval", "3600", "--budget", "2")
	cliWant(t, "schedule create", r, 0)
	sch, _ := r.json(t)["id"].(string)
	if sch == "" {
		t.Fatalf("schedule create: %s", r.out)
	}
	r = run("schedule", "approve", sch)
	cliWant(t, "schedule approve", r, 0)
	r = run("schedule", "revoke", sch)
	cliWant(t, "schedule revoke", r, 0)
	if r.json(t)["id"] != sch {
		t.Fatalf("schedule revoke: %s", r.out)
	}
	cliWant(t, "schedule create without ruleset", run("schedule", "create"), 2)

	cw := filepath.Join(dd, "crosswalk.yaml")
	if err := os.WriteFile(cw, []byte("- source: warehouse\n  namespace: wms\n  externalId: \"10482|1\"\n  logicalId: \"order_line:10482|1\"\n  status: approved\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = run("crosswalk", "add", "--file", cw, "--reason", "synthetic mapping")
	cliWant(t, "crosswalk add", r, 0)
	cliContains(t, "crosswalk add", r, "revision")
	cliWant(t, "crosswalk add missing file", run("crosswalk", "add", "--file", filepath.Join(dd, "none.yaml")), 2)
	cliWant(t, "crosswalk review unknown", run("crosswalk", "review", "mc_missing", "accept"), cliExitNotFound)

	// A forward checkpoint move opens a gap for the never-read range; moving back to the
	// start re-reads and opens none (SF-FR-38).
	r = run("source", "checkpoint", "reset", "warehouse", "--partition", "p0", "--to", "cursor", "--cursor", "9")
	cliWant(t, "checkpoint forward", r, 0)
	cliContains(t, "checkpoint forward", r, "gap", "never read", "changed")
	r = run("source", "checkpoint", "reset", "warehouse", "--partition", "p0", "-o", "json")
	cliWant(t, "checkpoint to start", r, 0)
	if m := r.json(t); m["changed"] != true || m["gap"] != nil {
		t.Fatalf("checkpoint to start: %s", r.out)
	}
	cliWant(t, "checkpoint bad target", run("source", "checkpoint", "reset", "warehouse", "--partition", "p0", "--to", "middle"), 2)
	cliWant(t, "checkpoint unknown source", run("source", "checkpoint", "reset", "nope", "--partition", "p0"), cliExitNotFound)
}

// Backup and restore of metadata, and doctor, in local mode (admin).
func TestCLIBackupRestoreDoctorLocal(t *testing.T) {
	run, dd := cliLocalProject(t)
	bk := filepath.Join(dd, "backup.json")
	cliWant(t, "backup", run("backup", "--out", bk), 0)
	b, err := os.ReadFile(bk)
	if err != nil || len(b) == 0 || !strings.Contains(string(b), "erp") {
		t.Fatalf("backup file: %v (%d bytes)", err, len(b))
	}
	r := run("restore", "--in", bk)
	if r.err != nil && r.exit() != 2 {
		t.Fatalf("restore: %v", r.err)
	}
	cliWant(t, "restore missing file", run("restore", "--in", filepath.Join(dd, "none.json")), 2)

	r = run("doctor")
	if r.exit() != 0 && r.exit() != 5 {
		t.Fatalf("doctor exit %d: %v", r.exit(), r.err)
	}
	cliContains(t, "doctor", r, "ok")
	r = run("doctor", "-o", "json")
	if !strings.HasPrefix(strings.TrimSpace(r.out), "[") {
		t.Fatalf("doctor json: %s", r.out)
	}
}
