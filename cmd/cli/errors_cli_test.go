package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// cliFake is a scripted API: routes answer "METHOD /path" (query ignored); anything else
// gets a 409 CONFLICT problem with a request id. It records every request it served.
type cliFake struct {
	mu     sync.Mutex
	routes map[string]any
	seen   []string
	srv    *httptest.Server
}

func cliNewFake(t *testing.T, routes map[string]any) *cliFake {
	t.Helper()
	f := &cliFake{routes: routes}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		f.mu.Lock()
		f.seen = append(f.seen, key)
		v, ok := f.routes[key]
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.Header().Set("X-Request-ID", "req-synthetic")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"CONFLICT","detail":"synthetic conflict","fields":{"source":"erp"}}`))
			return
		}
		if b, isBytes := v.([]byte); isBytes {
			_, _ = w.Write(b)
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *cliFake) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.seen...)
}

func (f *cliFake) reset() {
	f.mu.Lock()
	f.seen = nil
	f.mu.Unlock()
}

// cliFiles writes the small input files the commands read before calling the server.
func cliFiles(t *testing.T) (spec, rules, cw, backup string) {
	t.Helper()
	d := t.TempDir()
	spec = filepath.Join(cliDemo(t), "erp.source.yaml")
	rules = filepath.Join(cliDemo(t), "rules.json")
	cw = filepath.Join(d, "cw.yaml")
	backup = filepath.Join(d, "backup.json")
	for p, c := range map[string]string{cw: "- {source: erp, namespace: erp, externalId: \"1\", logicalId: \"order_line:1\", status: approved}\n", backup: "{}"} {
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return spec, rules, cw, backup
}

// cliCommandTable lists every server-backed command with the arguments it needs, whether it
// needs a project, and the first request it sends.
func cliCommandTable(t *testing.T) []struct {
	args    []string
	project bool
	first   string
} {
	spec, rules, cw, backup := cliFiles(t)
	out := filepath.Join(t.TempDir(), "out")
	const P = "/v1/projects/prj_t"
	return []struct {
		args    []string
		project bool
		first   string
	}{
		{[]string{"init"}, false, "POST /v1/projects"},
		{[]string{"doctor"}, false, "GET /v1/ops/doctor"},
		{[]string{"project", "create", "x"}, false, "POST /v1/projects"},
		{[]string{"project", "list"}, false, "GET /v1/projects"},
		{[]string{"project", "add-member", "bob", "reviewer"}, true, "POST " + P + "/members"},
		{[]string{"project", "ai", "on", "local"}, true, "PUT " + P + "/ai"},
		{[]string{"project", "policy"}, true, "GET " + P + "/policy"},
		{[]string{"project", "break-glass", "--reason", "synthetic drill"}, true, "POST " + P + "/break-glass"},
		{[]string{"token", "create"}, false, "POST /v1/tokens"},
		{[]string{"token", "list", "--subject", "bob"}, false, "GET /v1/tokens"},
		{[]string{"token", "revoke", "tok_1"}, false, "POST /v1/tokens/tok_1/revoke"},
		{[]string{"source", "validate", "--spec", spec}, true, "GET " + P + "/sources"},
		{[]string{"source", "approve", "erp"}, true, "GET " + P + "/sources"},
		{[]string{"source", "list"}, true, "GET " + P + "/sources"},
		{[]string{"source", "checkpoint", "reset", "erp", "--partition", "p0"}, true, "GET " + P + "/sources"},
		{[]string{"snapshot", "pull", "--source", "erp"}, true, "GET " + P + "/sources"},
		{[]string{"rules", "apply", "--spec", rules}, true, "GET " + P + "/rulesets"},
		{[]string{"rules", "approve", "rs_1"}, true, "POST " + P + "/rulesets/rs_1/approve"},
		{[]string{"reconcile", "run", "--ruleset", "rs_1"}, true, "POST " + P + "/reconciliations"},
		{[]string{"reconcile", "run", "--spec", rules}, true, "GET " + P + "/rulesets"},
		{[]string{"status", "job_1"}, false, "GET /v1/jobs/job_1"},
		{[]string{"status", "rec_1"}, true, "GET " + P + "/reconciliations/rec_1/coverage"},
		{[]string{"findings"}, true, "GET " + P + "/findings"},
		{[]string{"finding", "f_1"}, true, "GET " + P + "/findings/f_1"},
		{[]string{"cancel", "job_1"}, false, "POST /v1/jobs/job_1/cancel"},
		{[]string{"explain", "f_1"}, true, "POST " + P + "/findings/f_1/investigate"},
		{[]string{"plan", "f_1"}, true, "POST " + P + "/findings/f_1/recovery-plans"},
		{[]string{"approve", "plan_1"}, true, "POST " + P + "/recovery-plans/plan_1/approvals"},
		{[]string{"rehearse", "plan_1"}, true, "POST " + P + "/recovery-plans/plan_1/lab-rehearse"},
		{[]string{"verify-current-state", "plan_1"}, true, "POST " + P + "/recovery-plans/plan_1/verify-current-state"},
		{[]string{"manifest", "plan_1"}, true, "GET " + P + "/recovery-plans/plan_1/manifest"},
		{[]string{"experiment", "approve", "f_1", "--hypothesis", "h"}, true, "POST " + P + "/findings/f_1/experiments/approvals"},
		{[]string{"experiment", "run", "f_1", "--hypothesis", "h"}, true, "POST " + P + "/findings/f_1/experiments"},
		{[]string{"experiment", "list", "f_1"}, true, "GET " + P + "/findings/f_1/experiments"},
		{[]string{"export", "plan_1", "--out", out}, true, "POST " + P + "/recovery-plans/plan_1/export"},
		{[]string{"export", "f_1", "--out", out}, true, "POST " + P + "/findings/f_1/export"},
		{[]string{"detokenize", "idt_1"}, true, "POST " + P + "/bundles/detokenize"},
		{[]string{"schedule", "create", "--ruleset", "rs_1"}, true, "POST " + P + "/schedules"},
		{[]string{"schedule", "approve", "sch_1"}, true, "POST " + P + "/schedules/sch_1/approve"},
		{[]string{"schedule", "revoke", "sch_1"}, true, "POST " + P + "/schedules/sch_1/revoke"},
		{[]string{"crosswalk", "add", "--file", cw}, true, "POST " + P + "/crosswalk"},
		{[]string{"crosswalk", "review", "mc_1", "accept"}, true, "POST " + P + "/match-candidates/mc_1/review"},
		{[]string{"backup", "--out", out}, false, "GET /v1/ops/backup"},
		{[]string{"restore", "--in", backup}, false, "POST /v1/ops/restore"},
		{[]string{"audit"}, true, "GET " + P + "/audit"},
		{[]string{"audit", "verify"}, false, "GET /v1/ops/audit/verify"},
		{[]string{"audit", "anchor"}, false, "POST /v1/ops/audit/anchor"},
	}
}

// §17.1: a server-side refusal is surfaced with its code and exit 2, after the CLI called
// the right endpoint; nothing is written or retried behind the user's back.
func TestCLICommandsPropagateServerErrors(t *testing.T) {
	cliEnv(t)
	f := cliNewFake(t, nil)
	dd := t.TempDir()
	for _, tc := range cliCommandTable(t) {
		f.reset()
		r := cliExec(t, append([]string{"--server", f.srv.URL, "--token", "t", "-p", "prj_t", "--data-dir", dd}, tc.args...)...)
		name := strings.Join(tc.args, " ")
		if r.exit() != 2 || r.code() != "CONFLICT" {
			t.Errorf("%s: exit %d err %v, want the server's CONFLICT (exit 2)", name, r.exit(), r.err)
			continue
		}
		if got := f.requests(); len(got) == 0 || got[0] != tc.first {
			t.Errorf("%s: first request %v, want %q", name, got, tc.first)
		}
	}
}

// A project-scoped command without a selected project fails as invalid input before any
// request; with --server and no token every command is refused as unauthenticated, also
// before any request.
func TestCLICommandsNeedProjectAndToken(t *testing.T) {
	cliEnv(t)
	f := cliNewFake(t, nil)
	for _, tc := range cliCommandTable(t) {
		name := strings.Join(tc.args, " ")
		f.reset()
		r := cliExec(t, append([]string{"--server", f.srv.URL, "--data-dir", t.TempDir()}, tc.args...)...)
		if r.exit() != 2 || r.code() != "UNAUTHENTICATED" || len(f.requests()) != 0 {
			t.Errorf("%s without a token: exit %d err %v requests %v", name, r.exit(), r.err, f.requests())
		}
		if !tc.project {
			continue
		}
		f.reset()
		r = cliExec(t, append([]string{"--server", f.srv.URL, "--token", "t", "--data-dir", t.TempDir()}, tc.args...)...)
		if r.exit() != 2 || r.code() != "INVALID_INPUT" || !strings.Contains(r.err.Error(), "no project selected") || len(f.requests()) != 0 {
			t.Errorf("%s without a project: exit %d err %v requests %v", name, r.exit(), r.err, f.requests())
		}
	}
}
