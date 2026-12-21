package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	auditBefore := allAudit(t, s)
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
	if after := allAudit(t, s); len(after) != len(auditBefore) || after[len(after)-1].Hash != auditBefore[len(auditBefore)-1].Hash {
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
	if after := allAudit(t, s); len(after) != len(auditBefore) {
		t.Fatalf("rejected restore changed the audit trail: %d", len(after))
	}
}

func allAudit(t *testing.T, s Store) []domain.AuditEvent {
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
	_ = s.Close()
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	var m map[string]string
	if err := s2.Get(ctx, KProject, "p", "p", &m); err != nil {
		t.Fatal(err)
	}
	r, _ := s2.AppendEvents(ctx, "p", []domain.LedgerEvent{{Source: "a", Partition: "0", Offset: "1", EventID: "e", ContentDigest: "c", Event: []byte(`{}`)}})
	if r.Duplicates != 1 {
		t.Fatal("restart must not re-accept an already durable event")
	}
}

// TestFileStoreDirectoryIsExclusive: two processes on one data directory would each rewrite
// objects.json from a stale snapshot (losing approvals) and reuse event/audit seq numbers,
// so a second open fails fast until the first store is closed.
func TestFileStoreDirectoryIsExclusive(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileStore(dir); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("second open of a locked data directory: want ErrStoreLocked, got %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("open after close: %v", err)
	}
	_ = s2.Close()
}

// TestFileStoreToleratesTornTail: a crash during an append leaves a partial last JSONL line;
// the store must still open, keep every complete record and drop only the torn one.
func TestFileStoreToleratesTornTail(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewFileStore(dir)
	ctx := context.Background()
	_, _ = s.AppendEvents(ctx, "p", []domain.LedgerEvent{{Source: "a", Partition: "0", Offset: "1", EventID: "e1", ContentDigest: "c", Event: []byte(`{}`)}})
	_, _ = s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "x"})
	_ = s.Close()
	for _, f := range []string{"events.jsonl", "audit.jsonl"} {
		fh, err := os.OpenFile(filepath.Join(dir, f), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fh.WriteString(`{"seq":2,"project_id":"p","sour`)
		_ = fh.Close()
	}
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("torn tail must not make the store unloadable: %v", err)
	}
	if evs, _ := s2.ListEvents(ctx, "p", EventFilter{}); len(evs) != 1 {
		t.Fatalf("events after torn tail: %d", len(evs))
	}
	if a, _ := s2.ListAudit(ctx, "*", 0, 0); len(a) != 1 {
		t.Fatalf("audit after torn tail: %d", len(a))
	}
	// New appends land on a clean line.
	r, _ := s2.AppendEvents(ctx, "p", []domain.LedgerEvent{{Source: "a", Partition: "0", Offset: "2", EventID: "e2", ContentDigest: "c2", Event: []byte(`{}`)}})
	if len(r.Inserted) != 1 {
		t.Fatal("append after recovery")
	}
	_ = s2.Close()
	s3, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("reopen after recovery: %v", err)
	}
	if evs, _ := s3.ListEvents(ctx, "p", EventFilter{}); len(evs) != 2 {
		t.Fatalf("events after recovery and append: %d", len(evs))
	}
	_ = s3.Close()

	// Corruption that is not a torn final line is still an error.
	_ = os.WriteFile(filepath.Join(dir, "audit.jsonl"), []byte("garbage\n{\"seq\":1}\n"), 0o600)
	if _, err := NewFileStore(dir); err == nil {
		t.Fatal("corruption before the last line must be reported")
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

// Replicas starting at once must not race on the schema migration: each runs Migrate against a
// fresh database and all succeed.
func TestPGMigrateConcurrently(t *testing.T) {
	dsn := os.Getenv("SF_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("SF_TEST_PG_DSN not set (run `just go-test-pg`)")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	name := fmt.Sprintf("sf_migrate_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") }()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	fresh := strings.Replace(dsn, "/"+cfg.Database+"?", "/"+name+"?", 1)
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		go func() { errs <- Migrate(ctx, fresh) }()
	}
	for i := 0; i < 6; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent migration failed: %v", err)
		}
	}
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

// A tear that removes only the final newline leaves a complete record;
// the loader keeps it and restores the newline so the next append starts on a clean line.
func TestFileStoreRepairsMissingFinalNewline(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewFileStore(dir)
	ctx := context.Background()
	_, _ = s.AppendEvents(ctx, "p", []domain.LedgerEvent{{Source: "a", Partition: "0", Offset: "1", EventID: "e1", ContentDigest: "c", Event: []byte(`{}`)}})
	_, _ = s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "x"})
	_ = s.Close()
	for _, f := range []string{"events.jsonl", "audit.jsonl"} {
		p := filepath.Join(dir, f)
		b, err := os.ReadFile(p)
		if err != nil || len(b) == 0 || b[len(b)-1] != '\n' {
			t.Fatalf("%s: %v", f, err)
		}
		if err := os.WriteFile(p, b[:len(b)-1], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("reopen after tear: %v", err)
	}
	_, _ = s2.AppendEvents(ctx, "p", []domain.LedgerEvent{{Source: "a", Partition: "0", Offset: "2", EventID: "e2", ContentDigest: "c2", Event: []byte(`{}`)}})
	_, _ = s2.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "y"})
	_ = s2.Close()
	s3, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("reopen after next append: %v", err)
	}
	defer s3.Close()
	if evs, _ := s3.ListEvents(ctx, "p", EventFilter{}); len(evs) != 2 {
		t.Fatalf("events: %d", len(evs))
	}
	if a, _ := s3.ListAudit(ctx, "*", 0, 0); len(a) != 2 {
		t.Fatalf("audit: %d", len(a))
	}
}

// Restore recomputes every audit hash over a canonical encoding, so a
// backup whose entries were edited, spliced out (prev_hash rewired) or cut from the head is
// refused, while a detail re-serialised by the database (jsonb spacing and key order) still
// verifies.
func TestRestoreRecomputesAuditHashChain(t *testing.T) {
	ctx := context.Background()
	s, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i, d := range []string{`{"b":1,"a":"x<y"}`, `{"z":{"k":2,"j":[1,2]}}`, ``, `{"n":12345678901234567890}`, `{"q":"r"}`} {
		e := domain.AuditEvent{ProjectID: "p", Actor: "u", Action: fmt.Sprintf("a%d", i)}
		if d != "" {
			e.Detail = json.RawMessage(d)
		}
		if _, err := s.AppendAudit(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	var good bytes.Buffer
	if err := s.Backup(ctx, &good); err != nil {
		t.Fatal(err)
	}
	mutate := func(f func(audit []map[string]any) []map[string]any) string {
		var doc map[string]json.RawMessage
		_ = json.Unmarshal(good.Bytes(), &doc)
		var audit []map[string]any
		_ = json.Unmarshal(doc["audit"], &audit)
		doc["audit"], _ = json.Marshal(f(audit))
		b, _ := json.Marshal(doc)
		return string(b)
	}
	bad := map[string]string{
		"splice": mutate(func(a []map[string]any) []map[string]any {
			a[2]["prev_hash"] = a[0]["hash"]
			return append(append([]map[string]any{}, a[:1]...), a[2:]...)
		}),
		"edit": mutate(func(a []map[string]any) []map[string]any {
			a[1]["actor"] = "someone-else"
			return a
		}),
		"head": mutate(func(a []map[string]any) []map[string]any { return a[1:] }),
	}
	for name, in := range bad {
		if err := s.Restore(ctx, strings.NewReader(in)); !errors.Is(err, ErrInvalidBackup) {
			t.Errorf("%s: want ErrInvalidBackup, got %v", name, err)
		}
	}
	// jsonb-style re-serialisation of details is not tampering.
	jsonb := strings.NewReplacer(`{"b":1,"a":"x<y"}`, `{"a": "x<y", "b": 1}`, `{"z":{"k":2,"j":[1,2]}}`, `{"z": {"j": [1, 2], "k": 2}}`).Replace(good.String())
	if jsonb == good.String() {
		t.Fatal("test did not re-serialise the details")
	}
	if err := s.Restore(ctx, strings.NewReader(jsonb)); err != nil {
		t.Fatalf("re-serialised details must verify: %v", err)
	}
}

// Object writes are journaled (one appended record each) instead of rewriting objects.json
// on every write, so a write costs O(record) rather than O(all objects) (SF-NFR-01: a
// 1M-row local run stores snapshot membership, checkpoints and findings). Every kind of
// write survives a restart from the journal alone.
func TestFileStoreJournalReplaysEveryWriteAfterRestart(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	type obj struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	_ = s.Create(ctx, KJob, "p", "a", obj{"a", "QUEUED"})
	_ = s.Create(ctx, KJob, "p", "b", obj{"b", "QUEUED"})
	var o obj
	_ = s.Update(ctx, KJob, "p", "a", &o, func() error { o.State = "DONE"; return nil })
	_ = s.Put(ctx, KProject, "p", "p", obj{"p", "x"})
	_ = s.Delete(ctx, KJob, "p", "b")
	if err := s.CommitCheckpoint(ctx, "p", domain.Checkpoint{ID: "src|0", SourceID: "src", Partition: "0", Cursor: "10"}, 0); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.AcquireLease(ctx, "job:a", "w1", time.Hour); !ok {
		t.Fatal("lease")
	}
	_, _ = s.AcquireLease(ctx, "job:b", "w1", time.Hour)
	_ = s.ReleaseLease(ctx, "job:b", "w1")
	if _, err := s.ClaimIdempotency(ctx, "p", "k", "h", "job-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "objects.json")); !os.IsNotExist(err) {
		t.Fatalf("small writes must be journaled, not rewrite objects.json (stat: %v)", err)
	}
	_ = s.Close()

	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s2.Get(ctx, KJob, "p", "a", &o); err != nil || o.State != "DONE" {
		t.Fatalf("update not replayed: %v %+v", err, o)
	}
	if err := s2.Get(ctx, KJob, "p", "b", &o); err != ErrNotFound {
		t.Fatalf("delete not replayed: %v", err)
	}
	if err := s2.Get(ctx, KProject, "p", "p", &o); err != nil {
		t.Fatalf("put not replayed: %v", err)
	}
	if err := s2.CommitCheckpoint(ctx, "p", domain.Checkpoint{ID: "src|0", SourceID: "src", Partition: "0", Cursor: "11"}, 1); err != nil {
		t.Fatalf("checkpoint seq not replayed: %v", err)
	}
	if ok, _ := s2.AcquireLease(ctx, "job:a", "w2", time.Hour); ok {
		t.Fatal("held lease not replayed")
	}
	if ok, _ := s2.AcquireLease(ctx, "job:b", "w2", time.Hour); !ok {
		t.Fatal("released lease not replayed")
	}
	if id, err := s2.ClaimIdempotency(ctx, "p", "k", "h", "job-2"); err != nil || id != "job-1" {
		t.Fatalf("idempotency claim not replayed: %v %s", err, id)
	}
}

// Compaction writes a new objects.json and then empties the journal. A crash between the two
// leaves journal records of the previous generation, which must not be replayed over the
// newer snapshot: here they would resurrect a deleted project's objects.
func TestFileStoreIgnoresJournalOfOlderGeneration(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s, _ := NewFileStore(dir)
	_ = s.Put(ctx, KProject, "gone", "gone", map[string]string{"id": "gone"})
	_ = s.Put(ctx, KSource, "gone", "s1", map[string]string{"id": "s1"})
	_ = s.Put(ctx, KProject, "kept", "kept", map[string]string{"id": "kept"})
	stale, err := os.ReadFile(filepath.Join(dir, "objects.log"))
	if err != nil || len(stale) == 0 {
		t.Fatalf("journal: %v", err)
	}
	if err := s.DeleteProject(ctx, "gone"); err != nil { // compacts
		t.Fatal(err)
	}
	_ = s.Close()
	// Simulate the crash: the old generation's records are still in the journal.
	if err := os.WriteFile(filepath.Join(dir, "objects.log"), stale, 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := s2.Get(ctx, KSource, "gone", "s1", &m); err != ErrNotFound {
		t.Fatalf("stale journal resurrected a deleted object: %v", err)
	}
	if err := s2.Get(ctx, KProject, "kept", "kept", &m); err != nil {
		t.Fatalf("snapshot object lost: %v", err)
	}
	// Writes after the reopen are replayed (current generation) despite the stale prefix.
	_ = s2.Put(ctx, KProject, "new", "new", map[string]string{"id": "new"})
	_ = s2.Close()
	s3, _ := NewFileStore(dir)
	defer s3.Close()
	if err := s3.Get(ctx, KProject, "new", "new", &m); err != nil {
		t.Fatalf("current-generation write lost: %v", err)
	}
	if err := s3.Get(ctx, KSource, "gone", "s1", &m); err != ErrNotFound {
		t.Fatalf("stale journal resurrected a deleted object after reopen: %v", err)
	}
}

// A crash during a journal append leaves a torn last record: it is dropped, the rest stays.
func TestFileStoreJournalToleratesTornTail(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s, _ := NewFileStore(dir)
	_ = s.Put(ctx, KProject, "p", "p", map[string]string{"id": "p"})
	_ = s.Close()
	fh, err := os.OpenFile(filepath.Join(dir, "objects.log"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fh.WriteString(`{"epoch":0,"op":"put","kind":"job","proj`)
	_ = fh.Close()
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("torn journal tail must not make the store unloadable: %v", err)
	}
	defer s2.Close()
	var m map[string]string
	if err := s2.Get(ctx, KProject, "p", "p", &m); err != nil {
		t.Fatal(err)
	}
}

// The journal is compacted into objects.json once it outgrows the snapshot, and the state is
// the same after a restart either way.
func TestFileStoreCompactsJournal(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s, _ := NewFileStore(dir)
	big := strings.Repeat("x", 64<<10)
	for i := 0; i < 400; i++ { // ~25 MiB of journal: more than the compaction floor
		_ = s.Put(ctx, KJob, "p", fmt.Sprintf("j%03d", i%20), map[string]string{"id": fmt.Sprint(i), "pad": big})
	}
	fi, err := os.Stat(filepath.Join(dir, "objects.log"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > 20<<20 {
		t.Fatalf("journal not compacted: %d bytes", fi.Size())
	}
	if _, err := os.Stat(filepath.Join(dir, "objects.json")); err != nil {
		t.Fatalf("compaction wrote no snapshot: %v", err)
	}
	_ = s.Close()
	s2, _ := NewFileStore(dir)
	defer s2.Close()
	var m map[string]string
	if err := s2.Get(ctx, KJob, "p", "j019", &m); err != nil || m["id"] != "399" {
		t.Fatalf("state after compaction and restart: %v %s", err, m["id"])
	}
}
