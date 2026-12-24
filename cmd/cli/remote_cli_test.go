package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
)

// cliCauseRoot writes a synthetic S1 variant whose warehouse events carry causation ids, so
// the investigation raises downstream_processing_failure (testable in the lab).
func cliCauseRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"erp_order_lines.csv": "event_id,order_no,line,qty,status,updated_at\nE-1,10482,1,10,APPROVED,2026-12-19T10:00:00Z\nE-2,10483,1,5,APPROVED,2026-12-19T10:00:00Z\nE-3,10485,1,4,APPROVED,2026-12-19T10:00:00Z\n",
		"wms_reservations.jsonl": `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","status":"FAILED","causation_id":"E-1","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","status":"RESERVED","causation_id":"E-2","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-3","external_order_id":"10485","line_no":"1","reserved_qty":"4","status":"RESERVED","causation_id":"E-3","ts":"2026-12-19T10:00:05Z"}
`,
		"erp.source.yaml": "sourceId: erp\nadapter: csv-v1\nlocation: erp_order_lines.csv\nschemaVersion: erp-v1\nscope: {entityType: order_line}\nkeys: {order_line: [order_no, line]}\n" +
			"fields: {event_id: {type: id}, order_no: {type: id}, line: {type: id}, qty: {type: integer}, status: {type: string}}\neventId: {field: event_id}\n" +
			"time: {observedZone: UTC, eventTimeField: updated_at}\ncompleteness: declared-complete\n",
		"warehouse.source.yaml": "sourceId: warehouse\nadapter: jsonl-v1\nlocation: wms_reservations.jsonl\nschemaVersion: wms-v1\nscope: {entityType: reservation}\nkeys: {reservation: [external_order_id, line_no]}\n" +
			"fields: {external_order_id: {type: id}, line_no: {type: id}, reserved_qty: {type: integer}, status: {type: string}, causation_id: {type: id}}\n" +
			"eventId: {field: event_id, causationField: causation_id}\ntime: {observedZone: UTC, eventTimeField: ts}\ncompleteness: declared-complete\n",
	}
	rules, err := os.ReadFile(filepath.Join(cliDemo(t), "rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	files["rules.json"] = string(rules)
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(root, n), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// cliServer serves the API over a fresh data directory (in-process lab, inline jobs) and
// returns its URL and tokens for alice (project author) and bob (second reviewer).
func cliServer(t *testing.T, importRoot string) (url, alice, bob string) {
	t.Helper()
	ctx := context.Background()
	rt, err := sfrt.Open(ctx, sfrt.Options{DataDir: t.TempDir(), ImportRoot: importRoot, Local: true, InlineJobs: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Close)
	srv := httptest.NewServer(api.New(rt.Svc).Handler())
	t.Cleanup(srv.Close)
	alice, _, err = auth.IssueToken(ctx, rt.Svc.Store, "alice", nil, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	bob, _, err = auth.IssueToken(ctx, rt.Svc.Store, "bob", nil, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return srv.URL, alice, bob
}

// SF-FR-22 through the CLI against a server: a controlled cause-injection experiment needs a
// second reviewer's approval, runs the typed fault against a control run, and is listed on
// the finding. Also covers remote-mode onboarding, members and the remote token check.
func TestCLIExperimentRemote(t *testing.T) {
	cliNeedEngine(t)
	cliEnv(t)
	root := cliCauseRoot(t)
	url, alice, bob := cliServer(t, root)
	cfgDir := t.TempDir()
	as := func(tok string) func(args ...string) cliResult {
		return func(args ...string) cliResult {
			t.Helper()
			return cliExec(t, append([]string{"--server", url, "--token", tok, "--data-dir", cfgDir}, args...)...)
		}
	}
	al, bo := as(alice), as(bob)

	// --server without a token is refused before any call (exit 2, unauthenticated).
	r := cliExec(t, "--server", url, "--data-dir", cfgDir, "project", "list")
	cliWant(t, "no token", r, 2)
	if r.code() != "UNAUTHENTICATED" {
		t.Fatalf("no token: %v", r.err)
	}
	r = al("init", "--name", "cause")
	cliWant(t, "init", r, 0)
	cliContains(t, "init", r, "project", url)
	cliWant(t, "add bob", al("project", "add-member", "bob", "reviewer"), 0)

	for _, s := range []string{"erp", "warehouse"} {
		cliWant(t, "validate "+s, al("source", "validate", "--spec", filepath.Join(root, s+".source.yaml")), 0)
		cliWant(t, "approve "+s, al("source", "approve", s), 0)
		cliWant(t, "snapshot "+s, al("snapshot", "pull", "--source", s), 0)
	}
	r = al("rules", "apply", "--spec", filepath.Join(root, "rules.json"), "-o", "json")
	cliWant(t, "rules apply", r, 0)
	rs, _ := r.json(t)["id"].(string)
	cliWant(t, "rules approve by bob", bo("rules", "approve", rs), 0)
	// Knowledge time before the sources were read: nothing was known, the sources are
	// incomplete and never reported as consistent (exit 4).
	r = al("reconcile", "run", "--ruleset", rs, "--cutoff", "2026-12-19T12:00:00Z", "--known-at", "2026-12-19T12:00:00Z")
	cliWant(t, "reconcile known-at before reads", r, 4)
	cliContains(t, "reconcile known-at before reads", r, "incomplete sources")
	r = al("reconcile", "run", "--ruleset", rs, "--cutoff", "2026-12-19T12:00:00Z")
	cliWant(t, "reconcile", r, 3)
	r = al("findings", "--status", "confirmed", "-o", "id")
	cliWant(t, "findings", r, 0)
	f := strings.TrimSpace(r.out)
	if f == "" || strings.Contains(f, "\n") {
		t.Fatalf("want one confirmed finding: %q", r.out)
	}
	r = al("explain", f)
	cliWant(t, "explain", r, 0)
	cliContains(t, "explain", r, "downstream_processing_failure")

	const hyp = "downstream_processing_failure"
	r = al("experiment", "run", f, "--hypothesis", hyp)
	cliWant(t, "experiment without approval", r, 2)
	if r.code() != "APPROVAL_REQUIRED" {
		t.Fatalf("experiment without approval: %v", r.err)
	}
	r = bo("experiment", "approve", f, "--hypothesis", hyp, "--fault", "duplicate_delivery")
	cliWant(t, "approve a fault that does not test the hypothesis", r, 2)
	r = bo("experiment", "approve", f, "--hypothesis", hyp, "--comment", "lab only")
	cliWant(t, "experiment approve", r, 0)
	cliContains(t, "experiment approve", r, "approval", "approve")
	r = al("experiment", "run", f, "--hypothesis", hyp)
	cliWant(t, "experiment run", r, 0)
	cliContains(t, "experiment run", r, "experiment", "compose-demo@1", "reproduced", "true")
	r = al("experiment", "list", f)
	cliWant(t, "experiment list", r, 0)
	cliContains(t, "experiment list", r, hyp, "reproduced=true")
	r = al("experiment", "list", f, "-o", "json")
	if items, _ := r.json(t)["items"].([]any); len(items) != 1 {
		t.Fatalf("experiment list json: %s", r.out)
	}
	r = bo("experiment", "approve", f, "--hypothesis", hyp, "--reject", "-o", "json")
	cliWant(t, "experiment reject", r, 0)
	if r.json(t)["decision"] != "reject" {
		t.Fatalf("experiment reject: %s", r.out)
	}
	r = al("explain", f)
	cliContains(t, "explain after experiment", r, "EXPERIMENT_SUPPORTED")

	// Remote break-glass is for global administrators only.
	r = al("project", "break-glass", "--reason", "synthetic incident drill")
	if r.err == nil {
		t.Fatalf("a project member took break-glass access: %s", r.out)
	}
	// Ops endpoints need a global administrator.
	cliWant(t, "audit verify as member", al("audit", "verify"), 2)
	cliWant(t, "backup as member", al("backup", "--out", filepath.Join(cfgDir, "b.json")), 2)
	r = al("doctor")
	if r.exit() != 0 && r.exit() != 2 && r.exit() != 5 {
		t.Fatalf("doctor: %v", r.err)
	}
}
