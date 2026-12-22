package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// ContractT is the part of *testing.T the storage contract needs, so the suite can live in
// the package (and run from tests/contract against every backend) without importing testing.
type ContractT interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

// RunContract runs the same contract tests against a Store implementation: object CRUD and
// project scoping, pagination, ledger duplicate/redelivery/conflict semantics, retention
// purge, monotonic checkpoints, lease exclusivity and expiry, the audit hash chain,
// idempotency keys and backup/restore (including tampered backups). The store must be empty.
func RunContract(t ContractT, s Store) {
	t.Helper()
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

	contractCrossProjectPaging(t, s)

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
	// Within one page: the same offset twice, a redelivery of an event first seen earlier in
	// the page, a conflicting copy of it, and an event without offset seen twice. Decisions
	// must match one-by-one appends, and sequence numbers must follow page order.
	r, err = s.AppendEvents(ctx, "p4", []domain.LedgerEvent{ev("A", "1", "a"), ev("A", "1", "a"), ev("A", "2", "a"), ev("A", "3", "zz"), ev("B", "1", "b"), ev("N", "", "n"), ev("N", "", "n"), ev("C", "4", "c")})
	if err != nil || len(r.Inserted) != 3 || r.Duplicates != 1 || r.Redelivered != 2 || len(r.Conflicts) != 2 {
		t.Fatalf("in-page ledger semantics: %+v %v", r, err)
	}
	if r.Inserted[0].EventID != "A" || r.Inserted[1].EventID != "N" || r.Inserted[2].EventID != "C" || !(r.Inserted[0].Seq < r.Inserted[1].Seq && r.Inserted[1].Seq < r.Inserted[2].Seq) {
		t.Fatalf("inserted order/seq: %+v", r.Inserted)
	}
	// The redelivery at offset 2 is recorded: replaying it is now a plain duplicate.
	if r, _ = s.AppendEvents(ctx, "p4", []domain.LedgerEvent{ev("A", "2", "a")}); r.Duplicates != 1 || r.Redelivered != 0 {
		t.Fatalf("recorded redelivery must dedupe by offset: %+v", r)
	}
	if p4, _ := s.ListEvents(ctx, "p4", EventFilter{}); len(p4) != 3 {
		t.Fatalf("want 3 logical events in p4, got %d", len(p4))
	}
	if evs2, _ := s.ListEvents(ctx, "p2", EventFilter{}); len(evs2) != 0 {
		t.Fatal("events leaked across projects")
	}
	// Retention purges exactly the given events of the given source.
	if r, err := s.AppendEvents(ctx, "p3", []domain.LedgerEvent{ev("E1", "1", "x"), ev("E2", "2", "y")}); err != nil || len(r.Inserted) != 2 {
		t.Fatalf("insert: %+v %v", r, err)
	}
	p3, _ := s.ListEvents(ctx, "p3", EventFilter{})
	if n, err := s.PurgeEvents(ctx, "p3", "other-source", []int64{p3[0].Seq}); err != nil || n != 0 {
		t.Fatalf("purge of another source removed %d events (%v)", n, err)
	}
	if n, err := s.PurgeEvents(ctx, "p3", "wms", []int64{p3[0].Seq}); err != nil || n != 1 {
		t.Fatalf("purge: n=%d err=%v", n, err)
	}
	if left, _ := s.ListEvents(ctx, "p3", EventFilter{}); len(left) != 1 || left[0].EventID != "E2" {
		t.Fatalf("purge kept %+v", left)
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

	// Backup / restore round trip, with more audit events than one ListAudit page.
	for i := 0; i < 1100; i++ {
		if _, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p2", Actor: "u", Action: "bulk"}); err != nil {
			t.Fatal(err)
		}
	}
	auditBefore := contractAudit(t, s)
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
	if after := contractAudit(t, s); len(after) != len(auditBefore) || after[len(after)-1].Hash != auditBefore[len(auditBefore)-1].Hash {
		t.Fatalf("restore lost audit events: %d -> %d", len(auditBefore), len(after))
	}
	if j, err := s.ClaimIdempotency(ctx, "p1", "k", "h1", "job-z"); err != nil || j != "job-a" {
		t.Fatalf("restore lost idempotency keys: %q %v", j, err)
	}

	// Malformed or tampered backups are invalid input and leave the store untouched.
	var good bytes.Buffer
	if err := s.Backup(ctx, &good); err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	_ = json.Unmarshal(good.Bytes(), &doc)
	var audit []map[string]any
	_ = json.Unmarshal(doc["audit"], &audit)
	tampered := append(append([]map[string]any{}, audit[:3]...), audit[4:]...) // drop one entry
	doc["audit"], _ = json.Marshal(tampered)
	tb, _ := json.Marshal(doc)
	for name, in := range map[string]string{"not json": "{", "version": `{"version":7}`, "chain": string(tb)} {
		if err := s.Restore(ctx, strings.NewReader(in)); !errors.Is(err, ErrInvalidBackup) {
			t.Fatalf("%s: want ErrInvalidBackup, got %v", name, err)
		}
	}
	if after := contractAudit(t, s); len(after) != len(auditBefore) {
		t.Fatalf("rejected restore changed the audit trail: %d", len(after))
	}
}

func contractAudit(t ContractT, s Store) []domain.AuditEvent {
	t.Helper()
	var out []domain.AuditEvent
	var after int64
	for {
		page, err := s.ListAudit(context.Background(), "*", after, 1000)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, page...)
		if len(page) < 1000 {
			return out
		}
		after = page[len(page)-1].Seq
	}
}

// contractListEverything pages through a cross-project listing the way listAll does.
func contractListEverything(t ContractT, s Store, kind string, desc bool) []string {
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

// contractCrossProjectPaging: a "*" listing (schedules, retention, connector polling) must visit
// every object even when a later project's id sorts below the page cursor.
func contractCrossProjectPaging(t ContractT, s Store) {
	t.Helper()
	ctx := context.Background()
	for _, o := range [][2]string{{"p1", "b"}, {"p1", "c"}, {"p2", "a"}, {"p2", "d"}} {
		_ = s.Put(ctx, KSchedule, o[0], o[1], map[string]string{"id": o[1]})
	}
	for _, desc := range []bool{false, true} {
		if got := contractListEverything(t, s, KSchedule, desc); len(got) != 4 {
			t.Fatalf("desc=%v: cross-project pagination skipped objects: %v", desc, got)
		}
	}
}
