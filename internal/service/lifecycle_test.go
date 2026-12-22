package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// setRetention changes a project's retention directly in the store (test setup).
func setRetention(t *testing.T, svc *service.Service, project string, f func(*domain.Retention)) {
	t.Helper()
	var pr domain.Project
	if err := svc.Store.Update(context.Background(), storage.KProject, project, project, &pr, func() error { f(&pr.Retention); return nil }); err != nil {
		t.Fatal(err)
	}
}

func appendAudit(t *testing.T, svc *service.Service, project, action string, at time.Time) domain.AuditEvent {
	t.Helper()
	e, err := svc.Store.AppendAudit(context.Background(), domain.AuditEvent{ProjectID: project, Actor: "alice", Action: action,
		Detail: json.RawMessage(`{"note":"synthetic ` + action + `","n":1}`), Time: at})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func auditBySeq(t *testing.T, svc *service.Service) map[int64]domain.AuditEvent {
	t.Helper()
	all, err := svc.Store.ListAudit(context.Background(), "*", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]domain.AuditEvent{}
	for _, e := range all {
		out[e.Seq] = e
	}
	return out
}

// checkAuditRetention runs the audit retention scenario on svc (§17.3, SF-FR-38): expired
// events at the head of the chain are pruned behind a checkpoint signed with the deployment
// key, an expired event behind a legal-held one is redacted to its digest, unexpired events
// keep their detail, the trail verifies from the checkpoint, a backup of the pruned trail
// restores, and a backup with a forged checkpoint is refused.
func checkAuditRetention(t *testing.T, svc *service.Service) {
	t.Helper()
	ctx := context.Background()
	alice := as("alice")
	svc.Cfg.AuditDays = 30 // deployment-wide events
	day0 := svc.Now()
	a := m(svc.CreateProject(alice, service.CreateProject{Name: "audit-retention"}))
	setRetention(t, svc, a.ID, func(r *domain.Retention) { r.AuditDays = 30 })
	appendAudit(t, svc, a.ID, "test.early", day0)
	held := m(svc.CreateProject(alice, service.CreateProject{Name: "held"}))
	setRetention(t, svc, held.ID, func(r *domain.Retention) { r.AuditDays = 30; r.LegalHold = true })
	var firstHeld int64
	for _, e := range auditBySeq(t, svc) {
		if e.ProjectID == held.ID && (firstHeld == 0 || e.Seq < firstHeld) {
			firstHeld = e.Seq
		}
	}
	heldEv := appendAudit(t, svc, held.ID, "test.held", day0)
	behind := appendAudit(t, svc, a.ID, "test.behind-held", day0)
	svc.Now = func() time.Time { return day0.Add(40 * 24 * time.Hour) }
	fresh := appendAudit(t, svc, a.ID, "test.fresh", svc.Now())

	out := svc.PurgeExpired(as("system"))
	cp, err := svc.Store.AuditCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cp.Seq != firstHeld-1 || out["audit_pruned"] == 0 || cp.Pruned != int64(out["audit_pruned"]) {
		t.Fatalf("prune must stop before the first legal-held event %d: checkpoint %+v, counts %v", firstHeld, cp, out)
	}
	if cp.KeyID == "" || cp.Signature == "" {
		t.Fatalf("checkpoint not signed: %+v", cp)
	}
	if err := svc.VerifyAuditCheckpoint(ctx, cp); err != nil {
		t.Fatalf("checkpoint signature: %v", err)
	}
	ev := auditBySeq(t, svc)
	if got := ev[heldEv.Seq]; got.Redacted || len(got.Detail) == 0 {
		t.Fatalf("legal hold must keep the event and its detail: %+v", got)
	}
	if got := ev[behind.Seq]; !got.Redacted || len(got.Detail) != 0 || got.DetailDigest != behind.DetailDigest {
		t.Fatalf("expired event behind a held one must be redacted to its digest: %+v", got)
	}
	if out["audit_redacted"] < 1 {
		t.Fatalf("redaction not counted: %v", out)
	}
	if got := ev[fresh.Seq]; got.Redacted || len(got.Detail) == 0 {
		t.Fatalf("unexpired event must keep its detail: %+v", got)
	}
	if err := svc.VerifyAuditTrail(ctx); err != nil {
		t.Fatalf("trail after prune and redaction: %v", err)
	}
	// A second pass changes nothing.
	again := svc.PurgeExpired(as("system"))
	if again["audit_pruned"] != 0 || again["audit_redacted"] != 0 {
		t.Fatalf("second pass: %v", again)
	}

	// Backups of a pruned trail restore; a forged checkpoint is refused.
	var buf bytes.Buffer
	if err := svc.Backup(admin(), &buf); err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	var bcp storage.AuditCheckpoint
	if err := json.Unmarshal(doc["audit_checkpoint"], &bcp); err != nil || bcp.Seq != cp.Seq {
		t.Fatalf("backup must carry the checkpoint: %s %v", doc["audit_checkpoint"], err)
	}
	forged := bcp
	forged.Pruned++ // claims a different history; the signature no longer covers it
	doc["audit_checkpoint"], _ = json.Marshal(forged)
	bad, _ := json.Marshal(doc)
	if err := svc.Restore(admin(), bytes.NewReader(bad)); code(err) != service.CodeInvalidInput {
		t.Fatalf("forged checkpoint: want %s, got %v", service.CodeInvalidInput, err)
	}
	if err := svc.Restore(admin(), bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("restore of a pruned trail: %v", err)
	}
	if err := svc.VerifyAuditTrail(ctx); err != nil {
		t.Fatalf("trail after restore: %v", err)
	}

	// Lifting the hold lets the next pass prune through the expired events.
	setRetention(t, svc, held.ID, func(r *domain.Retention) { r.LegalHold = false })
	if n := svc.PurgeExpired(as("system"))["audit_pruned"]; n == 0 {
		t.Fatal("after the hold is lifted the expired head must be pruned")
	}
	cp2, _ := svc.Store.AuditCheckpoint(ctx)
	if cp2.Seq < behind.Seq || cp2.Pruned <= cp.Pruned {
		t.Fatalf("checkpoint must advance past the formerly held events: %+v (was %+v)", cp2, cp)
	}
	if err := svc.VerifyAuditTrail(ctx); err != nil {
		t.Fatalf("trail after the second prune: %v", err)
	}
}

func TestAuditRetentionPrunesBehindSignedCheckpoint(t *testing.T) {
	checkAuditRetention(t, newSvc(t))
}

// TestScheduledBackupRotatesAndRestores (SF-FR-38, SF-NFR-18): scheduled backups copy the
// metadata snapshot and every CAS object, keep the newest BackupKeep backups, drop objects
// no kept backup needs, and a restore brings back metadata and evidence objects.
func TestScheduledBackupRotatesAndRestores(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	svc.Cfg.BackupDir = filepath.Join(t.TempDir(), "backups")
	svc.Cfg.BackupKeep = 2
	t0 := svc.Now()
	at := func(min int) { svc.Now = func() time.Time { return t0.Add(time.Duration(min) * time.Minute) } }
	objA := m(svc.CAS.Put(ctx, "sanitized", []byte("synthetic object a")))
	at(10)
	first := m(svc.ScheduledBackup(ctx))
	if first.Objects != 1 || first.Copied != 1 {
		t.Fatalf("first backup: %+v", first)
	}
	objB := m(svc.CAS.Put(ctx, "restricted", []byte("synthetic object b")))
	before := m(svc.CreateProject(as("alice"), service.CreateProject{Name: "in-backup"}))
	at(20)
	second := m(svc.ScheduledBackup(ctx))
	if second.Objects != 2 || second.Copied != 1 {
		t.Fatalf("second backup must copy only the new object: %+v", second)
	}
	if err := svc.CAS.Delete(ctx, "sanitized", objA); err != nil { // evidence expired
		t.Fatal(err)
	}
	at(30)
	third := m(svc.ScheduledBackup(ctx))
	names := m(service.ListScheduledBackups(svc.Cfg.BackupDir))
	if third.Removed != 1 || len(names) != 2 || names[1] != third.Path {
		t.Fatalf("rotation: %+v %v", third, names)
	}
	objPath := func(ns, d string) string { return filepath.Join(svc.Cfg.BackupDir, "cas", ns, d[len("sha256:"):]) }
	if _, err := os.Stat(objPath("sanitized", objA)); err != nil {
		t.Fatalf("object still listed by a kept backup was removed: %v", err)
	}
	at(40)
	m(svc.ScheduledBackup(ctx))
	if _, err := os.Stat(objPath("sanitized", objA)); !os.IsNotExist(err) {
		t.Fatalf("expired object must leave the backups with its last backup: %v", err)
	}
	latest := m(service.ListScheduledBackups(svc.Cfg.BackupDir))
	after := m(svc.CreateProject(as("alice"), service.CreateProject{Name: "after-backup"}))
	if err := svc.CAS.Delete(ctx, "restricted", objB); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RestoreScheduledBackup(as("alice"), latest[1]); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin restore: %v", err)
	}
	n, err := svc.RestoreScheduledBackup(admin(), latest[1])
	if err != nil || n != 1 {
		t.Fatalf("restore: %d %v", n, err)
	}
	if _, err := svc.CAS.Get(ctx, "restricted", objB); err != nil {
		t.Fatalf("evidence object not restored: %v", err)
	}
	var pr domain.Project
	if err := svc.Store.Get(ctx, storage.KProject, before.ID, before.ID, &pr); err != nil {
		t.Fatalf("project in the backup must be restored: %v", err)
	}
	if err := svc.Store.Get(ctx, storage.KProject, after.ID, after.ID, &pr); err == nil {
		t.Fatal("project created after the backup must be gone after the restore")
	}
	if err := svc.VerifyAuditTrail(ctx); err != nil {
		t.Fatal(err)
	}
}

// pgStore opens a migrated PostgreSQL store on a fresh database next to SF_TEST_PG_DSN.
func pgStore(t *testing.T) storage.Store {
	t.Helper()
	st, _ := pgStoreDSN(t)
	return st
}

// pgStoreDSN is pgStore that also returns the database URL (direct SQL in tests).
func pgStoreDSN(t *testing.T) (storage.Store, string) {
	t.Helper()
	dsn := os.Getenv("SF_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("SF_TEST_PG_DSN not set (run `just go-test-pg`)")
	}
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	ctx := context.Background()
	adm, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("sf_service_%d", time.Now().UnixNano())
	if _, err := adm.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	if err := storage.Migrate(ctx, u.String()); err != nil {
		t.Fatal(err)
	}
	st, err := storage.NewPGStore(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = st.Close()
		_, _ = adm.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = adm.Close(context.Background())
	})
	return st, u.String()
}

// TestPGAuditRewriteDetectedBySignedAnchor: on PostgreSQL, audit rows edited with SQL and
// re-hashed end to end (database write access, no key) are reported as tampered because the
// chain no longer matches the signed anchor (§11, SF-NFR-15).
func TestPGAuditRewriteDetectedBySignedAnchor(t *testing.T) {
	st, dsn := pgStoreDSN(t)
	seed, _ := testKeyPair(t)
	svc := svcWithKey(t, st, t.TempDir(), seed)
	checkAnchoredRewriteDetected(t, svc, func(forged []domain.AuditEvent) *service.Service {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		for _, e := range forged {
			b, _ := json.Marshal(e)
			if _, err := conn.Exec(ctx, `UPDATE audit_events SET doc = $1, hash = $2 WHERE seq = $3`, b, e.Hash, e.Seq); err != nil {
				t.Fatal(err)
			}
		}
		return svc
	})
}

// TestPGRetentionPurgeAndAuditChain runs ledger retention and audit retention on
// PostgreSQL (SF-FR-38): purge removes only superseded history, the canonical audit hash
// survives jsonb re-serialisation (the trail verifies after every step), and pruning,
// redaction, backup and restore of the audit trail work as on the file store.
func TestPGRetentionPurgeAndAuditChain(t *testing.T) {
	st := pgStore(t)
	w := setupOn(t, st, s1ERP, `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	w.svc.Now = func() time.Time { return fixed.Add(10 * 24 * time.Hour) }
	put(t, w.dir, "wms_reservations.jsonl", `{"event_id":"W-3","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-29T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.wms)
	w.svc.Now = func() time.Time { return fixed.Add(31 * 24 * time.Hour) }
	if n := w.svc.PurgeExpired(as("system"))["events"]; n != 1 {
		t.Fatalf("purge on PostgreSQL removed %d events, want only the superseded W-1", n)
	}
	if src := w.source(t, w.wms); src.HistoryPurgedUntil == "" {
		t.Fatal("purge must record history_purged_until")
	}
	w.reconcile(t, "")
	if w.lastCounts["CONFIRMED_MISMATCH"] != 0 || w.lastCounts["SOURCE_GAP"] != 0 {
		t.Fatalf("current-state reconcile after purge: %v", w.lastCounts)
	}
	if err := w.svc.VerifyAuditTrail(context.Background()); err != nil {
		t.Fatalf("canonical audit hash on PostgreSQL: %v", err)
	}
	setRetention(t, w.svc, w.project, func(r *domain.Retention) { r.AuditDays = 30 })
	checkAuditRetention(t, w.svc)
}

// TestPGScheduledBackupRestore: the scheduled backup of a PostgreSQL store restores.
func TestPGScheduledBackupRestore(t *testing.T) {
	svc := newSvcOn(t, "testdata/s1", pgStore(t))
	ctx := context.Background()
	svc.Cfg.BackupDir = filepath.Join(t.TempDir(), "backups")
	m(svc.CAS.Put(ctx, "sanitized", []byte("synthetic pg object")))
	keep := m(svc.CreateProject(as("alice"), service.CreateProject{Name: "kept"}))
	info := m(svc.ScheduledBackup(ctx))
	gone := m(svc.CreateProject(as("alice"), service.CreateProject{Name: "gone"}))
	if _, err := svc.RestoreScheduledBackup(admin(), info.Path); err != nil {
		t.Fatal(err)
	}
	var pr domain.Project
	if err := svc.Store.Get(ctx, storage.KProject, keep.ID, keep.ID, &pr); err != nil {
		t.Fatalf("restored project: %v", err)
	}
	if err := svc.Store.Get(ctx, storage.KProject, gone.ID, gone.ID, &pr); err == nil {
		t.Fatal("project created after the backup survived the restore")
	}
	if err := svc.VerifyAuditTrail(ctx); err != nil {
		t.Fatal(err)
	}
}
