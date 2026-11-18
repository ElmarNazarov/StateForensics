package storage

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// storeSuite runs the same contract tests against every Store implementation.
func storeSuite(t *testing.T, s Store) {
	ctx := context.Background()
	type obj struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if err := s.Create(ctx, KJob, "p1", "a", obj{"a", "QUEUED"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, KJob, "p1", "a", obj{"a", "QUEUED"}); err != ErrConflict {
		t.Fatalf("want conflict, got %v", err)
	}
	_ = s.Put(ctx, KJob, "p1", "b", obj{"b", "RUNNING"})
	_ = s.Put(ctx, KJob, "p2", "c", obj{"c", "QUEUED"})
	var got obj
	if err := s.Get(ctx, KJob, "p2", "a", &got); err != ErrNotFound {
		t.Fatalf("cross-project read must be not found, got %v", err)
	}
	var list []obj
	if _, err := s.List(ctx, KJob, "p1", ListQuery{Where: map[string]any{"state": "QUEUED"}}, &list); err != nil || len(list) != 1 || list[0].ID != "a" {
		t.Fatalf("list filter: %v %v", list, err)
	}
	list = nil
	next, err := s.List(ctx, KJob, "p1", ListQuery{Limit: 1}, &list)
	if err != nil || len(list) != 1 || next != "a" {
		t.Fatalf("pagination: %v %q %v", list, next, err)
	}
	var u obj
	if err := s.Update(ctx, KJob, "p1", "a", &u, func() error { u.State = "DONE"; return nil }); err != nil {
		t.Fatal(err)
	}
	_ = s.Get(ctx, KJob, "p1", "a", &got)
	if got.State != "DONE" {
		t.Fatal("update not applied")
	}

	crossProjectPaging(t, s)

	// Ledger: duplicates, redelivery, conflicts.
	ev := func(id, off, cd string) domain.LedgerEvent {
		return domain.LedgerEvent{Source: "wms", Partition: "p0", Offset: off, EventID: id, ContentDigest: cd, Digest: "d" + off, EntityType: "r", ObservedTime: "2026-12-20T00:00:00Z", Event: []byte(`{}`)}
	}
	r, err := s.AppendEvents(ctx, "p1", []domain.LedgerEvent{ev("E1", "1", "x"), ev("E2", "2", "y")})
	if err != nil || len(r.Inserted) != 2 {
		t.Fatalf("insert: %+v %v", r, err)
	}
	r, _ = s.AppendEvents(ctx, "p1", []domain.LedgerEvent{ev("E1", "1", "x"), ev("E1", "5", "x"), ev("E3", "2", "z"), ev("E2", "9", "other")})
	if r.Duplicates != 1 || r.Redelivered != 1 || len(r.Conflicts) != 2 || len(r.Inserted) != 0 {
		t.Fatalf("ledger semantics: %+v", r)
	}
	evs, _ := s.ListEvents(ctx, "p1", EventFilter{})
	if len(evs) != 2 {
		t.Fatalf("want 2 logical events, got %d", len(evs))
	}
	if evs2, _ := s.ListEvents(ctx, "p2", EventFilter{}); len(evs2) != 0 {
		t.Fatal("events leaked across projects")
	}

	// Checkpoints are monotonic.
	cp := domain.Checkpoint{ID: "src/p0", SourceID: "src", Partition: "p0", Cursor: "10"}
	if err := s.CommitCheckpoint(ctx, "p1", cp, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitCheckpoint(ctx, "p1", cp, 0); err != ErrConflict {
		t.Fatalf("stale checkpoint must conflict, got %v", err)
	}
	if err := s.CommitCheckpoint(ctx, "p1", cp, 1); err != nil {
		t.Fatal(err)
	}

	// Leases.
	ok, _ := s.AcquireLease(ctx, "job-1", "w1", time.Minute)
	ok2, _ := s.AcquireLease(ctx, "job-1", "w2", time.Minute)
	if !ok || ok2 {
		t.Fatal("lease exclusivity")
	}
	_ = s.ReleaseLease(ctx, "job-1", "w1")
	if ok3, _ := s.AcquireLease(ctx, "job-1", "w2", 10*time.Millisecond); !ok3 {
		t.Fatal("lease after release")
	}
	time.Sleep(30 * time.Millisecond)
	if ok4, _ := s.AcquireLease(ctx, "job-1", "w3", time.Minute); !ok4 {
		t.Fatal("expired lease must be reclaimable")
	}

	// Audit hash chain.
	a1, _ := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p1", Actor: "u", Action: "x"})
	a2, _ := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p1", Actor: "u", Action: "y"})
	if a2.PrevHash != a1.Hash || a2.Hash != AuditHash(a1.Hash, a2) {
		t.Fatal("audit chain broken")
	}

	// Idempotency.
	if j, _ := s.ClaimIdempotency(ctx, "p1", "k", "h1", "job-a"); j != "job-a" {
		t.Fatal("claim")
	}
	if j, _ := s.ClaimIdempotency(ctx, "p1", "k", "h1", "job-b"); j != "job-a" {
		t.Fatal("same key same hash returns original job")
	}
	if _, err := s.ClaimIdempotency(ctx, "p1", "k", "h2", "job-c"); err != ErrConflict {
		t.Fatal("same key different body must conflict")
	}

	// Backup / restore round trip.
	var buf bytes.Buffer
	if err := s.Backup(ctx, &buf); err != nil {
		t.Fatal(err)
	}
	_ = s.Put(ctx, KJob, "p1", "zzz", obj{"zzz", "X"})
	if err := s.Restore(ctx, &buf); err != nil {
		t.Fatal(err)
	}
	if err := s.Get(ctx, KJob, "p1", "zzz", &got); err != ErrNotFound {
		t.Fatal("restore must return to backup state")
	}
	if evs, _ := s.ListEvents(ctx, "p1", EventFilter{}); len(evs) != 2 {
		t.Fatalf("events after restore: %d", len(evs))
	}
}

func TestFileStoreContract(t *testing.T) {
	s, _ := NewFileStore("")
	storeSuite(t, s)
}

func TestFileStorePersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewFileStore(dir)
	ctx := context.Background()
	_ = s.Put(ctx, KProject, "p", "p", map[string]string{"id": "p"})
	_, _ = s.AppendEvents(ctx, "p", []domain.LedgerEvent{{Source: "a", Partition: "0", Offset: "1", EventID: "e", ContentDigest: "c", Event: []byte(`{}`)}})
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := s2.Get(ctx, KProject, "p", "p", &m); err != nil {
		t.Fatal(err)
	}
	r, _ := s2.AppendEvents(ctx, "p", []domain.LedgerEvent{{Source: "a", Partition: "0", Offset: "1", EventID: "e", ContentDigest: "c", Event: []byte(`{}`)}})
	if r.Duplicates != 1 {
		t.Fatal("restart must not re-accept an already durable event")
	}
}

func TestPGStoreContract(t *testing.T) {
	dsn := os.Getenv("SF_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("SF_TEST_PG_DSN not set (run `just go-test-pg`)")
	}
	s, err := NewPGStore(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_ = s.Restore(context.Background(), bytes.NewBufferString(`{"version":1}`))
	storeSuite(t, s)
}

// listEverything pages through a cross-project listing the way listAll does.
func listEverything(t *testing.T, s Store, kind string, desc bool) []string {
	t.Helper()
	type obj struct {
		ID string `json:"id"`
	}
	var ids []string
	after := ""
	for i := 0; i < 100; i++ {
		var page []obj
		next, err := s.List(context.Background(), kind, "*", ListQuery{After: after, Limit: 1, Desc: desc}, &page)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range page {
			ids = append(ids, o.ID)
		}
		if next == "" {
			return ids
		}
		after = next
	}
	t.Fatal("pagination did not terminate")
	return nil
}

// crossProjectPaging: a "*" listing (schedules, retention, connector polling) must visit
// every object even when a later project's id sorts below the page cursor.
func crossProjectPaging(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	for _, o := range [][2]string{{"p1", "b"}, {"p1", "c"}, {"p2", "a"}, {"p2", "d"}} {
		_ = s.Put(ctx, KSchedule, o[0], o[1], map[string]string{"id": o[1]})
	}
	for _, desc := range []bool{false, true} {
		if got := listEverything(t, s, KSchedule, desc); len(got) != 4 {
			t.Fatalf("desc=%v: cross-project pagination skipped objects: %v", desc, got)
		}
	}
}
