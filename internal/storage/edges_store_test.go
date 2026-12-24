package storage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// storeOverlappingCrosswalk is a crosswalk revision mapping one external key to two logical
// ids over the same (unbounded) validity.
func storeOverlappingCrosswalk(id string) domain.CrosswalkRevision {
	return domain.CrosswalkRevision{ID: id, ProjectID: "px", Revision: 1, Entries: []domain.CrosswalkEntry{
		{Source: "erp", Namespace: "o", ExternalID: "9", LogicalID: "order:X", Status: "approved"},
		{Source: "erp", Namespace: "o", ExternalID: "9", LogicalID: "order:Y", Status: "approved"}}}
}

// storeEdgeSuite checks the input validation and no-op paths every backend shares: values
// that cannot be encoded, callbacks that fail, crosswalk integrity on every write path
// (SF-FR crosswalk validity), absent objects, empty batches and outbox/audit maintenance
// with nothing to do.
func storeEdgeSuite(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	type obj struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	unencodable := map[string]any{"c": make(chan int)}
	if err := s.Create(ctx, KJob, "pe", "x", unencodable); err == nil {
		t.Fatal("create of an unencodable value must fail")
	}
	if err := s.Put(ctx, KJob, "pe", "x", unencodable); err == nil {
		t.Fatal("put of an unencodable value must fail")
	}
	if err := s.Put(ctx, KCrosswalk, "px", "xw", storeOverlappingCrosswalk("xw")); !errors.Is(err, ErrConflict) {
		t.Fatalf("put of an overlapping crosswalk revision: want conflict, got %v", err)
	}
	if err := s.Put(ctx, KJob, "pe", "a", obj{"a", "QUEUED"}); err != nil {
		t.Fatal(err)
	}
	// Update: missing object, undecodable target, failing callback, unencodable result.
	var o obj
	if err := s.Update(ctx, KJob, "pe", "missing", &o, func() error { return nil }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update of a missing object: %v", err)
	}
	var n int
	if err := s.Update(ctx, KJob, "pe", "a", &n, func() error { return nil }); err == nil {
		t.Fatal("update into a mismatched type must fail")
	}
	boom := errors.New("callback failed")
	if err := s.Update(ctx, KJob, "pe", "a", &o, func() error { o.State = "LOST"; return boom }); !errors.Is(err, boom) {
		t.Fatalf("update must return the callback error, got %v", err)
	}
	var m map[string]any
	if err := s.Update(ctx, KJob, "pe", "a", &m, func() error { m["c"] = make(chan int); return nil }); err == nil {
		t.Fatal("update producing an unencodable value must fail")
	}
	if err := s.Get(ctx, KJob, "pe", "a", &o); err != nil || o.State != "QUEUED" {
		t.Fatalf("failed updates must leave the object unchanged: %+v %v", o, err)
	}
	if err := s.Put(ctx, KCrosswalk, "px", "xw", map[string]any{"id": "xw", "entries": []any{}}); err != nil {
		t.Fatal(err)
	}
	var xw domain.CrosswalkRevision
	if err := s.Update(ctx, KCrosswalk, "px", "xw", &xw, func() error {
		xw.Entries = storeOverlappingCrosswalk("xw").Entries
		return nil
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("update to an overlapping crosswalk revision: want conflict, got %v", err)
	}
	if err := s.Delete(ctx, KJob, "pe", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete of a missing object: %v", err)
	}

	// Listing: a non-object document never matches a filter; a mismatched target fails;
	// a single-project page cursor works in both directions.
	if err := s.Put(ctx, KJob, "pe", "arr", []int{1, 2}); err != nil {
		t.Fatal(err)
	}
	var filtered []map[string]any
	if _, err := s.List(ctx, KJob, "pe", ListQuery{Where: map[string]any{"state": "QUEUED"}}, &filtered); err != nil || len(filtered) != 1 {
		t.Fatalf("filtered listing: %v %v", filtered, err)
	}
	var wrong []int
	if _, err := s.List(ctx, KJob, "pe", ListQuery{Where: map[string]any{"state": "QUEUED"}}, &wrong); err == nil {
		t.Fatal("listing into a mismatched type must fail")
	}
	for _, id := range []string{"b", "c"} {
		if err := s.Put(ctx, KSchedule, "pe", id, obj{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	var page []obj
	if next, err := s.List(ctx, KSchedule, "pe", ListQuery{After: "b"}, &page); err != nil || next != "" || len(page) != 1 || page[0].ID != "c" {
		t.Fatalf("page after b: %v %q %v", page, next, err)
	}
	page = nil
	if _, err := s.List(ctx, KSchedule, "pe", ListQuery{After: "c", Desc: true}, &page); err != nil || len(page) != 1 || page[0].ID != "b" {
		t.Fatalf("descending page before c: %v %v", page, err)
	}

	// Checkpoints: a first commit must expect sequence 0.
	cp := domain.Checkpoint{ID: "s/p0", SourceID: "s", Partition: "p0", Cursor: "1"}
	if err := s.CommitCheckpoint(ctx, "pe", cp, 3); !errors.Is(err, ErrConflict) {
		t.Fatalf("first checkpoint with a non-zero expected seq: want conflict, got %v", err)
	}

	// Empty batches and batches that match nothing are no-ops.
	if n, err := s.PurgeEvents(ctx, "pe", "s", nil); err != nil || n != 0 {
		t.Fatalf("purge of nothing: %d %v", n, err)
	}
	if n, err := s.DeleteIdempotency(ctx, nil); err != nil || n != 0 {
		t.Fatalf("delete idempotency of nothing: %d %v", n, err)
	}
	if n, err := s.DeleteIdempotency(ctx, []string{"job-none"}); err != nil || n != 0 {
		t.Fatalf("delete idempotency of unknown job: %d %v", n, err)
	}
	if n, err := s.RedactAudit(ctx, nil); err != nil || n != 0 {
		t.Fatalf("redact nothing: %d %v", n, err)
	}
	plain, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "pe", Actor: "u", Action: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.RedactAudit(ctx, []int64{plain.Seq}); err != nil || n != 0 {
		t.Fatalf("an event without detail is not redacted: %d %v", n, err)
	}
	if _, err := s.PruneAudit(ctx, AuditCheckpoint{Seq: plain.Seq + 100, Hash: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("prune to a missing audit event: want not found, got %v", err)
	}

	// Outbox: two job state changes; limits are clamped and honoured; pruning needs a
	// consumer and only removes acknowledged events older than the cut-off.
	for i, st := range []string{"QUEUED", "RUNNING"} {
		if err := s.Put(ctx, KJob, GlobalProject, "job-o", map[string]any{"id": "job-o", "project_id": "pe", "kind": "reconcile", "state": st, "attempts": i}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ReadOutbox(ctx, "edge-consumer", 0)
	if err != nil || len(all) < 2 {
		t.Fatalf("outbox read with a zero limit returns everything: %d %v", len(all), err)
	}
	if one, err := s.ReadOutbox(ctx, "edge-consumer", 1); err != nil || len(one) != 1 || one[0].ID != all[0].ID {
		t.Fatalf("outbox limit 1: %+v %v", one, err)
	}
	if n, err := s.PruneOutbox(ctx, time.Now().Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("prune without consumers removes nothing: %d %v", n, err)
	}
	if err := s.AckOutbox(ctx, "edge-consumer", all[len(all)-1].ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneOutbox(ctx, time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("prune before the events were written removes nothing: %d %v", n, err)
	}
	if n, err := s.PruneOutbox(ctx, time.Now().Add(time.Hour)); err != nil || n != len(all) {
		t.Fatalf("prune of acknowledged events: %d %v", n, err)
	}
	if err := s.Ping(ctx); err != nil {
		t.Fatal(err)
	}
}

// storeIdemRestoreSuite: a backup carries idempotency records either joined
// ("project|kind|actor|key", embedded store) or as separate scope/key rows (PostgreSQL);
// every backend restores both forms.
func storeIdemRestoreSuite(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	doc := `{"version":1,"idempotency":{"p1|job|alice|k1":["h1","job-1"]},"idempotency_rows":[{"scope":"p1|job|bob","key":"k2","input_hash":"h2","job_id":"job-2"}]}`
	if err := s.Restore(ctx, strings.NewReader(doc)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ scope, key, hash, job string }{{"p1|job|alice", "k1", "h1", "job-1"}, {"p1|job|bob", "k2", "h2", "job-2"}} {
		if j, err := s.ClaimIdempotency(ctx, c.scope, c.key, c.hash, "job-new"); err != nil || j != c.job {
			t.Fatalf("restored idempotency %s/%s: %q %v", c.scope, c.key, j, err)
		}
	}
}
