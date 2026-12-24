package sources

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// An in-process database/sql driver scripted per test: it answers the read-only statements the
// SQL snapshot connector issues and records every statement and transaction option, so the
// tests can check that only SELECT/SHOW statements inside a READ ONLY transaction are sent
// (SF-NFR-13, T-04). It never touches a real database.

type srcCol struct {
	name, typ string
	nullable  *bool
}

type srcResult struct {
	cols   []srcCol
	rows   [][]driver.Value
	rowErr error // returned by Next after the rows (a read failure mid-result)
}

type srcScript struct {
	mu       sync.Mutex
	pingErr  error
	beginErr error
	handle   func(query string, args []driver.NamedValue) (*srcResult, error)
	stmts    []string
	txOpts   []driver.TxOptions
}

func (s *srcScript) log(q string) {
	s.mu.Lock()
	s.stmts = append(s.stmts, q)
	s.mu.Unlock()
}

func (s *srcScript) statements() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.stmts...)
}

var (
	srcScriptsMu sync.Mutex
	srcScripts   = map[string]*srcScript{}
	srcRegister  sync.Once
)

type srcDriver struct{}

func (srcDriver) Open(name string) (driver.Conn, error) {
	srcScriptsMu.Lock()
	s := srcScripts[name]
	srcScriptsMu.Unlock()
	if s == nil {
		return nil, fmt.Errorf("no script %q", name)
	}
	return &srcConn{s: s}, nil
}

type srcConn struct{ s *srcScript }

func (c *srcConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare not supported")
}
func (c *srcConn) Close() error { return nil }
func (c *srcConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *srcConn) BeginTx(_ context.Context, o driver.TxOptions) (driver.Tx, error) {
	c.s.mu.Lock()
	c.s.txOpts = append(c.s.txOpts, o)
	err := c.s.beginErr
	c.s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return srcTx{}, nil
}

func (c *srcConn) Ping(context.Context) error { return c.s.pingErr }

func (c *srcConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.s.log(q)
	r, err := c.s.handle(q, args)
	if err != nil {
		return nil, err
	}
	if r == nil {
		r = &srcResult{}
	}
	return &srcRows{r: r}, nil
}

func (c *srcConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.s.log(q)
	if _, err := c.s.handle(q, args); err != nil {
		return nil, err
	}
	return driver.RowsAffected(0), nil
}

type srcTx struct{}

func (srcTx) Commit() error   { return nil }
func (srcTx) Rollback() error { return nil }

type srcRows struct {
	r *srcResult
	i int
}

func (r *srcRows) Columns() []string {
	out := make([]string, len(r.r.cols))
	for i, c := range r.r.cols {
		out[i] = c.name
	}
	return out
}
func (r *srcRows) Close() error { return nil }
func (r *srcRows) Next(dest []driver.Value) error {
	if r.i >= len(r.r.rows) {
		if r.r.rowErr != nil {
			return r.r.rowErr
		}
		return io.EOF
	}
	copy(dest, r.r.rows[r.i])
	r.i++
	return nil
}
func (r *srcRows) ColumnTypeDatabaseTypeName(i int) string { return r.r.cols[i].typ }
func (r *srcRows) ColumnTypeNullable(i int) (bool, bool) {
	if n := r.r.cols[i].nullable; n != nil {
		return *n, true
	}
	return false, false
}

// srcOneValue is a single-column, single-row result.
func srcOneValue(name, typ string, v driver.Value) *srcResult {
	return &srcResult{cols: []srcCol{{name: name, typ: typ}}, rows: [][]driver.Value{{v}}}
}

// srcOrdersTable is the synthetic approved table: two rows, one NULL status.
func srcOrdersTable() *srcResult {
	yes, no := true, false
	return &srcResult{cols: []srcCol{{"order_no", "TEXT", &no}, {"status", "VARCHAR", &yes}, {"qty", "INT4", nil}},
		rows: [][]driver.Value{{"O-1", "OPEN", int64(2)}, {"O-2", nil, int64(5)}}}
}

// srcSQLConnector builds a connector for engine ("pgx" or "mysql") reading through the
// scripted driver; secret is the DSN the connector redacts from errors.
func srcSQLConnector(t *testing.T, engine, secret string, tables []string, s *srcScript) *sqlConnector {
	t.Helper()
	srcRegister.Do(func() { sql.Register("sf-src-scripted", srcDriver{}) })
	name := fmt.Sprintf("%s/%p", t.Name(), s)
	srcScriptsMu.Lock()
	srcScripts[name] = s
	srcScriptsMu.Unlock()
	db, err := sql.Open("sf-src-scripted", name)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	adapter := "postgres-snapshot-v1"
	if engine == "mysql" {
		adapter = "mysql-snapshot-v1"
	}
	spec := domain.SourceSpec{SourceID: "erp", Adapter: adapter, SchemaVersion: "v1",
		Scope: domain.SourceScope{Tables: tables, EntityTypeMap: map[string]string{"orders": "order", "erp.orders": "order"}},
		Keys:  map[string][]string{"order": {"order_no"}}}
	c := &sqlConnector{spec: spec, env: Env{Now: fixedNow}, db: db, driver: engine, secret: secret, tables: tables}
	t.Cleanup(func() {
		_ = c.Close()
		srcScriptsMu.Lock()
		delete(srcScripts, name)
		srcScriptsMu.Unlock()
	})
	return c
}

// srcPGHandler answers the PostgreSQL statements of a read-only role over the orders table.
func srcPGHandler(canWrite bool) func(string, []driver.NamedValue) (*srcResult, error) {
	return func(q string, _ []driver.NamedValue) (*srcResult, error) {
		switch {
		case strings.HasPrefix(q, "SELECT has_table_privilege"):
			return srcOneValue("p", "BOOL", canWrite), nil
		case strings.HasPrefix(q, "SELECT pg_current_snapshot()"):
			return srcOneValue("s", "TEXT", "100:105:101"), nil
		case strings.HasPrefix(q, "SELECT pg_current_wal_lsn()"):
			return srcOneValue("l", "TEXT", "0/16B3748"), nil
		case strings.HasPrefix(q, "SELECT count(*)"):
			return srcOneValue("count", "INT8", int64(2)), nil
		case strings.HasSuffix(q, "WHERE 1=0"):
			r := srcOrdersTable()
			r.rows = nil
			return r, nil
		case strings.HasPrefix(q, "SELECT * FROM "):
			return srcOrdersTable(), nil
		}
		return nil, fmt.Errorf("unexpected statement %q", q)
	}
}

// srcAssertReadOnly fails when any recorded statement could change data.
func srcAssertReadOnly(t *testing.T, s *srcScript) {
	t.Helper()
	for _, q := range s.statements() {
		u := strings.ToUpper(strings.TrimSpace(q))
		ok := false
		for _, p := range []string{"SELECT ", "SHOW GRANTS", "SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ", "START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY", "ROLLBACK"} {
			ok = ok || strings.HasPrefix(u, p)
		}
		if !ok {
			t.Errorf("non read-only statement sent to the source: %q", q)
		}
	}
}

// SF-FR-04 / SF-NFR-13: PostgreSQL discovery checks privileges per table, profiles columns
// (types, nullability) and exact row counts inside a READ ONLY transaction.
func TestSrcSQLPostgresDiscoverProfilesTables(t *testing.T) {
	s := &srcScript{handle: srcPGHandler(false)}
	c := srcSQLConnector(t, "pgx", "postgres://reader:pw-src@db.test/erp", []string{"public.orders"}, s)
	d, err := c.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d.RowCounts["public.orders"] != 2 || d.Sample != 2 || len(d.Columns) != 3 || strings.Join(d.Fields, ",") != "order_no,status,qty" {
		t.Fatalf("profile: %+v", d)
	}
	if c0 := d.Columns[0]; c0.Type != "text" || c0.Table != "public.orders" || c0.Nullable == nil || *c0.Nullable {
		t.Fatalf("column profile: %+v", c0)
	}
	if d.Columns[1].Nullable == nil || !*d.Columns[1].Nullable || d.Columns[2].Nullable != nil {
		t.Fatalf("nullability must be reported only when the driver knows it: %+v", d.Columns)
	}
	if len(d.ReadScopes) != 1 || d.ReadScopes[0] != "select:public.orders" || !strings.HasPrefix(d.Privileges, "read-only") {
		t.Fatalf("scopes/privileges: %v %q", d.ReadScopes, d.Privileges)
	}
	if len(s.txOpts) != 1 || !s.txOpts[0].ReadOnly {
		t.Fatalf("discovery must run in a read-only transaction: %+v", s.txOpts)
	}
	joined := strings.Join(s.statements(), "\n")
	if !strings.Contains(joined, `SELECT * FROM "public"."orders" WHERE 1=0`) {
		t.Fatalf("identifiers must be quoted per part: %s", joined)
	}
	srcAssertReadOnly(t, s)
}

// SF-NFR-13: a role that could write to an approved table is refused before any data read.
func TestSrcSQLPostgresRefusesWritableRole(t *testing.T) {
	s := &srcScript{handle: srcPGHandler(true)}
	c := srcSQLConnector(t, "pgx", "postgres://writer:pw-src@db.test/erp", []string{"orders"}, s)
	if _, err := c.Discover(context.Background()); err == nil || !strings.Contains(err.Error(), "write privileges on [orders]") || !strings.Contains(err.Error(), "validation refused") {
		t.Fatalf("discover: %v", err)
	}
	if _, err := c.ReadPage(context.Background(), nil, 10); err == nil || !strings.Contains(err.Error(), "snapshot refused") {
		t.Fatalf("snapshot: %v", err)
	}
	for _, q := range s.statements() {
		if strings.HasPrefix(q, "SELECT * FROM") {
			t.Fatalf("data read despite a writable role: %q", q)
		}
	}
}

// T-02: driver errors never carry the DSN or its credentials; an unverifiable privilege
// check fails closed.
func TestSrcSQLErrorsAreRedactedAndFailClosed(t *testing.T) {
	const dsn = "postgres://reader:pw-src-secret@db.test/erp"
	boom := func(stage string) func(string, []driver.NamedValue) (*srcResult, error) {
		base := srcPGHandler(false)
		return func(q string, a []driver.NamedValue) (*srcResult, error) {
			if strings.HasPrefix(q, stage) {
				return nil, errors.New("server said: cannot use " + dsn + " (user reader:pw-src-secret)")
			}
			return base(q, a)
		}
	}
	cases := []struct {
		name string
		s    *srcScript
		read bool
		want string
	}{
		{"ping", &srcScript{pingErr: errors.New("dial " + dsn), handle: srcPGHandler(false)}, false, "dial [REDACTED]"},
		{"privilege", &srcScript{handle: boom("SELECT has_table_privilege")}, false, "cannot verify privileges on orders"},
		{"begin", &srcScript{beginErr: errors.New("begin on " + dsn), handle: srcPGHandler(false)}, false, "[REDACTED]"},
		{"profile", &srcScript{handle: boom("SELECT * FROM")}, false, "[REDACTED]"},
		{"count", &srcScript{handle: boom("SELECT count(*)")}, false, "[REDACTED]"},
		{"snapshot-begin", &srcScript{beginErr: errors.New("begin on " + dsn), handle: srcPGHandler(false)}, true, "[REDACTED]"},
		{"snapshot-id", &srcScript{handle: boom("SELECT pg_current_snapshot()")}, true, "[REDACTED]"},
		{"snapshot-read", &srcScript{handle: boom("SELECT * FROM")}, true, "[REDACTED]"},
		{"snapshot-rows", &srcScript{handle: func(q string, a []driver.NamedValue) (*srcResult, error) {
			if strings.HasPrefix(q, "SELECT * FROM") {
				r := srcOrdersTable()
				r.rowErr = errors.New("connection to " + dsn + " lost")
				return r, nil
			}
			return srcPGHandler(false)(q, a)
		}}, true, "connection to [REDACTED] lost"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := srcSQLConnector(t, "pgx", dsn, []string{"orders"}, tc.s)
			var err error
			if tc.read {
				_, err = c.ReadPage(context.Background(), nil, 10)
			} else {
				_, err = c.Discover(context.Background())
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
			if strings.Contains(err.Error(), "pw-src-secret") {
				t.Fatalf("credentials leaked: %v", err)
			}
		})
	}
}

// SF-FR-04: a PostgreSQL snapshot reads every approved table in one REPEATABLE READ READ
// ONLY transaction, records the snapshot id, WAL position, per-table row count and schema,
// keeps NULLs as nil and routes rows to their entity type.
func TestSrcSQLPostgresSnapshotBoundaryAndRows(t *testing.T) {
	s := &srcScript{handle: srcPGHandler(false)}
	c := srcSQLConnector(t, "pgx", "postgres://reader:pw@db.test/erp", []string{"orders"}, s)
	var stages []string
	snapshotHook = func(_ context.Context, _ sqlQueryer, stage string) error {
		stages = append(stages, stage)
		return nil
	}
	t.Cleanup(func() { snapshotHook = nil })
	pg, err := c.ReadPage(context.Background(), nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.txOpts) != 1 || !s.txOpts[0].ReadOnly || sql.IsolationLevel(s.txOpts[0].Isolation) != sql.LevelRepeatableRead {
		t.Fatalf("snapshot transaction options: %+v", s.txOpts)
	}
	b := pg.Boundary
	if b["pg_snapshot"] != "100:105:101" || b["lsn"] != "0/16B3748" || b["rows.orders"] != "2" || b["columns.orders"] != "order_no:text,status:varchar,qty:int4" || b["snapshot_id"] == "" {
		t.Fatalf("boundary: %v", b)
	}
	if strings.Join(stages, ",") != "begin,table:orders" {
		t.Fatalf("hook stages: %v", stages)
	}
	if len(pg.Records) != 1 || pg.Done || pg.Records[0].EntityType != "order" || *pg.Records[0].Fields["order_no"] != "O-1" {
		t.Fatalf("first page: %+v", pg)
	}
	if _, leaked := pg.Records[0].Fields[SQLTableField]; leaked {
		t.Fatal("the table marker must not become a field")
	}
	pg2, err := c.ReadPage(context.Background(), pg.Next, 0)
	if err != nil || len(pg2.Records) != 1 || !pg2.Done || pg2.Records[0].Fields["status"] != nil {
		t.Fatalf("second page: %+v %v", pg2, err)
	}
	if *pg2.Records[0].EventID != "snap:"+b["snapshot_id"]+":2" || pg2.Records[0].Partition != "snapshot:"+b["snapshot_id"] {
		t.Fatalf("ledger identity is scoped to the read: %v %v", *pg2.Records[0].EventID, pg2.Records[0].Partition)
	}
	srcAssertReadOnly(t, s)
}

// The row limit and an error from the snapshot hook abort the snapshot.
func TestSrcSQLSnapshotLimitAndHookErrors(t *testing.T) {
	s := &srcScript{handle: srcPGHandler(false)}
	c := srcSQLConnector(t, "pgx", "postgres://reader:pw@db.test/erp", []string{"orders"}, s)
	c.spec.Limits.MaxRows = 1
	if _, err := c.ReadPage(context.Background(), nil, 10); err == nil || !strings.Contains(err.Error(), "row limit 1 exceeded") {
		t.Fatalf("row limit: %v", err)
	}
	for _, stage := range []string{"begin", "table:orders"} {
		c := srcSQLConnector(t, "pgx", "postgres://reader:pw@db.test/erp", []string{"orders"}, &srcScript{handle: srcPGHandler(false)})
		snapshotHook = func(_ context.Context, _ sqlQueryer, st string) error {
			if st == stage {
				return errors.New("hook stop at " + st)
			}
			return nil
		}
		_, err := c.ReadPage(context.Background(), nil, 10)
		snapshotHook = nil
		if err == nil || err.Error() != "hook stop at "+stage {
			t.Fatalf("hook %s: %v", stage, err)
		}
	}
}

// srcMySQLHandler answers the MySQL statements; grants are the SHOW GRANTS lines of the user
// and roleGrants those after USING the granted roles.
func srcMySQLHandler(grants, roleGrants []string, gtidBefore, gtidAfter string) func(string, []driver.NamedValue) (*srcResult, error) {
	gtidCalls := 0
	return func(q string, _ []driver.NamedValue) (*srcResult, error) {
		lines := func(gs []string) *srcResult {
			r := &srcResult{cols: []srcCol{{name: "Grants", typ: "TEXT"}}}
			for _, g := range gs {
				r.rows = append(r.rows, []driver.Value{g})
			}
			return r
		}
		switch {
		case q == "SELECT DATABASE()":
			return srcOneValue("db", "TEXT", "erp"), nil
		case strings.HasPrefix(q, "SHOW GRANTS FOR CURRENT_USER() USING "):
			return lines(roleGrants), nil
		case q == "SHOW GRANTS FOR CURRENT_USER()":
			return lines(grants), nil
		case q == "SELECT @@GLOBAL.gtid_executed":
			gtidCalls++
			if gtidCalls == 1 {
				return srcOneValue("g", "TEXT", gtidBefore), nil
			}
			return srcOneValue("g", "TEXT", gtidAfter), nil
		case strings.HasPrefix(q, "SET SESSION"), strings.HasPrefix(q, "START TRANSACTION"), q == "ROLLBACK":
			return nil, nil
		case strings.HasPrefix(q, "SELECT count(*)"):
			return srcOneValue("count(*)", "BIGINT", int64(2)), nil
		case strings.HasSuffix(q, "WHERE 1=0"):
			r := srcOrdersTable()
			r.rows = nil
			return r, nil
		case strings.HasPrefix(q, "SELECT * FROM "):
			return srcOrdersTable(), nil
		}
		return nil, fmt.Errorf("unexpected statement %q", q)
	}
}

// SF-FR-04 / SF-NFR-13: a MySQL snapshot runs on one pinned connection inside START
// TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY; an unchanged GTID set around the start is
// the exact snapshot position, a changed one is recorded as a bracket.
func TestSrcSQLMySQLSnapshotRecordsGTIDBoundary(t *testing.T) {
	ro := []string{"GRANT USAGE ON *.* TO `ro`@`%`", "GRANT SELECT ON `erp`.* TO `ro`@`%`"}
	for _, tc := range []struct {
		before, after string
		want          map[string]string
	}{
		{"uuid:1-5", "uuid:1-5", map[string]string{"gtid_executed": "uuid:1-5"}},
		{"uuid:1-5", "uuid:1-7", map[string]string{"gtid_executed_from": "uuid:1-5", "gtid_executed_to": "uuid:1-7"}},
		{"", "", map[string]string{}},
	} {
		s := &srcScript{handle: srcMySQLHandler(ro, nil, tc.before, tc.after)}
		c := srcSQLConnector(t, "mysql", "reader:pw@tcp(db.test:3306)/erp", []string{"orders"}, s)
		pg, err := c.ReadPage(context.Background(), nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		if pg.Boundary["method"] != "consistent-snapshot" || pg.Boundary["rows.orders"] != "2" || len(pg.Records) != 2 {
			t.Fatalf("mysql snapshot: %+v", pg)
		}
		for k, v := range tc.want {
			if pg.Boundary[k] != v {
				t.Fatalf("gtid %s/%s: boundary %v", tc.before, tc.after, pg.Boundary)
			}
		}
		if _, ok := pg.Boundary["gtid_executed"]; ok && tc.before == "" {
			t.Fatalf("no GTID, no position: %v", pg.Boundary)
		}
		stmts := strings.Join(s.statements(), "\n")
		if !strings.Contains(stmts, "START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY") || !strings.Contains(stmts, "SELECT * FROM `orders`") || !strings.Contains(stmts, "ROLLBACK") {
			t.Fatalf("statements: %s", stmts)
		}
		srcAssertReadOnly(t, s)
	}
}

// SF-NFR-13: MySQL privileges granted through a role are expanded (SHOW GRANTS ... USING) and
// refuse the source; SHOW GRANTS failures fail closed with a redacted error.
func TestSrcSQLMySQLRolePrivilegesAndFailures(t *testing.T) {
	const dsn = "reader:pw-src-secret@tcp(db.test:3306)/erp"
	viaRole := []string{"GRANT USAGE ON *.* TO `ro`@`%`", "GRANT `etl`@`%` TO `ro`@`%`"}
	roleGrants := append(append([]string(nil), viaRole...), "GRANT INSERT ON `erp`.* TO `ro`@`%`")
	s := &srcScript{handle: srcMySQLHandler(viaRole, roleGrants, "", "")}
	c := srcSQLConnector(t, "mysql", dsn, []string{"orders"}, s)
	if _, err := c.Discover(context.Background()); err == nil || !strings.Contains(err.Error(), "write privileges on [orders]") {
		t.Fatalf("role write grant must refuse: %v", err)
	}
	if !strings.Contains(strings.Join(s.statements(), "\n"), "SHOW GRANTS FOR CURRENT_USER() USING `etl`@`%`") {
		t.Fatalf("role privileges not expanded: %v", s.statements())
	}
	// Read-only role through the role: discovery succeeds with backquoted identifiers.
	ok := &srcScript{handle: srcMySQLHandler(viaRole, viaRole, "", "")}
	c = srcSQLConnector(t, "mysql", dsn, []string{"erp.orders"}, ok)
	d, err := c.Discover(context.Background())
	if err != nil || d.RowCounts["erp.orders"] != 2 {
		t.Fatalf("read-only mysql discover: %+v %v", d, err)
	}
	if !strings.Contains(strings.Join(ok.statements(), "\n"), "SELECT count(*) FROM `erp`.`orders`") {
		t.Fatalf("mysql identifiers must be backquoted: %v", ok.statements())
	}
	fail := func(prefix string) *srcScript {
		base := srcMySQLHandler(viaRole, viaRole, "", "")
		return &srcScript{handle: func(q string, a []driver.NamedValue) (*srcResult, error) {
			if strings.HasPrefix(q, prefix) {
				return nil, errors.New("Error 1045: access denied")
			}
			return base(q, a)
		}}
	}
	for _, tc := range []struct{ prefix, want string }{
		{"SELECT DATABASE()", "cannot verify privileges"},
		{"SHOW GRANTS FOR CURRENT_USER() USING", "SHOW GRANTS"},
		{"SHOW GRANTS", "SHOW GRANTS"},
		{"SET SESSION", "access denied"},
		{"START TRANSACTION", "access denied"},
	} {
		c := srcSQLConnector(t, "mysql", dsn, []string{"orders"}, fail(tc.prefix))
		if _, err := c.ReadPage(context.Background(), nil, 10); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want %q, got %v", tc.prefix, tc.want, err)
		}
	}
}

// T-02: MySQL DSNs (user:password@tcp(host)/db) are redacted from errors as well, and a nil
// error stays nil.
func TestSrcSQLRedactMySQLDSN(t *testing.T) {
	if redact(nil, "x") != nil {
		t.Fatal("nil error must stay nil")
	}
	e := redact(errors.New("Error 1045: Access denied for reader:pw-src@tcp(db.test:3306)/erp"), "reader:pw-src@tcp(db.test:3306)/erp")
	if strings.Contains(e.Error(), "pw-src") {
		t.Fatalf("mysql credentials leaked: %v", e)
	}
	e = redact(errors.New("auth failed for reader:pw-src"), "postgres://reader:pw-src@db.test/erp")
	if strings.Contains(e.Error(), "pw-src") {
		t.Fatalf("url userinfo leaked: %v", e)
	}
}

// newSQLConnector validates scope, secret and egress before opening anything.
func TestSrcSQLNewConnectorValidation(t *testing.T) {
	base := domain.SourceSpec{SourceID: "erp", Adapter: "postgres-snapshot-v1", SecretRef: "env://SF_SECRET_SRC", Scope: domain.SourceScope{Tables: []string{"orders"}}}
	if _, err := newSQLConnector(base, Env{Secrets: srcFailSecret{}}); err == nil || err.Error() != "vault down" {
		t.Fatalf("secret resolution error: %v", err)
	}
	if _, err := newSQLConnector(base, Env{Secrets: staticSecret("postgres://reader:pw-src@db.test/erp")}); err == nil || strings.Contains(err.Error(), "pw-src") || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("host outside the allowlist: %v", err)
	}
	my := base
	my.Adapter = "mysql-snapshot-v1"
	c, err := newSQLConnector(my, Env{Secrets: staticSecret("reader:pw@tcp(db.test:3306)/erp"), AllowHosts: []string{"db.test"}})
	if err != nil || c.driver != "mysql" {
		t.Fatalf("mysql connector: %v", err)
	}
	_ = c.Close()
}

type srcFailSecret struct{}

func (srcFailSecret) Resolve(string) (string, error) { return "", errors.New("vault down") }
