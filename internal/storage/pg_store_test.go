package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// storePGOpen opens a migrated store and a plain connection on a fresh database.
func storePGOpen(t *testing.T) (*PGStore, *pgx.Conn) {
	t.Helper()
	dsn := freshPGDatabase(t)
	ctx := context.Background()
	s, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	// Cleanups run last-in first-out: close both before the database is dropped.
	t.Cleanup(func() {
		_ = conn.Close(context.Background())
		_ = s.Close()
	})
	if _, err := conn.Exec(ctx, `CREATE FUNCTION sf_store_fail() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected store failure' USING ERRCODE = TG_ARGV[0]; END $$`); err != nil {
		t.Fatal(err)
	}
	return s, conn
}

// storePGFailing installs a statement trigger that makes every "<event> ON <table>" fail
// with SQLSTATE code until the returned function removes it.
func storePGFailing(t *testing.T, conn *pgx.Conn, event, table, code string) func() {
	t.Helper()
	ctx := context.Background()
	q := fmt.Sprintf("CREATE TRIGGER sf_store_fail_t BEFORE %s ON %s FOR EACH STATEMENT EXECUTE FUNCTION sf_store_fail('%s')", event, table, code)
	if _, err := conn.Exec(ctx, q); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := conn.Exec(ctx, "DROP TRIGGER sf_store_fail_t ON "+table); err != nil {
			t.Fatal(err)
		}
	}
}

func storePGExec(t *testing.T, conn *pgx.Conn, q string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), q); err != nil {
		t.Fatal(err)
	}
}

func TestStorePGEdges(t *testing.T) {
	s, _ := storePGOpen(t)
	storeEdgeSuite(t, s)
}

func TestStorePGIdempotencyRestoreForms(t *testing.T) {
	s, _ := storePGOpen(t)
	storeIdemRestoreSuite(t, s)
}

// Migration failures (an unreachable database) are reported by NewPGStore, not hidden.
func TestStorePGOpenUnreachable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := NewPGStore(ctx, "postgres://sf:sf@127.0.0.1:1/sf?sslmode=disable&connect_timeout=2")
	if err == nil || !strings.Contains(err.Error(), "migrate") {
		t.Fatalf("want a migrate error, got %v", err)
	}
}

// Every operation of a closed store returns an error instead of hanging or panicking.
func TestStorePGClosedStoreErrors(t *testing.T) {
	s, _ := storePGOpen(t)
	ctx := context.Background()
	_ = s.Close()
	var out []map[string]any
	var one map[string]any
	_, listErr := s.List(ctx, KJob, "p", ListQuery{}, &out)
	_, evErr := s.ListEvents(ctx, "p", EventFilter{})
	_, purgeErr := s.PurgeEvents(ctx, "p", "s", []int64{1})
	_, leaseErr := s.AcquireLease(ctx, "l", "o", time.Minute)
	_, auditErr := s.ListAudit(ctx, "*", 0, 10)
	_, idemErr := s.ClaimIdempotency(ctx, "s", "k", "h", "j")
	_, anchorsErr := s.ListAuditAnchors(ctx)
	_, redactErr := s.RedactAudit(ctx, []int64{1})
	_, delIdemErr := s.DeleteIdempotency(ctx, []string{"j"})
	_, outboxErr := s.ReadOutbox(ctx, "c", 10)
	_, pruneOutboxErr := s.PruneOutbox(ctx, time.Now())
	_, _, headErr := s.AuditHead(ctx)
	for name, err := range map[string]error{
		"get":               s.Get(ctx, KJob, "p", "x", &one),
		"list":              listErr,
		"delete":            s.Delete(ctx, KJob, "p", "x"),
		"list events":       evErr,
		"purge events":      purgeErr,
		"acquire lease":     leaseErr,
		"list audit":        auditErr,
		"claim idempotency": idemErr,
		"list anchors":      anchorsErr,
		"redact audit":      redactErr,
		"delete idem":       delIdemErr,
		"read outbox":       outboxErr,
		"prune outbox":      pruneOutboxErr,
		"audit head":        headErr,
		"backup":            s.Backup(ctx, &bytes.Buffer{}),
		"ping":              s.Ping(ctx),
	} {
		if err == nil {
			t.Errorf("%s on a closed store must fail", name)
		}
	}
}

// A statement that fails inside a write transaction aborts the whole write and is returned
// to the caller; a unique violation is reported as ErrConflict.
func TestStorePGStatementFailuresAbortWrites(t *testing.T) {
	s, conn := storePGOpen(t)
	ctx := context.Background()
	if err := s.Put(ctx, KJob, "p", "j1", map[string]string{"id": "j1", "state": "QUEUED"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, "p", []domain.LedgerEvent{storeLedgerEvent("E1", "1")}); err != nil {
		t.Fatal(err)
	}
	a1, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "b", Detail: []byte(`{"k":1}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimIdempotency(ctx, "p|job|u", "k", "h", "j1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, KJob, GlobalProject, "jo", map[string]any{"id": "jo", "project_id": "p", "state": "QUEUED"}); err != nil {
		t.Fatal(err)
	}
	if evs, err := s.ReadOutbox(ctx, "c", 10); err != nil || len(evs) == 0 {
		t.Fatalf("outbox: %v %v", evs, err)
	} else if err := s.AckOutbox(ctx, "c", evs[len(evs)-1].ID); err != nil {
		t.Fatal(err)
	}

	type step struct {
		name, event, table, code string
		op                       func() error
		conflict                 bool
	}
	var j map[string]any
	steps := []step{
		{"put", "INSERT", "objects", "P0001", func() error { return s.Put(ctx, KJob, "p", "j2", map[string]string{"id": "j2"}) }, false},
		{"update unique", "UPDATE", "objects", "23505", func() error {
			return s.Update(ctx, KJob, "p", "j1", &j, func() error { j["state"] = "RUNNING"; return nil })
		}, true},
		{"delete project", "DELETE", "objects", "P0001", func() error { return s.DeleteProject(ctx, "p") }, false},
		{"append events", "INSERT", "events", "P0001", func() error {
			_, err := s.AppendEvents(ctx, "p", []domain.LedgerEvent{storeLedgerEvent("E2", "2")})
			return err
		}, false},
		{"purge events", "DELETE", "events", "P0001", func() error { _, err := s.PurgeEvents(ctx, "p", "wms", []int64{1}); return err }, false},
		{"claim idempotency", "INSERT", "idempotency", "P0001", func() error { _, err := s.ClaimIdempotency(ctx, "p|job|u", "k2", "h", "j2"); return err }, false},
		{"delete idempotency", "DELETE", "idempotency", "P0001", func() error { _, err := s.DeleteIdempotency(ctx, []string{"j1"}); return err }, false},
		{"acquire lease", "INSERT", "leases", "P0001", func() error { _, err := s.AcquireLease(ctx, "l", "o", time.Minute); return err }, false},
		{"redact audit", "UPDATE", "audit_events", "P0001", func() error { _, err := s.RedactAudit(ctx, []int64{2}); return err }, false},
		{"prune outbox", "DELETE", "outbox", "P0001", func() error { _, err := s.PruneOutbox(ctx, time.Now().Add(time.Hour)); return err }, false},
		{"prune audit events", "DELETE", "audit_events", "P0001", func() error {
			_, err := s.PruneAudit(ctx, AuditCheckpoint{Seq: a1.Seq, Hash: a1.Hash})
			return err
		}, false},
		{"prune audit anchors", "DELETE", "audit_anchors", "P0001", func() error {
			_, err := s.PruneAudit(ctx, AuditCheckpoint{Seq: a1.Seq, Hash: a1.Hash})
			return err
		}, false},
	}
	for _, st := range steps {
		drop := storePGFailing(t, conn, st.event, st.table, st.code)
		err := st.op()
		drop()
		if err == nil {
			t.Errorf("%s: injected failure was not returned", st.name)
			continue
		}
		if st.conflict != errors.Is(err, ErrConflict) {
			t.Errorf("%s: conflict=%v, got %v", st.name, st.conflict, err)
		}
	}
	// Nothing of the failed writes is visible.
	var list []map[string]any
	if _, err := s.List(ctx, KJob, "p", ListQuery{}, &list); err != nil || len(list) != 1 || list[0]["state"] != "QUEUED" {
		t.Fatalf("objects after failed writes: %v %v", list, err)
	}
	if evs, _ := s.ListEvents(ctx, "p", EventFilter{}); len(evs) != 1 {
		t.Fatalf("events after failed writes: %d", len(evs))
	}
	if all, _ := s.ListAudit(ctx, "*", 0, 10); len(all) != 2 || all[1].Redacted {
		t.Fatalf("audit after failed writes: %+v", all)
	}
}

// A restore runs in one transaction: a failure while clearing or loading any table leaves
// the previous contents in place.
func TestStorePGRestoreFailureKeepsState(t *testing.T) {
	s, conn := storePGOpen(t)
	ctx := context.Background()
	if err := s.Put(ctx, KJob, "p", "j1", map[string]string{"id": "j1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, "p", []domain.LedgerEvent{storeLedgerEvent("E1", "1")}); err != nil {
		t.Fatal(err)
	}
	var evs []domain.AuditEvent
	for _, a := range []string{"a", "b", "c"} {
		e, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: a})
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	if _, err := s.ClaimIdempotency(ctx, "p|job|u", "k", "h", "j1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PruneAudit(ctx, AuditCheckpoint{Seq: evs[0].Seq, Hash: evs[0].Hash}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendAuditAnchor(ctx, AuditAnchor{Seq: evs[2].Seq, Hash: evs[2].Hash, Reason: "on_demand"}); err != nil {
		t.Fatal(err)
	}
	var backup bytes.Buffer
	if err := s.Backup(ctx, &backup); err != nil {
		t.Fatal(err)
	}
	vctx := WithAnchorVerifier(WithCheckpointVerifier(ctx, func(AuditCheckpoint) error { return nil }), func(AuditAnchor) error { return nil })
	if err := s.Put(ctx, KJob, "p", "after", map[string]string{"id": "after"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ event, table string }{
		{"DELETE", "objects"}, {"INSERT", "objects"}, {"INSERT", "events"}, {"INSERT", "audit_events"},
		{"INSERT", "idempotency"}, {"INSERT", "audit_checkpoint"}, {"INSERT", "audit_anchors"},
	} {
		drop := storePGFailing(t, conn, c.event, c.table, "P0001")
		err := s.Restore(vctx, bytes.NewReader(backup.Bytes()))
		drop()
		if err == nil || !strings.Contains(err.Error(), "injected store failure") {
			t.Fatalf("%s %s: want the injected failure, got %v", c.event, c.table, err)
		}
		var o map[string]any
		if err := s.Get(ctx, KJob, "p", "after", &o); err != nil {
			t.Fatalf("%s %s: failed restore changed the store: %v", c.event, c.table, err)
		}
	}
	if err := s.Restore(vctx, bytes.NewReader(backup.Bytes())); err != nil {
		t.Fatalf("restore without failures: %v", err)
	}
	var o map[string]any
	if err := s.Get(ctx, KJob, "p", "after", &o); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restore must return to the backup state, got %v", err)
	}
}

// A stored audit checkpoint or anchor that does not decode is an error for every operation
// that depends on it, never silently treated as "no checkpoint".
func TestStorePGCorruptAuditMetadata(t *testing.T) {
	s, conn := storePGOpen(t)
	ctx := context.Background()
	storePGExec(t, conn, `INSERT INTO audit_checkpoint(id, doc) VALUES (1, '[1]')`)
	if _, err := s.AuditCheckpoint(ctx); err == nil {
		t.Error("audit checkpoint: corrupt document must fail")
	}
	if _, _, err := s.AuditHead(ctx); err == nil {
		t.Error("audit head of an empty chain reads the checkpoint and must fail")
	}
	if _, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "a"}); err == nil {
		t.Error("append audit after a pruned chain reads the checkpoint and must fail")
	}
	if _, err := s.PruneAudit(ctx, AuditCheckpoint{Seq: 1, Hash: "x"}); err == nil {
		t.Error("prune audit must fail")
	}
	if err := s.AppendAuditAnchor(ctx, AuditAnchor{Seq: 1, Hash: "x"}); err == nil {
		t.Error("append anchor must fail")
	}
	if err := s.Backup(ctx, &bytes.Buffer{}); err == nil {
		t.Error("backup must fail")
	}
	storePGExec(t, conn, `DELETE FROM audit_checkpoint`)
	a, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "a"})
	if err != nil {
		t.Fatal(err)
	}
	storePGExec(t, conn, fmt.Sprintf(`INSERT INTO audit_anchors(seq, doc) VALUES (%d, '[1]')`, a.Seq))
	if _, err := s.ListAuditAnchors(ctx); err == nil {
		t.Error("list anchors: corrupt document must fail")
	}
}
