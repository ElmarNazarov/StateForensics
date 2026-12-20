package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// The same request without a cutoff, retried later with the same key, is the same job.
func TestReconcileIdempotencyWithoutCutoff(t *testing.T) {
	w := setup(t, s1ERP, "")
	w.ingest(t, w.erp)
	req := service.ReconcileRequest{RuleSetID: w.rules}
	j1 := m(w.svc.StartReconciliation(w.alice, w.project, req, "k-1"))
	later := fixed.Add(5 * time.Second)
	w.svc.Now = func() time.Time { return later }
	j2, err := w.svc.StartReconciliation(w.alice, w.project, req, "k-1")
	if err != nil {
		t.Fatalf("retry of an identical request must not conflict: %v", err)
	}
	if j2.ID != j1.ID {
		t.Fatalf("retry returned job %s, want %s", j2.ID, j1.ID)
	}
	rec := m(w.svc.ListReconciliations(w.alice, w.project))
	if len(rec) != 1 || rec[0].Cutoff == "" {
		t.Fatalf("the default cutoff must be resolved and recorded: %+v", rec)
	}
}

// A retried reconcile job does not leave the earlier attempt's record non-terminal.
func TestReconcileRetryFinalizesOrphans(t *testing.T) {
	w := setup(t, s1ERP, "")
	w.ingest(t, w.erp)
	w.svc.Jobs.Inline = false
	job := m(w.svc.StartReconciliation(w.alice, w.project, service.ReconcileRequest{RuleSetID: w.rules, Cutoff: "2026-12-19T10:30:00Z"}, ""))
	orphan := domain.Reconciliation{ID: "rec_orphan", ProjectID: w.project, State: domain.RecMatching, RuleSetID: w.rules, JobID: job.ID, CreatedAt: fixed}
	if err := w.svc.Store.Create(context.Background(), storage.KReconciliation, w.project, orphan.ID, orphan); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(w.alice, 60*time.Second)
	defer cancel()
	go w.svc.Jobs.Run(ctx, "worker-test", 1)
	for {
		j := m(w.svc.GetJob(w.alice, job.ID))
		if j.State == domain.JobSucceeded || j.State == domain.JobFailed {
			if j.State != domain.JobSucceeded {
				t.Fatalf("job: %s %s", j.State, j.Error)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal("job did not finish")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	got := m(w.svc.GetReconciliation(w.alice, w.project, orphan.ID))
	if got.State != domain.RecFailed {
		t.Fatalf("earlier attempt left in %s", got.State)
	}
}
