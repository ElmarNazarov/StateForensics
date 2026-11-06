package service_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Shared fixtures for the completeness, reconciliation-job and validation tests.

const s1ERP = "order_no,line,qty,status,updated_at\n10482,1,10,APPROVED,2026-12-19T10:00:00Z\n10483,1,5,APPROVED,2026-12-19T10:00:00Z\n"

func newSvcAt(t *testing.T, importRoot string) *service.Service {
	t.Helper()
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: importRoot})
	svc.Now = func() time.Time { return fixed }
	svc.Jobs.Inline = true
	return svc
}

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

type world struct {
	svc      *service.Service
	alice    context.Context
	bob      context.Context
	project  string
	erp, wms domain.Source
	rules    string
	dir      string
	// lastCounts is by_category of the last reconcile (MATCHED findings are not stored).
	lastCounts map[string]int
}

// setup creates a project with the S1 ERP/WMS sources (declared-complete files) and an
// approved rule set; files are written by the caller before ingest.
func setup(t *testing.T, erp, wms string) *world {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, "erp_order_lines.csv", erp)
	put(t, dir, "wms_reservations.jsonl", wms)
	w := &world{svc: newSvcAt(t, dir), alice: as("alice"), bob: as("bob"), dir: dir}
	prj := m(w.svc.CreateProject(w.alice, service.CreateProject{Name: "completeness"}))
	w.project = prj.ID
	if err := w.svc.AddMember(w.alice, prj.ID, "bob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	w.erp = m(w.svc.CreateSource(w.alice, prj.ID, erpSpec()))
	w.wms = m(w.svc.CreateSource(w.alice, prj.ID, wmsSpec()))
	for _, s := range []domain.Source{w.erp, w.wms} {
		m(w.svc.ApproveSource(w.alice, prj.ID, s.ID))
	}
	raw, err := os.ReadFile("testdata/s1/rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc service.RuleDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	rs := m(w.svc.CreateRuleSet(w.alice, prj.ID, doc))
	m(w.svc.ApproveRuleSet(w.bob, prj.ID, rs.ID))
	w.rules = rs.ID
	return w
}

func (w *world) ingest(t *testing.T, s domain.Source) service.IngestResult {
	t.Helper()
	r, err := w.svc.Ingest(w.alice, w.project, s.ID, 0)
	if err != nil {
		t.Fatalf("ingest %s: %v", s.Spec.SourceID, err)
	}
	return r
}

// reconcile runs a reconciliation and returns logical id → category of its stored findings.
func (w *world) reconcile(t *testing.T, cutoff string) map[string]string {
	t.Helper()
	job := m(w.svc.StartReconciliation(w.alice, w.project, service.ReconcileRequest{RuleSetID: w.rules, Cutoff: cutoff}, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("reconcile job: %s %s", job.State, job.Error)
	}
	var res struct {
		ID         string         `json:"reconciliation_id"`
		ByCategory map[string]int `json:"by_category"`
	}
	if err := json.Unmarshal(job.Result, &res); err != nil {
		t.Fatal(err)
	}
	fs, _ := must2(w.svc.ListFindings(w.alice, w.project, service.FindingFilter{ReconciliationID: res.ID, IncludeSuperseded: true, Limit: 1000}))
	out := map[string]string{}
	for _, f := range fs {
		out[f.LogicalID] = f.Category
	}
	w.lastCounts = res.ByCategory
	return out
}

func (w *world) source(t *testing.T, s domain.Source) domain.Source {
	t.Helper()
	return m(w.svc.GetSource(w.alice, w.project, s.ID))
}
