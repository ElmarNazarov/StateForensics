package storage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
)

func storeOpenFile(t *testing.T, dir string) *FileStore {
	t.Helper()
	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// storeBlockPath replaces path by a non-empty directory, so opening, truncating or renaming
// over it fails the way a full or broken disk would.
func storeBlockPath(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func storeUnblockPath(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

func storeLedgerEvent(id, off string) domain.LedgerEvent {
	return domain.LedgerEvent{Source: "wms", Partition: "p0", Offset: off, EventID: id, ContentDigest: "c" + id, Digest: "d" + off, EntityType: "r", ObservedTime: "2026-12-20T00:00:00Z", Event: []byte("{}")}
}

func TestStoreFileStoreEdges(t *testing.T) {
	t.Run("memory", func(t *testing.T) { storeEdgeSuite(t, storeOpenFile(t, "")) })
	t.Run("directory", func(t *testing.T) { storeEdgeSuite(t, storeOpenFile(t, t.TempDir())) })
	t.Run("idempotency restore", func(t *testing.T) { storeIdemRestoreSuite(t, storeOpenFile(t, t.TempDir())) })
}

// Deleting a project removes its ledger from disk as well (§17.3 deletion cascade): after a
// restart only the other project's events remain, and the deleted ids can be ingested again.
func TestStoreFileStoreDeleteProjectDropsLedger(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() }) // an open store keeps its directory on Windows
	for _, p := range []string{"p1", "p2"} {
		if r, err := s.AppendEvents(ctx, p, []domain.LedgerEvent{storeLedgerEvent("E1", "1"), storeLedgerEvent("E2", "")}); err != nil || len(r.Inserted) != 2 {
			t.Fatalf("append %s: %+v %v", p, r, err)
		}
	}
	if err := s.DeleteProject(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s2 := storeOpenFile(t, dir)
	if evs, _ := s2.ListEvents(ctx, "p1", EventFilter{}); len(evs) != 0 {
		t.Fatalf("deleted project kept %d events", len(evs))
	}
	if evs, _ := s2.ListEvents(ctx, "p2", EventFilter{}); len(evs) != 2 {
		t.Fatalf("other project lost events: %d", len(evs))
	}
	if r, err := s2.AppendEvents(ctx, "p1", []domain.LedgerEvent{storeLedgerEvent("E1", "1")}); err != nil || len(r.Inserted) != 1 {
		t.Fatalf("re-ingest after delete: %+v %v", r, err)
	}
}

// Closing an in-memory store holds no lock and succeeds, also twice.
func TestStoreFileStoreCloseInMemory(t *testing.T) {
	s, err := NewFileStore("")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// Opening a data directory that cannot be read is an error, never an empty store.
func TestStoreFileStoreOpenFailures(t *testing.T) {
	t.Run("dir below a file", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewFileStore(filepath.Join(f, "data")); err == nil {
			t.Fatal("a data dir below a regular file must fail")
		}
	})
	for _, c := range []struct {
		name, file string
		dir        bool
		content    string
		want       string
	}{
		{name: "corrupt snapshot", file: "objects.json", content: "{", want: "objects.json"},
		{name: "unreadable snapshot", file: "objects.json", dir: true},
		{name: "corrupt journal", file: "objects.log", content: "garbage\n{}\n", want: "objects.log"},
		{name: "corrupt ledger", file: "events.jsonl", content: "garbage\n{}\n", want: "events.jsonl"},
		{name: "unreadable ledger", file: "events.jsonl", dir: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, c.file)
			if c.dir {
				storeBlockPath(t, p)
			} else if err := os.WriteFile(p, []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			s, err := NewFileStore(dir)
			if err == nil {
				_ = s.Close()
				t.Fatal("open must fail")
			}
			if c.want != "" && !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not name %s", err, c.want)
			}
		})
	}
}

// Write failures surface as errors and leave the in-memory state consistent with what is on
// disk: a failed snapshot rolls back the audit checkpoint and anchors, a failed ledger or
// audit append is reported to the caller.
func TestStoreFileStoreWriteFailures(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := storeOpenFile(t, dir)
	a1, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "a", Detail: json.RawMessage(`{"k":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "b", Detail: json.RawMessage(`{"k":2}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, "p", []domain.LedgerEvent{storeLedgerEvent("E1", "1")}); err != nil {
		t.Fatal(err)
	}
	path := func(n string) string { return filepath.Join(dir, n) }

	// Journal (objects.log) cannot be opened: object writes fail.
	storeBlockPath(t, path("objects.log"))
	if err := s.Put(ctx, KJob, "p", "j", map[string]string{"id": "j"}); err == nil {
		t.Fatal("put must fail when the journal cannot be written")
	}
	// A snapshot still succeeds with a broken journal; the stale journal is only ignored.
	if err := s.AppendAuditAnchor(ctx, AuditAnchor{Seq: a1.Seq, Hash: a1.Hash, Reason: "on_demand"}); err != nil {
		t.Fatalf("anchor with an untruncatable journal: %v", err)
	}
	storeUnblockPath(t, path("objects.log"))

	// Snapshot temp file cannot be created: the anchor is not kept.
	storeBlockPath(t, path("objects.json.tmp"))
	if err := s.AppendAuditAnchor(ctx, AuditAnchor{Seq: a2.Seq, Hash: a2.Hash, Reason: "on_demand"}); err == nil {
		t.Fatal("anchor must fail when the snapshot cannot be written")
	}
	if as, _ := s.ListAuditAnchors(ctx); len(as) != 1 {
		t.Fatalf("failed anchor must be rolled back, have %d", len(as))
	}
	// ... and a prune keeps the old checkpoint.
	if _, err := s.PruneAudit(ctx, AuditCheckpoint{Seq: a1.Seq, Hash: a1.Hash}); err == nil {
		t.Fatal("prune must fail when the snapshot cannot be written")
	}
	if cp, _ := s.AuditCheckpoint(ctx); cp.Seq != 0 {
		t.Fatalf("failed prune must keep the old checkpoint, got %+v", cp)
	}
	storeUnblockPath(t, path("objects.json.tmp"))

	// The snapshot cannot replace objects.json.
	storeBlockPath(t, path("objects.json"))
	if err := s.AckOutbox(ctx, "c", 5); err == nil {
		t.Fatal("ack must fail when the snapshot cannot be renamed into place")
	}
	storeUnblockPath(t, path("objects.json"))

	// Rewriting the audit log fails: redaction and the second half of a prune report it.
	storeBlockPath(t, path("audit.jsonl.tmp"))
	if _, err := s.RedactAudit(ctx, []int64{a2.Seq}); err == nil {
		t.Fatal("redact must fail when the audit log cannot be rewritten")
	}
	if all, _ := s.ListAudit(ctx, "*", 0, 10); len(all) != 2 || all[1].Redacted {
		t.Fatalf("failed redaction must leave the audit trail: %+v", all)
	}
	storeUnblockPath(t, path("audit.jsonl.tmp"))

	// Rewriting the ledger fails: project deletion and restore report it.
	var backup strings.Builder
	if err := s.Backup(ctx, &backup); err != nil {
		t.Fatal(err)
	}
	storeBlockPath(t, path("events.jsonl.tmp"))
	if err := s.DeleteProject(ctx, "p"); err == nil {
		t.Fatal("delete project must fail when the ledger cannot be rewritten")
	}
	vctx := WithAnchorVerifier(WithCheckpointVerifier(ctx, func(AuditCheckpoint) error { return nil }), func(AuditAnchor) error { return nil })
	if err := s.Restore(vctx, strings.NewReader(backup.String())); err == nil {
		t.Fatal("restore must fail when the ledger cannot be rewritten")
	}
	storeUnblockPath(t, path("events.jsonl.tmp"))
	storeBlockPath(t, path("audit.jsonl.tmp"))
	if err := s.Restore(vctx, strings.NewReader(backup.String())); err == nil {
		t.Fatal("restore must fail when the audit log cannot be rewritten")
	}
	storeUnblockPath(t, path("audit.jsonl.tmp"))

	// Appends to the ledger and the audit log cannot open their files.
	storeBlockPath(t, path("events.jsonl"))
	if _, err := s.AppendEvents(ctx, "p", []domain.LedgerEvent{storeLedgerEvent("E9", "9")}); err == nil {
		t.Fatal("append events must fail when the ledger cannot be opened")
	}
	storeBlockPath(t, path("audit.jsonl"))
	if _, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "c"}); err == nil {
		t.Fatal("append audit must fail when the audit log cannot be opened")
	}
}

// The audit checkpoint is made durable before the audit log is rewritten, and a restart drops
// the events it covers. When the rewrite fails, the running store must agree with what a
// restart would show: the pruned events are gone and a backup taken afterwards restores.
func TestStoreFileStorePruneRewriteFailureKeepsBackupRestorable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := storeOpenFile(t, dir)
	var evs []domain.AuditEvent
	for _, a := range []string{"a", "b", "c"} {
		e, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: a})
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	storeBlockPath(t, filepath.Join(dir, "audit.jsonl.tmp"))
	if _, err := s.PruneAudit(ctx, AuditCheckpoint{Seq: evs[0].Seq, Hash: evs[0].Hash}); err == nil {
		t.Fatal("prune must report the failed audit log rewrite")
	}
	storeUnblockPath(t, filepath.Join(dir, "audit.jsonl.tmp"))

	live, err := s.ListAudit(ctx, "*", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 2 || live[0].Seq != evs[1].Seq {
		t.Fatalf("running store still shows pruned audit events: %d events, first seq %d", len(live), live[0].Seq)
	}
	var backup strings.Builder
	if err := s.Backup(ctx, &backup); err != nil {
		t.Fatal(err)
	}
	fresh := storeOpenFile(t, "")
	vctx := WithCheckpointVerifier(ctx, func(AuditCheckpoint) error { return nil })
	if err := fresh.Restore(vctx, strings.NewReader(backup.String())); err != nil {
		t.Fatalf("backup taken after the failed prune must restore: %v", err)
	}
}
