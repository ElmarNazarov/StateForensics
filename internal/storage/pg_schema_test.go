package storage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// freshPGDatabase creates an empty database next to SF_TEST_PG_DSN and returns its DSN.
func freshPGDatabase(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("SF_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("SF_TEST_PG_DSN not set (run `just go-test-pg`)")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("sf_rehearsal_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = admin.Close(context.Background())
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// TestPGMigrationRehearsal (§17.4 migration rehearsal): a database at schema version 1 with
// data written by the previous release is upgraded to the current schema; the typed views
// and the crosswalk table are backfilled, the integrity constraints hold at the database
// level, the store works on the upgraded data (the audit chain continues across hash
// versions), and a down migration returns to version 1 without touching the documents,
// after which the upgrade can be applied again.
func TestPGMigrationRehearsal(t *testing.T) {
	dsn := freshPGDatabase(t)
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	goose.SetBaseFS(migrations)
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpToContext(ctx, db, "migrations", 1); err != nil {
		t.Fatal(err)
	}
	// Data as the version-1 release wrote it (raw rows; the new store code is not used).
	doc := func(v any) []byte { b, _ := json.Marshal(v); return b }
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rows := []struct {
		kind, project, id string
		doc               any
	}{
		{KProject, "p1", "p1", domain.Project{ID: "p1", Name: "legacy", CreatedAt: t0, CreatedBy: "alice", Retention: domain.DefaultRetention()}},
		{KMembership, "p1", "p1:alice", domain.Membership{ProjectID: "p1", Subject: "alice", Role: domain.RoleOwner, CreatedAt: t0}},
		{KSource, "p1", "src1", domain.Source{ID: "src1", ProjectID: "p1", Spec: domain.SourceSpec{SourceID: "erp", Adapter: "csv-v1", SchemaVersion: "erp-v1"}, State: "STREAMING", Approved: true, CreatedAt: t0, UpdatedAt: t0}},
		{KCheckpoint, "p1", "src1/p0", domain.Checkpoint{ID: "src1/p0", SourceID: "src1", Partition: "p0", Cursor: "42", Seq: 3, CommittedAt: t0}},
		{KCrosswalk, "p1", "xw1", domain.CrosswalkRevision{ID: "xw1", ProjectID: "p1", Revision: 1, Entries: []domain.CrosswalkEntry{
			{Source: "erp", Namespace: "o", ExternalID: "1", LogicalID: "order:A", Status: "approved", ValidTo: "2026-06-01"},
			{Source: "erp", Namespace: "o", ExternalID: "1", LogicalID: "order:B", Status: "approved", ValidFrom: "2026-06-01"}}}},
		{KFinding, "p1", "f1", domain.FindingRecord{ID: "f1", ProjectID: "p1", ReconciliationID: "r1", Category: "CONFIRMED_MISMATCH", LogicalID: "order:A", RuleID: "qty", Signature: "sig-1", CreatedAt: t0}},
		{KFinding, "p1", "f2", domain.FindingRecord{ID: "f2", ProjectID: "p1", ReconciliationID: "r2", Category: "CONFIRMED_MISMATCH", LogicalID: "order:A", RuleID: "qty", Signature: "sig-1", CreatedAt: t0.Add(time.Hour)}},
		{KApproval, "p1", "ap1", domain.Approval{ID: "ap1", ProjectID: "p1", SubjectKind: "plan", SubjectID: "pl1", Reviewer: "bob", Decision: "approve", Scope: "lab_rehearsal", ExpiresAt: t0.Add(24 * time.Hour), CreatedAt: t0}},
		{KSchedule, "p1", "sc1", domain.Schedule{ID: "sc1", ProjectID: "p1", RuleSetID: "rs1", IntervalSeconds: 3600, BudgetRuns: 5, NextRun: t0}},
		{KJob, GlobalProject, "j1", domain.Job{ID: "j1", ProjectID: "p1", Kind: "reconcile", State: "SUCCEEDED", CreatedAt: t0, UpdatedAt: t0}},
	}
	for _, r := range rows {
		if _, err := db.ExecContext(ctx, `INSERT INTO objects(kind, project_id, id, doc) VALUES ($1,$2,$3,$4)`, r.kind, r.project, r.id, doc(r.doc)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO leases(name, owner, expires) VALUES ('job:j1', 'w1', now() + interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	legacy := domain.AuditEvent{Seq: 1, ProjectID: "p1", Actor: "alice", Action: "project.create", Object: "p1", Detail: json.RawMessage(`{"name":"legacy"}`), Time: t0}
	legacy.Hash = AuditHash("", legacy) // version-1 hash: over the detail, no digest
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_events(seq, project_id, doc, hash) VALUES (1, 'p1', $1, $2)`, doc(legacy), legacy.Hash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `SELECT setval('audit_events_seq_seq', 1)`); err != nil {
		t.Fatal(err)
	}

	// Upgrade.
	if err := Migrate(ctx, dsn); err != nil {
		t.Fatalf("upgrade from version 1: %v", err)
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	want := map[string]int{
		"SELECT count(*) FROM projects WHERE legal_hold = false AND audit_days = 90":              1,
		"SELECT count(*) FROM memberships WHERE role = 'owner'":                                   1,
		"SELECT count(*) FROM source_connections WHERE source_id = 'erp' AND approved":            1,
		"SELECT count(*) FROM schema_versions WHERE schema_version = 'erp-v1'":                    1,
		"SELECT count(*) FROM checkpoints WHERE cursor = '42' AND seq = 3":                        1,
		"SELECT count(*) FROM findings":                                                           2,
		"SELECT count(*) FROM finding_occurrences WHERE signature = 'sig-1'":                      2,
		"SELECT count(*) FROM approvals WHERE decision = 'approve'":                               1,
		"SELECT count(*) FROM schedules WHERE interval_seconds = 3600":                            1,
		"SELECT count(*) FROM jobs WHERE project_id = 'p1' AND state = 'SUCCEEDED'":               1,
		"SELECT count(*) FROM worker_leases WHERE owner = 'w1'":                                   1,
		"SELECT count(*) FROM crosswalk_entries WHERE project_id = 'p1' AND validity IS NOT NULL": 2,
		"SELECT count(*) FROM audit_events WHERE action = 'project.create' AND actor = 'alice'":   1,
		"SELECT count(*) FROM outbox":                                                             0,
	}
	for q, n := range want {
		if got := count(q); got != n {
			t.Errorf("%s = %d, want %d", q, got, n)
		}
	}

	// Integrity constraints at the database level, bypassing the store.
	conflict := domain.CrosswalkRevision{ID: "xw2", ProjectID: "p1", Revision: 2, Entries: []domain.CrosswalkEntry{
		{Source: "erp", Namespace: "o", ExternalID: "7", LogicalID: "order:X", Status: "approved"},
		{Source: "erp", Namespace: "o", ExternalID: "7", LogicalID: "order:Y", Status: "approved", ValidFrom: "2026-01-01T00:00:00Z"}}}
	if _, err := db.ExecContext(ctx, `INSERT INTO objects(kind, project_id, id, doc) VALUES ('crosswalk','p1','xw2',$1)`, doc(conflict)); pgCode(err) != "23P01" {
		t.Fatalf("overlapping approved crosswalk key must violate the exclusion constraint, got %v", err)
	}
	ev := `INSERT INTO events(project_id, source, partition, "offset", event_id, content_digest, digest, entity_type, observed_time, batch_id, doc)
		VALUES ('p1','erp','p0',$1,$2,'c','d','order','2026-12-01T10:00:00Z','b','{}')`
	if _, err := db.ExecContext(ctx, ev, "1", "E1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, ev, "2", "E1"); pgCode(err) != "23505" {
		t.Fatalf("duplicate source event_id must violate the unique index, got %v", err)
	}
	if _, err := db.ExecContext(ctx, ev, "1", "E2"); pgCode(err) != "23505" {
		t.Fatalf("duplicate source partition offset must violate the unique index, got %v", err)
	}

	// The store works on the upgraded data; the audit chain continues across hash versions.
	st, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var pr domain.Project
	if err := st.Get(ctx, KProject, "p1", "p1", &pr); err != nil || pr.Name != "legacy" {
		t.Fatalf("read upgraded project: %+v %v", pr, err)
	}
	if _, err := st.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p1", Actor: "alice", Action: "retention.update", Detail: json.RawMessage(`{"a":1}`)}); err != nil {
		t.Fatal(err)
	}
	trail, _ := st.ListAudit(ctx, "*", 0, 100)
	if err := VerifyAuditChain(trail); err != nil || len(trail) != 2 {
		t.Fatalf("mixed-version audit chain after upgrade: %d events, %v", len(trail), err)
	}
	st.Close()

	// Down to version 1: typed objects go, documents stay; then up again.
	if err := goose.DownToContext(ctx, db, "migrations", 1); err != nil {
		t.Fatalf("down migration: %v", err)
	}
	var reg sql.NullString
	for _, rel := range []string{"projects", "crosswalk_entries", "outbox", "audit_checkpoint", "worker_leases"} {
		if err := db.QueryRowContext(ctx, `SELECT to_regclass($1)::text`, rel).Scan(&reg); err != nil || reg.Valid {
			t.Fatalf("%s survived the down migration (%v)", rel, err)
		}
	}
	if n := count("SELECT count(*) FROM objects"); n != len(rows) {
		t.Fatalf("down migration changed the documents: %d", n)
	}
	if n := count("SELECT count(*) FROM audit_events"); n != 2 {
		t.Fatalf("down migration changed the audit trail: %d", n)
	}
	if err := Migrate(ctx, dsn); err != nil {
		t.Fatalf("re-upgrade: %v", err)
	}
	if n := count("SELECT count(*) FROM crosswalk_entries"); n != 2 {
		t.Fatalf("crosswalk entries after re-upgrade: %d", n)
	}
	if n := count("SELECT count(*) FROM findings"); n != 2 {
		t.Fatalf("findings view after re-upgrade: %d", n)
	}
}

// TestPGBackupReadsOneSnapshot: the PostgreSQL backup reads every table inside one
// REPEATABLE READ transaction, so rows committed while it streams are not mixed in. Writers
// commit after the objects table was streamed and before the ledger and audit tables are
// read; the backup still contains exactly the state at its start.
func TestPGBackupReadsOneSnapshot(t *testing.T) {
	dsn := freshPGDatabase(t)
	ctx := context.Background()
	st, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i := 0; i < 3; i++ {
		if err := st.Put(ctx, KProject, fmt.Sprintf("p%d", i), fmt.Sprintf("p%d", i), map[string]string{"id": fmt.Sprintf("p%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p0", Actor: "u", Action: "x"}); err != nil {
		t.Fatal(err)
	}
	backupStageHook = func(table string) {
		if table != "objects" {
			return
		}
		if err := st.Put(ctx, KProject, "late", "late", map[string]string{"id": "late"}); err != nil {
			t.Error(err)
		}
		if _, err := st.AppendAudit(ctx, domain.AuditEvent{ProjectID: "late", Actor: "u", Action: "late"}); err != nil {
			t.Error(err)
		}
		if _, err := st.AppendEvents(ctx, "late", []domain.LedgerEvent{{Source: "s", Partition: "0", Offset: "1", EventID: "e", ContentDigest: "c", Event: []byte(`{}`)}}); err != nil {
			t.Error(err)
		}
	}
	defer func() { backupStageHook = nil }()
	var buf bytes.Buffer
	if err := st.Backup(ctx, &buf); err != nil {
		t.Fatal(err)
	}
	var d backupDoc
	if err := json.Unmarshal(buf.Bytes(), &d); err != nil {
		t.Fatalf("backup is not one JSON document: %v", err)
	}
	if len(d.Objects) != 3 || len(d.Audit) != 1 || len(d.Events) != 0 {
		t.Fatalf("backup mixed in rows committed after its snapshot: %d objects, %d audit events, %d events", len(d.Objects), len(d.Audit), len(d.Events))
	}
	if all := allAudit(t, st); len(all) != 2 {
		t.Fatalf("the late writes must have committed: %d audit events", len(all))
	}
}
