package sources

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// Live read-only tests of the SQL snapshot connectors (T-04) against throwaway databases
// started by `just go-test-sql-live` (postgres:17-alpine, mysql:8.4). They skip when the admin DSN
// is absent and fail instead when SF_REQUIRE_LIVE_TESTS=1. All data is synthetic.

type staticSecret string

func (s staticSecret) Resolve(string) (string, error) { return string(s), nil }

// liveDSN returns the admin DSN named by env, or skips (fails under SF_REQUIRE_LIVE_TESTS=1).
func liveDSN(t *testing.T, env string) string {
	t.Helper()
	dsn := os.Getenv(env)
	if dsn == "" {
		if os.Getenv("SF_REQUIRE_LIVE_TESTS") == "1" {
			t.Fatalf("%s is not set and SF_REQUIRE_LIVE_TESTS=1: the live SQL tests must run (just go-test-sql-live)", env)
		}
		t.Skipf("%s not set (run: just go-test-sql-live)", env)
	}
	return dsn
}

func mustExec(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// liveConnector opens a SQL connector for the approved tables with the given role DSN.
func liveConnector(t *testing.T, adapter, dsn, host string) *sqlConnector {
	t.Helper()
	spec := domain.SourceSpec{SourceID: "erp", Adapter: adapter, SecretRef: "env://SF_SECRET_LIVE", SchemaVersion: "v1",
		Scope: domain.SourceScope{Tables: []string{"order_lines", "orders"}, EntityTypeMap: map[string]string{"order_lines": "order_line", "orders": "order"}},
		Keys:  map[string][]string{"order_line": {"order_no", "line"}, "order": {"order_no"}}}
	c, err := newSQLConnector(spec, Env{AllowHosts: []string{host}, Secrets: staticSecret(dsn), Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// readSnapshot reads a whole snapshot and returns entity type + order_no → status/qty text.
func readSnapshot(t *testing.T, c *sqlConnector) (map[string]string, Page) {
	t.Helper()
	pg, err := c.ReadPage(context.Background(), nil, 1000)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	out := map[string]string{}
	for _, r := range pg.Records {
		v := r.Fields["status"]
		if r.EntityType == "order_line" {
			v = r.Fields["qty"]
		}
		val := "<nil>"
		if v != nil {
			val = *v
		}
		out[r.EntityType+":"+*r.Fields["order_no"]] = val
	}
	return out, pg
}

type liveEngine struct {
	adapter   string
	admin     *sql.DB
	host      string
	ro, rw    string // role DSNs
	checksum  string // SQL returning a digest of both tables
	readOnly  func(error) bool
	writeStmt string
}

func setupPostgresLive(t *testing.T) liveEngine {
	adminDSN := liveDSN(t, "SF_TEST_SQL_PG_DSN")
	admin, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	mustExec(t, admin,
		"DROP TABLE IF EXISTS order_lines, orders",
		"CREATE TABLE orders (order_no text PRIMARY KEY, status text NOT NULL)",
		"CREATE TABLE order_lines (order_no text NOT NULL, line int NOT NULL, qty int, PRIMARY KEY (order_no, line))",
		"INSERT INTO orders VALUES ('O-1','APPROVED'),('O-2','DRAFT')",
		"INSERT INTO order_lines VALUES ('O-1',1,10),('O-1',2,3),('O-2',1,5)",
	)
	// Roles of an earlier run (DROP OWNED fails harmlessly when a role does not exist yet).
	_, _ = admin.Exec("DROP OWNED BY sf_live_ro")
	_, _ = admin.Exec("DROP OWNED BY sf_live_rw")
	mustExec(t, admin,
		"DROP ROLE IF EXISTS sf_live_ro",
		"DROP ROLE IF EXISTS sf_live_rw",
		"CREATE ROLE sf_live_ro LOGIN PASSWORD 'ro-test'",
		"CREATE ROLE sf_live_rw LOGIN PASSWORD 'rw-test'",
		"GRANT USAGE ON SCHEMA public TO sf_live_ro, sf_live_rw",
		"GRANT SELECT ON orders, order_lines TO sf_live_ro",
		"GRANT SELECT, INSERT, UPDATE, DELETE ON orders, order_lines TO sf_live_rw",
	)
	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	role := func(user, pass string) string {
		v := *u
		v.User = url.UserPassword(user, pass)
		return v.String()
	}
	return liveEngine{adapter: "postgres-snapshot-v1", admin: admin, host: u.Hostname(), ro: role("sf_live_ro", "ro-test"), rw: role("sf_live_rw", "rw-test"),
		checksum: "SELECT md5((SELECT string_agg(order_no||':'||status, ',' ORDER BY order_no) FROM orders) || '|' || (SELECT string_agg(order_no||':'||line||':'||coalesce(qty::text,''), ',' ORDER BY order_no, line) FROM order_lines))",
		readOnly: func(err error) bool {
			var pe *pgconn.PgError
			return errors.As(err, &pe) && pe.Code == "25006" // read_only_sql_transaction
		},
		writeStmt: "UPDATE order_lines SET qty = qty + 1"}
}

func setupMySQLLive(t *testing.T) liveEngine {
	adminDSN := liveDSN(t, "SF_TEST_SQL_MYSQL_DSN")
	admin, err := sql.Open("mysql", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	mustExec(t, admin,
		"DROP TABLE IF EXISTS order_lines, orders",
		"CREATE TABLE orders (order_no varchar(32) PRIMARY KEY, status varchar(32) NOT NULL) ENGINE=InnoDB",
		"CREATE TABLE order_lines (order_no varchar(32) NOT NULL, line int NOT NULL, qty int, PRIMARY KEY (order_no, line)) ENGINE=InnoDB",
		"INSERT INTO orders VALUES ('O-1','APPROVED'),('O-2','DRAFT')",
		"INSERT INTO order_lines VALUES ('O-1',1,10),('O-1',2,3),('O-2',1,5)",
		"DROP USER IF EXISTS 'sf_live_ro'@'%'", "DROP USER IF EXISTS 'sf_live_rw'@'%'",
		"CREATE USER 'sf_live_ro'@'%' IDENTIFIED BY 'ro-test'",
		"CREATE USER 'sf_live_rw'@'%' IDENTIFIED BY 'rw-test'",
		"GRANT SELECT ON erp.* TO 'sf_live_ro'@'%'",
		"GRANT SELECT, INSERT, UPDATE, DELETE ON erp.* TO 'sf_live_rw'@'%'",
	)
	cfg, err := mysql.ParseDSN(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	role := func(user, pass string) string {
		c := cfg.Clone()
		c.User, c.Passwd = user, pass
		return c.FormatDSN()
	}
	host, _, _ := net.SplitHostPort(cfg.Addr)
	return liveEngine{adapter: "mysql-snapshot-v1", admin: admin, host: host, ro: role("sf_live_ro", "ro-test"), rw: role("sf_live_rw", "rw-test"),
		checksum: "SELECT md5(concat((SELECT group_concat(concat(order_no,':',status) ORDER BY order_no) FROM orders), '|', (SELECT group_concat(concat(order_no,':',line,':',coalesce(qty,'')) ORDER BY order_no, line) FROM order_lines)))",
		readOnly: func(err error) bool {
			var me *mysql.MySQLError
			return errors.As(err, &me) && me.Number == 1792 // ER_CANT_EXECUTE_IN_READ_ONLY_TRANSACTION
		},
		writeStmt: "UPDATE order_lines SET qty = qty + 1"}
}

func (e liveEngine) sum(t *testing.T) string {
	t.Helper()
	var s string
	if err := e.admin.QueryRow(e.checksum).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// runLiveReadOnly proves, for one engine: (1) a role that can write is refused by the
// least-privilege check; (2) a write inside the snapshot transaction fails because the
// transaction is READ ONLY (tested with the writer role and the check bypassed); (3) the
// snapshot is consistent: a write committed concurrently between two table reads is not seen;
// (4) the source data is unchanged by every read.
func runLiveReadOnly(t *testing.T, e liveEngine) {
	before := e.sum(t)
	ctx := context.Background()

	// (1) Least privilege: the writer role is refused before any snapshot is read.
	w := liveConnector(t, e.adapter, e.rw, e.host)
	if _, err := w.Discover(ctx); err == nil || !strings.Contains(err.Error(), "write privileges") {
		t.Fatalf("validation with a writer role: %v", err)
	}
	if _, err := w.ReadPage(ctx, nil, 10); err == nil || !strings.Contains(err.Error(), "write privileges") {
		t.Fatalf("snapshot with a writer role: %v", err)
	}

	// The read-only role validates and profiles the approved tables.
	ro := liveConnector(t, e.adapter, e.ro, e.host)
	d, err := ro.Discover(ctx)
	if err != nil {
		t.Fatalf("validation with the read-only role: %v", err)
	}
	if d.RowCounts["order_lines"] != 3 || d.RowCounts["orders"] != 2 || len(d.Columns) != 5 || d.Columns[0].Type == "" || d.Privileges == "" {
		t.Fatalf("profile: counts=%v columns=%+v privileges=%q", d.RowCounts, d.Columns, d.Privileges)
	}

	// (2) READ ONLY: even a role that could write cannot write inside the snapshot.
	skipPrivilegeCheck = true
	var writeErr error
	snapshotHook = func(ctx context.Context, q sqlQueryer, stage string) error {
		if stage == "begin" {
			_, writeErr = q.ExecContext(ctx, e.writeStmt)
			return errors.New("stop after the write attempt")
		}
		return nil
	}
	_, _ = liveConnector(t, e.adapter, e.rw, e.host).ReadPage(ctx, nil, 10)
	skipPrivilegeCheck, snapshotHook = false, nil
	if writeErr == nil || !e.readOnly(writeErr) {
		t.Fatalf("write inside the snapshot transaction: %v (want a read-only transaction error)", writeErr)
	}
	if got := e.sum(t); got != before {
		t.Fatalf("source data changed by the write attempt: %s -> %s", before, got)
	}

	// A plain read-only snapshot leaves the data unchanged.
	got, pg := readSnapshot(t, liveConnector(t, e.adapter, e.ro, e.host))
	if len(got) != 4 || got["order:O-1"] != "APPROVED" || got["order_line:O-1"] == "" || pg.Boundary["read_only"] != "true" || pg.Completeness != "snapshot-boundary" {
		t.Fatalf("snapshot: %v boundary=%v", got, pg.Boundary)
	}
	if pg.Boundary["rows.order_lines"] != "3" || pg.Boundary["rows.orders"] != "2" || pg.Boundary["columns.orders"] == "" {
		t.Fatalf("snapshot boundary lacks the per-table profile: %v", pg.Boundary)
	}
	if e.adapter == "postgres-snapshot-v1" && pg.Boundary["pg_snapshot"] == "" {
		t.Fatalf("PostgreSQL snapshot boundary without pg_snapshot: %v", pg.Boundary)
	}
	if e.adapter == "mysql-snapshot-v1" && pg.Boundary["method"] != "consistent-snapshot" {
		t.Fatalf("MySQL snapshot boundary: %v", pg.Boundary)
	}
	if after := e.sum(t); after != before {
		t.Fatalf("source data changed by a read-only snapshot: %s -> %s", before, after)
	}

	// (3) Consistent boundary: commit a change to orders after order_lines was read.
	snapshotHook = func(ctx context.Context, _ sqlQueryer, stage string) error {
		if stage == "table:order_lines" {
			mustExec(t, e.admin, "UPDATE orders SET status = 'CHANGED' WHERE order_no = 'O-1'", "INSERT INTO orders VALUES ('O-9','NEW')")
		}
		return nil
	}
	got, _ = readSnapshot(t, liveConnector(t, e.adapter, e.ro, e.host))
	snapshotHook = nil
	if got["order:O-1"] != "APPROVED" || got["order:O-9"] != "" {
		t.Fatalf("snapshot saw a change committed after it started: %v", got)
	}
	got, _ = readSnapshot(t, liveConnector(t, e.adapter, e.ro, e.host))
	if got["order:O-1"] != "CHANGED" || got["order:O-9"] != "NEW" {
		t.Fatalf("a later snapshot must see the committed change: %v", got)
	}
}

func TestSQLLivePostgresReadOnlySnapshot(t *testing.T) {
	t.Cleanup(func() { skipPrivilegeCheck, snapshotHook = false, nil })
	runLiveReadOnly(t, setupPostgresLive(t))
}

func TestSQLLiveMySQLReadOnlySnapshot(t *testing.T) {
	t.Cleanup(func() { skipPrivilegeCheck, snapshotHook = false, nil })
	runLiveReadOnly(t, setupMySQLLive(t))
}
