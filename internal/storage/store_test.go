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

// storeSuite runs the shared storage contract (contract.go) against one implementation.
func storeSuite(t *testing.T, s Store) {
	RunContract(t, s)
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
