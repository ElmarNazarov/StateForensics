// Package harness starts a team-profile StateForensics deployment in-process (API over real
// HTTP, file store, CAS, the reference engine and the in-process lab fixtures) for the
// cross-cutting suites under tests/, and drives the reference scenario S1 on the synthetic
// examples/erp-demo data through the public API.
package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Cutoff is the reconciliation instant of examples/erp-demo (see its run.sh).
const Cutoff = "2026-12-19T12:00:00Z"

// RepoRoot returns the module root (the directory holding go.mod).
func RepoRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

// ExampleDir is examples/erp-demo, the synthetic data set of reference scenario S1.
func ExampleDir(t testing.TB) string { return filepath.Join(RepoRoot(t), "examples", "erp-demo") }

// LabRecorder wraps the lab runner and keeps every request the service sent to the lab.
type LabRecorder struct {
	service.LabRunner
	mu          sync.Mutex
	Rehearsals  []service.LabRequest
	Experiments []service.LabExperimentRequest
}

func (l *LabRecorder) Rehearse(ctx context.Context, req service.LabRequest) (service.LabResult, error) {
	l.mu.Lock()
	l.Rehearsals = append(l.Rehearsals, req)
	l.mu.Unlock()
	return l.LabRunner.Rehearse(ctx, req)
}

func (l *LabRecorder) Experiment(ctx context.Context, req service.LabExperimentRequest) (service.LabExperimentResult, error) {
	l.mu.Lock()
	l.Experiments = append(l.Experiments, req)
	l.mu.Unlock()
	return l.LabRunner.Experiment(ctx, req)
}

// World is one running deployment.
type World struct {
	Dir   string
	Store storage.Store
	// File is the file store when the deployment opened one (nil for a given store).
	File   *storage.FileStore
	Svc    *service.Service
	URL    string
	Lab    *LabRecorder
	Runner *lab.Runner
}

// Options selects the metadata store and data directory of a deployment.
type Options struct {
	// Store is the metadata store; nil opens a file store under Dir/meta.
	Store storage.Store
	// Dir holds the CAS and the keys; empty uses a fresh temporary directory. Reusing the
	// directory of an earlier deployment keeps its evidence and signing keys.
	Dir string
}

// New starts a deployment with four-eyes review (no self-approval) whose import root is
// examples/erp-demo. Jobs run inline, so API calls return finished jobs.
func New(t testing.TB) *World { return Open(t, Options{}) }

// Open is New with the store and directory given.
func Open(t testing.TB, o Options) *World {
	t.Helper()
	dir := o.Dir
	if dir == "" {
		dir = t.TempDir()
	}
	st := o.Store
	var fst *storage.FileStore
	if st == nil {
		var err error
		if fst, err = storage.NewFileStore(filepath.Join(dir, "meta")); err != nil {
			t.Fatal(err)
		}
		// Closed after the server and the lab stop (cleanups run last-in, first-out); an
		// open store keeps its LOCK file, and Windows cannot remove the directory then.
		t.Cleanup(func() { _ = fst.Close() })
		st = fst
	}
	svc := service.New(st, cas.FS{Root: filepath.Join(dir, "cas")}, engine.New(), service.Config{DataDir: dir, ImportRoot: ExampleDir(t)})
	svc.Jobs.Inline = true
	runner, stop, err := lab.StartInProcess()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	rec := &LabRecorder{LabRunner: runner}
	svc.Lab = rec
	srv := httptest.NewServer(api.New(svc).Handler())
	t.Cleanup(srv.Close)
	return &World{Dir: dir, Store: st, File: fst, Svc: svc, URL: srv.URL, Lab: rec, Runner: runner}
}

// Token issues an API token for subject (scopes such as "admin" are optional).
func (w *World) Token(t testing.TB, subject string, scopes ...string) string {
	t.Helper()
	tok, _, err := auth.IssueToken(context.Background(), w.Store, subject, scopes, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// httpClient bounds every call, so a response that never ends fails the test with its path
// instead of hanging it.
var httpClient = &http.Client{Timeout: 60 * time.Second}

// Client calls the API as one principal.
type Client struct {
	T     testing.TB
	Base  string
	Token string
}

// Client returns an API client for a fresh token of subject.
func (w *World) Client(t testing.TB, subject string, scopes ...string) Client {
	return Client{T: t, Base: w.URL, Token: w.Token(t, subject, scopes...)}
}

// Raw sends one request and returns the status and the raw body.
func (c Client) Raw(method, path string, body any) (int, []byte) {
	c.T.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.T.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.Base+path, rd)
	if err != nil {
		c.T.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		c.T.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// Do sends a request, requires the status and decodes a JSON object body.
func (c Client) Do(method, path string, body any, want int) map[string]any {
	c.T.Helper()
	code, raw := c.Raw(method, path, body)
	if code != want {
		c.T.Fatalf("%s %s: status %d, want %d: %s", method, path, code, want, raw)
	}
	out := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

// Items returns the items of a paged list response.
func Items(m map[string]any) []map[string]any {
	var out []map[string]any
	list, _ := m["items"].([]any)
	for _, x := range list {
		if o, ok := x.(map[string]any); ok {
			out = append(out, o)
		}
	}
	return out
}

// SourceSpec reads a SourceSpec YAML file of the example as a JSON-ready object.
func SourceSpec(t testing.TB, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(ExampleDir(t), name))
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

// S1 holds the ids of a project that went through the whole reference scenario.
type S1 struct {
	Project        string
	Sources        []string
	RuleSet        string
	Reconciliation string
	Finding        string
	Plan           string
	Trials         []string
	Experiments    []string
	Bundles        []string
	Jobs           []string
	Gaps           []string
	Candidates     []string
	Schedule       string
}

// IDs lists every id of the project (the project first).
func (s S1) IDs() []string {
	out := []string{s.Project, s.RuleSet, s.Reconciliation, s.Finding, s.Plan, s.Schedule}
	for _, l := range [][]string{s.Sources, s.Trials, s.Experiments, s.Bundles, s.Jobs, s.Gaps, s.Candidates} {
		out = append(out, l...)
	}
	var keep []string
	for _, id := range out {
		if id != "" {
			keep = append(keep, id)
		}
	}
	return keep
}

// RunS1 drives scenario S1 over the API: owner creates the project, adds reviewer (rules,
// plans) and approver (sources, four-eyes), registers, validates and ingests both sources,
// reconciles, plans, rehearses in the lab, runs a cause-injection experiment and exports a
// signed bundle.
func (w *World) RunS1(t testing.TB, owner, reviewer, approver Client, reviewerSub, approverSub string) S1 {
	t.Helper()
	var c S1
	c.Project = owner.Do("POST", "/v1/projects", map[string]any{"name": "erp-demo"}, 201)["id"].(string)
	p := "/v1/projects/" + c.Project
	owner.Do("POST", p+"/members", map[string]any{"subject": reviewerSub, "role": domain.RoleReviewer}, 201)
	owner.Do("POST", p+"/members", map[string]any{"subject": approverSub, "role": domain.RoleAdmin}, 201)
	for _, f := range []string{"erp.source.yaml", "warehouse.source.yaml"} {
		sid := owner.Do("POST", p+"/sources", SourceSpec(t, f), 201)["id"].(string)
		c.Sources = append(c.Sources, sid)
		owner.Do("POST", p+"/sources/"+sid+"/validate", nil, 200)
		approver.Do("POST", p+"/sources/"+sid+"/approve", nil, 200)
		job := owner.Do("POST", p+"/sources/"+sid+"/snapshot", map[string]any{"max_pages": 0}, 202)
		if job["state"] != string(domain.JobSucceeded) {
			t.Fatalf("ingest %s: %v", f, job)
		}
		c.Jobs = append(c.Jobs, job["id"].(string))
	}
	raw, err := os.ReadFile(filepath.Join(ExampleDir(t), "rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rules map[string]any
	if err := json.Unmarshal(raw, &rules); err != nil {
		t.Fatal(err)
	}
	c.RuleSet = owner.Do("POST", p+"/rulesets", rules, 201)["id"].(string)
	reviewer.Do("POST", p+"/rulesets/"+c.RuleSet+"/approve", nil, 200)
	rec := owner.Do("POST", p+"/reconciliations", map[string]any{"ruleset_id": c.RuleSet, "cutoff": Cutoff}, 202)
	if rec["state"] != string(domain.JobSucceeded) {
		t.Fatalf("reconciliation: %v", rec)
	}
	c.Jobs = append(c.Jobs, rec["id"].(string))
	if res, ok := rec["result"].(map[string]any); ok {
		c.Reconciliation, _ = res["reconciliation_id"].(string)
	}
	found := Items(owner.Do("GET", p+"/findings?category=CONFIRMED_MISMATCH", nil, 200))
	if len(found) != 1 {
		t.Fatalf("want one confirmed mismatch, got %v", found)
	}
	c.Finding = found[0]["id"].(string)
	c.Plan = owner.Do("POST", p+"/findings/"+c.Finding+"/recovery-plans", nil, 201)["id"].(string)
	reviewer.Do("POST", p+"/recovery-plans/"+c.Plan+"/approvals", map[string]any{"decision": "approve", "scope": "lab_rehearsal"}, 201)
	rj := owner.Do("POST", p+"/recovery-plans/"+c.Plan+"/lab-rehearse", map[string]any{}, 202)
	if rj["state"] != string(domain.JobSucceeded) {
		t.Fatalf("rehearsal: %v", rj)
	}
	c.Jobs = append(c.Jobs, rj["id"].(string))
	for _, tr := range Items(owner.Do("GET", p+"/recovery-plans/"+c.Plan+"/trials", nil, 200)) {
		c.Trials = append(c.Trials, tr["id"].(string))
	}
	// Experiments test hypotheses of an investigated finding.
	owner.Do("POST", p+"/findings/"+c.Finding+"/investigate", map[string]any{}, 201)
	// The first investigated hypothesis the lab can test with a fault.
	_, hraw := owner.Raw("GET", p+"/findings/"+c.Finding+"/hypotheses", nil)
	kinds := regexp.MustCompile(`"kind":"([a-z_]+)"`).FindAllStringSubmatch(string(hraw), -1)
	var exp map[string]any
	var tried []string
	for _, k := range kinds {
		tried = append(tried, k[1])
		if code, _ := reviewer.Raw("POST", p+"/findings/"+c.Finding+"/experiments/approvals", map[string]any{"hypothesis_kind": k[1], "decision": "approve", "comment": "lab only"}); code == 201 {
			exp = map[string]any{"hypothesis_kind": k[1]}
			break
		}
	}
	if exp != nil {
		ej := owner.Do("POST", p+"/findings/"+c.Finding+"/experiments", exp, 202)
		if ej["state"] != string(domain.JobSucceeded) {
			t.Fatalf("experiment: %v", ej)
		}
		c.Jobs = append(c.Jobs, ej["id"].(string))
	} else {
		// Without AI assistance the example yields only rule hypotheses (timing_only,
		// violated_state) that no lab fault tests, so no experiment can run; a completed
		// experiment record is placed in the store so suites have one to protect.
		now := time.Now().UTC()
		e := domain.Experiment{ID: domain.NewID("exp"), ProjectID: c.Project, FindingID: c.Finding, HypothesisKind: "downstream_processing_failure",
			Fault: "handler_failure", Profile: "compose-demo@1", Status: "COMPLETED", CreatedBy: "alice", StartedAt: now, FinishedAt: &now, Note: "seeded: " + strings.Join(tried, ",")}
		if err := w.Store.Create(context.Background(), storage.KExperiment, c.Project, e.ID, e); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range Items(owner.Do("GET", p+"/findings/"+c.Finding+"/experiments", nil, 200)) {
		c.Experiments = append(c.Experiments, e["id"].(string))
	}
	reviewer.Do("POST", p+"/recovery-plans/"+c.Plan+"/approvals", map[string]any{"decision": "approve", "scope": "export"}, 201)
	c.Bundles = append(c.Bundles, owner.Do("POST", p+"/recovery-plans/"+c.Plan+"/export", nil, 201)["id"].(string))
	for _, g := range Items(owner.Do("GET", p+"/gaps", nil, 200)) {
		c.Gaps = append(c.Gaps, g["id"].(string))
	}
	for _, m := range Items(owner.Do("GET", p+"/match-candidates", nil, 200)) {
		c.Candidates = append(c.Candidates, m["id"].(string))
	}
	if code, raw := owner.Raw("POST", p+"/schedules", map[string]any{"ruleset_id": c.RuleSet, "interval_seconds": 3600, "budget_runs": 1}); code == 201 {
		var s map[string]any
		_ = json.Unmarshal(raw, &s)
		c.Schedule, _ = s["id"].(string)
	} else if !strings.Contains(string(raw), "code") {
		t.Fatalf("schedule: %d %s", code, raw)
	}
	return c
}
