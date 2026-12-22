package recovery_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver for goose
	"github.com/pressly/goose/v3"

	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/tests/internal/harness"
)

// SF-FR-38 / §17.4 migration rehearsal at deployment level: a deployment runs scenario S1 on
// PostgreSQL; the database is then taken back to the earliest supported schema (version 1)
// with the shipped down migrations, as a store written by the previous release; a new
// deployment opens it (start-up migrations upgrade it to the current schema) on the same
// data directory. Everything S1 produced is intact and usable through the API: the finding
// and plan read back unchanged, the stored bundle replays and verifies, the audit trail
// verifies end to end and grows, and re-running the reconciliation over the upgraded ledger
// yields the same digest and categories as before the upgrade.
func TestPGUpgradeFromPreviousSchemaKeepsDeploymentData(t *testing.T) {
	dsn := harness.FreshPG(t, "upgrade")
	ctx := context.Background()
	st, err := storage.NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	w := harness.Open(t, harness.Options{Store: st, Dir: dir})
	alice, bob, carol := w.Client(t, "alice"), w.Client(t, "bob"), w.Client(t, "carol")
	a := w.RunS1(t, alice, bob, carol, "bob", "carol")
	p := "/v1/projects/" + a.Project
	finding := alice.Do("GET", p+"/findings/"+a.Finding, nil, 200)
	plan := alice.Do("GET", p+"/recovery-plans/"+a.Plan, nil, 200)
	rec := alice.Do("GET", p+"/reconciliations/"+a.Reconciliation, nil, 200)
	auditBefore := len(harness.Items(alice.Do("GET", p+"/audit?limit=1000", nil, 200)))
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Back to the earliest supported schema.
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	goose.SetBaseFS(os.DirFS(filepath.Join(harness.RepoRoot(t), "internal", "storage", "migrations")))
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownToContext(ctx, db, ".", 1); err != nil {
		t.Fatalf("down to schema 1: %v", err)
	}
	if v, err := goose.GetDBVersionContext(ctx, db); err != nil || v != 1 {
		t.Fatalf("schema after down migration: %d %v", v, err)
	}
	_ = db.Close()
	goose.SetBaseFS(nil)

	// A deployment of this release opens the old store.
	st2, err := storage.NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open and migrate the previous schema: %v", err)
	}
	defer st2.Close()
	info, err := st2.Info(ctx)
	if err != nil || info.SchemaVersion != storage.ExpectedSchemaVersion() {
		t.Fatalf("schema after upgrade: %+v %v (want %d)", info, err, storage.ExpectedSchemaVersion())
	}
	w2 := harness.Open(t, harness.Options{Store: st2, Dir: dir})
	alice2, bob2 := harness.Client{T: t, Base: w2.URL, Token: alice.Token}, harness.Client{T: t, Base: w2.URL, Token: bob.Token}
	for name, pair := range map[string][2]map[string]any{
		"finding": {finding, alice2.Do("GET", p+"/findings/"+a.Finding, nil, 200)},
		"plan":    {plan, alice2.Do("GET", p+"/recovery-plans/"+a.Plan, nil, 200)},
	} {
		for _, k := range []string{"id", "category", "state", "revision", "signature", "finding_ids", "candidates"} {
			if fmt.Sprint(pair[0][k]) != fmt.Sprint(pair[1][k]) {
				t.Errorf("%s.%s changed by the upgrade: %v -> %v", name, k, pair[0][k], pair[1][k])
			}
		}
	}
	replay := alice2.Do("POST", p+"/bundles/"+a.Bundles[0]+"/replay", nil, 200)
	if replay["valid"] != true || replay["trusted"] != true || replay["finding_reproduced"] != true {
		t.Fatalf("stored bundle does not replay after the upgrade: %v", replay)
	}
	if err := w2.Svc.VerifyAuditTrail(ctx); err != nil {
		t.Fatalf("audit trail after the upgrade: %v", err)
	}
	job := alice2.Do("POST", p+"/reconciliations", map[string]any{"ruleset_id": a.RuleSet, "cutoff": harness.Cutoff}, 202)
	res, _ := job["result"].(map[string]any)
	rec2 := alice2.Do("GET", p+"/reconciliations/"+fmt.Sprint(res["reconciliation_id"]), nil, 200)
	if rec2["digest"] != rec["digest"] || fmt.Sprint(rec2["summary"]) != fmt.Sprint(rec["summary"]) {
		t.Fatalf("reconciliation over the upgraded ledger differs:\nbefore %v %v\nafter  %v %v", rec["digest"], rec["summary"], rec2["digest"], rec2["summary"])
	}
	bob2.Do("GET", p+"/findings/"+a.Finding, nil, 200)
	if after := len(harness.Items(alice2.Do("GET", p+"/audit?limit=1000", nil, 200))); after <= auditBefore {
		t.Fatalf("audit did not continue after the upgrade: %d -> %d", auditBefore, after)
	}
}
