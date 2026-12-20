package service_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// The batch revision that snapshot absence relies on must keep increasing past the
// store's 1000-row list page.
func TestBatchRevisionIsMonotonicPastListPage(t *testing.T) {
	svc := newSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "rev"}))
	src := m(svc.CreateSource(alice, prj.ID, wmsSpec()))
	m(svc.ApproveSource(alice, prj.ID, src.ID))
	ctx := context.Background()
	for i := 1; i <= 1005; i++ {
		b := domain.IngestBatch{ID: fmt.Sprintf("bat_old_%04d", i), SourceID: src.ID, Revision: i, CreatedAt: fixed}
		if err := svc.Store.Create(ctx, storage.KBatch, prj.ID, b.ID, b); err != nil {
			t.Fatal(err)
		}
	}
	r := m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if r.Batch.Revision != 1006 {
		t.Fatalf("batch revision %d, want 1006", r.Batch.Revision)
	}
	r = m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if r.Batch.Revision != 1007 {
		t.Fatalf("batch revision %d, want 1007", r.Batch.Revision)
	}
}

// A streaming source stays STREAMING (so the connector
// keeps polling it) when a record is quarantined or a read fails; the gap or the unknown
// completeness carries the problem, and the next good read recovers.
func TestStreamingSourceStaysPolledAfterQuarantineAndReadError(t *testing.T) {
	dir := t.TempDir()
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "stream"}))
	spec := wmsSpec()
	spec.Completeness = ""
	src := m(svc.CreateSource(alice, prj.ID, spec))
	m(svc.ApproveSource(alice, prj.ID, src.ID))
	m(svc.SetSourceState(alice, prj.ID, src.ID, domain.SrcStreaming))
	file := filepath.Join(dir, "wms_reservations.jsonl")
	put(t, dir, "wms_reservations.jsonl", `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z","undeclared":"x"}
`)
	r := m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if r.Batch.Quarantined == 0 || len(r.Gaps) == 0 {
		t.Fatalf("expected a quarantined record and a gap: %+v", r.Batch)
	}
	got := m(svc.GetSource(alice, prj.ID, src.ID))
	if got.State != domain.SrcStreaming {
		t.Fatalf("a quarantined record stopped polling: state %s", got.State)
	}
	// A read error (the input disappeared) is recorded but does not end streaming.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest(alice, prj.ID, src.ID, 0); err == nil {
		t.Fatal("expected the read to fail")
	}
	got = m(svc.GetSource(alice, prj.ID, src.ID))
	if got.State != domain.SrcStreaming || got.LastError == "" || got.Completeness != "unknown" {
		t.Fatalf("after a read error: state=%s last_error=%q completeness=%s", got.State, got.LastError, got.Completeness)
	}
	// A cancelled run (job cancel, lost lease) does not end streaming either.
	put(t, dir, "wms_reservations.jsonl", `{"event_id":"W-3","external_order_id":"10484","line_no":"1","reserved_qty":"0","ts":"2026-12-19T10:00:05Z"}
`)
	cctx, cancel := context.WithCancel(alice)
	cancel()
	if _, err := svc.Ingest(cctx, prj.ID, src.ID, 0); err == nil {
		t.Fatal("expected the cancelled read to fail")
	}
	if got = m(svc.GetSource(alice, prj.ID, src.ID)); got.State != domain.SrcStreaming {
		t.Fatalf("a cancelled read stopped polling: state %s", got.State)
	}
	m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if got = m(svc.GetSource(alice, prj.ID, src.ID)); got.State != domain.SrcStreaming || got.LastError != "" {
		t.Fatalf("a good read must recover: state=%s last_error=%q", got.State, got.LastError)
	}
}
