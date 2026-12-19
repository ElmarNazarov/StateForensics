package sources

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// SQLTableField is the internal marker of the table a snapshot row came from (a column name
// no database allows, so it never collides with a real column). It routes the row to its
// entity type and never becomes a record field.
const SQLTableField = "\x00table"

// sqlConnector takes a consistent read-only snapshot of approved tables inside ONE
// read-only transaction (PostgreSQL REPEATABLE READ READ ONLY; MySQL START TRANSACTION WITH
// CONSISTENT SNAPSHOT, READ ONLY). It issues only SELECT/SHOW statements and refuses a
// connection role that could write to an approved table (least privilege, SF-NFR-13).
type sqlConnector struct {
	spec   domain.SourceSpec
	env    Env
	db     *sql.DB
	driver string
	secret string
	loaded bool
	readID string
	rows   []row
	tables []string
	bound  map[string]string
	warn   []string
}

// sqlQueryer is what a snapshot reads through: the read-only transaction (PostgreSQL) or the
// pinned connection inside START TRANSACTION ... READ ONLY (MySQL).
type sqlQueryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// snapshotHook is a test seam inside the snapshot transaction: it runs after the snapshot is
// established ("begin") and after each table is read ("table:<name>"). Production code never
// sets it; the live tests use it to attempt a write inside the transaction and to commit a
// concurrent write between table reads.
var snapshotHook func(ctx context.Context, q sqlQueryer, stage string) error

// skipPrivilegeCheck lets the live test prove the READ ONLY transaction with a role that
// could write (the privilege check would otherwise refuse it first). Tests only.
var skipPrivilegeCheck bool

func newSQLConnector(spec domain.SourceSpec, env Env) (*sqlConnector, error) {
	if len(spec.Scope.Tables) == 0 {
		return nil, errors.New("scope.tables must list approved tables")
	}
	for _, t := range spec.Scope.Tables {
		if !identRe.MatchString(t) {
			return nil, fmt.Errorf("invalid table identifier %q", t)
		}
	}
	dsn, err := env.Secrets.Resolve(spec.SecretRef)
	if err != nil {
		return nil, err
	}
	if dsn == "" {
		return nil, errors.New("secretRef with a read-only DSN is required")
	}
	driver := "pgx"
	if spec.Adapter == "mysql-snapshot-v1" {
		driver = "mysql"
	}
	if err := checkDSNHosts(driver, dsn, env.AllowHosts); err != nil {
		return nil, redact(err, dsn)
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, redact(err, dsn)
	}
	db.SetMaxOpenConns(1)
	return &sqlConnector{spec: spec, env: env, db: db, driver: driver, secret: dsn, tables: spec.Scope.Tables}, nil
}

// redact strips the secret from driver errors so credentials never reach evidence or logs (T-02).
func redact(err error, secret string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "[REDACTED]")
		if i := strings.Index(secret, "://"); i >= 0 {
			if at := strings.LastIndex(secret, "@"); at > i {
				msg = strings.ReplaceAll(msg, secret[i+3:at], "[REDACTED]")
			}
		}
		// MySQL DSNs have the form user:password@tcp(host)/db.
		if at := strings.LastIndex(secret, "@"); at > 0 && !strings.Contains(secret, "://") {
			msg = strings.ReplaceAll(msg, secret[:at], "[REDACTED]")
		}
	}
	return errors.New(msg)
}

func quoteIdent(driver, t string) string {
	parts := strings.Split(t, ".")
	q := `"`
	if driver == "mysql" {
		q = "`"
	}
	for i, p := range parts {
		parts[i] = q + p + q
	}
	return strings.Join(parts, ".")
}

// writePrivileges reports the approved tables on which the connection role could write
// (least-privilege check for both engines). An error means the privileges could not be
// verified; the caller refuses the source then (fail closed).
func (c *sqlConnector) writePrivileges(ctx context.Context, q sqlQueryer) ([]string, error) {
	if skipPrivilegeCheck {
		return nil, nil
	}
	if c.driver == "mysql" {
		return mysqlWritePrivileges(ctx, q, c.tables)
	}
	var out []string
	for _, t := range c.tables {
		var can bool
		err := q.QueryRowContext(ctx, `SELECT has_table_privilege($1, 'INSERT') OR has_table_privilege($1, 'UPDATE') OR has_table_privilege($1, 'DELETE') OR has_table_privilege($1, 'TRUNCATE')`, t).Scan(&can)
		if err != nil {
			return nil, fmt.Errorf("cannot verify privileges on %s: %w", t, redact(err, c.secret))
		}
		if can {
			out = append(out, t)
		}
	}
	return out, nil
}

// mysqlWriteGrants are the privileges that let a MySQL role change table data or structure.
var mysqlWriteGrants = map[string]bool{"ALL": true, "ALL PRIVILEGES": true, "INSERT": true, "UPDATE": true, "DELETE": true, "DROP": true, "ALTER": true, "CREATE": true, "INDEX": true, "TRIGGER": true}

var grantRe = regexp.MustCompile(`(?i)^GRANT (.+?) ON (?:TABLE )?(\S+) TO `)

// mysqlWritePrivileges parses SHOW GRANTS of the current user (with the privileges of granted
// roles expanded through USING) and reports approved tables covered by a write privilege on
// *.*, the table's database (including wildcard database grants) or the table itself.
func mysqlWritePrivileges(ctx context.Context, q sqlQueryer, tables []string) ([]string, error) {
	var curDB sql.NullString
	if err := q.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&curDB); err != nil {
		return nil, fmt.Errorf("cannot verify privileges: %w", err)
	}
	grants, err := showGrants(ctx, q, "SHOW GRANTS FOR CURRENT_USER()")
	if err != nil {
		return nil, err
	}
	var roles []string
	for _, g := range grants {
		if !strings.Contains(strings.ToUpper(g), " ON ") && strings.HasPrefix(strings.ToUpper(g), "GRANT ") {
			if i := strings.Index(strings.ToUpper(g), " TO "); i > 6 {
				roles = append(roles, strings.TrimSpace(g[6:i]))
			}
		}
	}
	if len(roles) > 0 {
		if grants, err = showGrants(ctx, q, "SHOW GRANTS FOR CURRENT_USER() USING "+strings.Join(roles, ", ")); err != nil {
			return nil, err
		}
	}
	return grantedWriteTables(grants, curDB.String, tables), nil
}

// grantedWriteTables returns the tables (in the current database curDB unless qualified) on
// which one of the SHOW GRANTS lines gives a write privilege.
func grantedWriteTables(grants []string, curDB string, tables []string) []string {
	var out []string
	for _, t := range tables {
		db, name := curDB, t
		if d, n, ok := strings.Cut(t, "."); ok {
			db, name = d, n
		}
		for _, g := range grants {
			m := grantRe.FindStringSubmatch(g)
			if m == nil || !hasWriteGrant(m[1]) {
				continue
			}
			if grantCovers(m[2], db, name) {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

func showGrants(ctx context.Context, q sqlQueryer, stmt string) ([]string, error) {
	rows, err := q.QueryContext(ctx, stmt)
	if err != nil {
		return nil, fmt.Errorf("cannot verify privileges (SHOW GRANTS): %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func hasWriteGrant(privs string) bool {
	for _, p := range strings.Split(privs, ",") {
		p = strings.ToUpper(strings.TrimSpace(p))
		if i := strings.Index(p, "("); i > 0 { // column privilege: UPDATE (`col`)
			p = strings.TrimSpace(p[:i])
		}
		if mysqlWriteGrants[p] {
			return true
		}
	}
	return false
}

// grantCovers reports whether a grant object (`db`.`table`, `db`.*, *.*; database names may
// use the LIKE wildcards % and _) covers table name in database db.
func grantCovers(obj, db, name string) bool {
	obj = strings.ReplaceAll(obj, "`", "")
	gdb, gtbl, ok := strings.Cut(obj, ".")
	if !ok {
		return false
	}
	if gdb != "*" && !likeMatch(gdb, db) {
		return false
	}
	return gtbl == "*" || strings.EqualFold(gtbl, name)
}

func likeMatch(pattern, s string) bool {
	var b strings.Builder
	b.WriteString("(?i)^")
	for i := 0; i < len(pattern); i++ {
		switch ch := pattern[i]; {
		case ch == '\\' && i+1 < len(pattern):
			i++
			b.WriteString(regexp.QuoteMeta(string(pattern[i])))
		case ch == '%':
			b.WriteString(".*")
		case ch == '_':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(ch)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(s)
}

func (c *sqlConnector) refuseWriters(ctx context.Context, q sqlQueryer, what string) error {
	w, err := c.writePrivileges(ctx, q)
	if err != nil {
		return err
	}
	if len(w) > 0 {
		return fmt.Errorf("connection role has write privileges on %v; a dedicated read-only role is required (%s refused)", w, what)
	}
	return nil
}

// Discover connects read-only, refuses a role that could write, and profiles the approved
// tables: column names, database types and nullability, and exact row counts read inside a
// read-only transaction. The profile is kept by the service (SF-FR-04).
func (c *sqlConnector) Discover(ctx context.Context) (Discovery, error) {
	d := Discovery{Capabilities: SupportedAdapters[c.spec.Adapter], EntityTypes: EntityTypes(c.spec), Partitions: c.tables, RowCounts: map[string]int64{}}
	if err := c.db.PingContext(ctx); err != nil {
		return d, redact(err, c.secret)
	}
	if err := c.refuseWriters(ctx, c.db, "validation"); err != nil {
		return d, err
	}
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return d, redact(err, c.secret)
	}
	defer tx.Rollback() //nolint:errcheck // read-only transaction is always rolled back
	for _, t := range c.tables {
		rows, err := tx.QueryContext(ctx, "SELECT * FROM "+quoteIdent(c.driver, t)+" WHERE 1=0")
		if err != nil {
			return d, redact(err, c.secret)
		}
		cts, _ := rows.ColumnTypes()
		rows.Close()
		for _, ct := range cts {
			ci := domain.ColumnInfo{Table: t, Name: ct.Name(), Type: strings.ToLower(ct.DatabaseTypeName())}
			if n, ok := ct.Nullable(); ok {
				ci.Nullable = &n
			}
			d.Columns = append(d.Columns, ci)
			d.Fields = append(d.Fields, ct.Name())
		}
		var n int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+quoteIdent(c.driver, t)).Scan(&n); err != nil {
			return d, redact(err, c.secret)
		}
		d.RowCounts[t] = n
		d.Sample += int(n)
		d.ReadScopes = append(d.ReadScopes, "select:"+t)
	}
	d.Privileges = "read-only (no INSERT/UPDATE/DELETE/TRUNCATE or DDL privilege on the approved tables)"
	d.PIIPreview = piiPreview(c.spec, d.Fields)
	return d, nil
}

func (c *sqlConnector) snapshot(ctx context.Context) error {
	if err := c.refuseWriters(ctx, c.db, "snapshot"); err != nil {
		return err
	}
	c.bound = map[string]string{"isolation": "repeatable-read", "read_only": "true"}
	var q sqlQueryer
	if c.driver == "mysql" {
		conn, err := c.db.Conn(ctx)
		if err != nil {
			return redact(err, c.secret)
		}
		defer conn.Close()
		// The binlog position (GTID set) before and after the snapshot starts brackets its
		// boundary: equal values mean the snapshot is exactly at that position.
		var before, after sql.NullString
		_ = conn.QueryRowContext(ctx, "SELECT @@GLOBAL.gtid_executed").Scan(&before)
		if _, err := conn.ExecContext(ctx, "SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ"); err != nil {
			return redact(err, c.secret)
		}
		if _, err := conn.ExecContext(ctx, "START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY"); err != nil {
			return redact(err, c.secret)
		}
		defer conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK") //nolint:errcheck // read-only transaction is always rolled back
		_ = conn.QueryRowContext(ctx, "SELECT @@GLOBAL.gtid_executed").Scan(&after)
		c.bound["method"] = "consistent-snapshot"
		if before.Valid && after.Valid && before.String != "" {
			if before.String == after.String {
				c.bound["gtid_executed"] = after.String
			} else {
				c.bound["gtid_executed_from"], c.bound["gtid_executed_to"] = before.String, after.String
			}
		}
		q = conn
	} else {
		tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return redact(err, c.secret)
		}
		defer tx.Rollback() //nolint:errcheck // read-only transaction is always rolled back
		// The first statement of a REPEATABLE READ transaction fixes its snapshot: record it.
		var snap, lsn string
		if err := tx.QueryRowContext(ctx, "SELECT pg_current_snapshot()::text").Scan(&snap); err != nil {
			return redact(err, c.secret)
		}
		c.bound["pg_snapshot"] = snap
		if tx.QueryRowContext(ctx, "SELECT pg_current_wal_lsn()::text").Scan(&lsn) == nil {
			c.bound["lsn"] = lsn
		}
		q = tx
	}
	if snapshotHook != nil {
		if err := snapshotHook(ctx, q, "begin"); err != nil {
			return err
		}
	}
	for _, t := range c.tables {
		rows, err := q.QueryContext(ctx, "SELECT * FROM "+quoteIdent(c.driver, t))
		if err != nil {
			return redact(err, c.secret)
		}
		cts, _ := rows.ColumnTypes()
		cols := make([]string, len(cts))
		schema := make([]string, len(cts))
		for i, ct := range cts {
			cols[i] = ct.Name()
			schema[i] = ct.Name() + ":" + strings.ToLower(ct.DatabaseTypeName())
		}
		n := 0
		for rows.Next() {
			vals := make([]sql.NullString, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return redact(err, c.secret)
			}
			f := map[string]*string{SQLTableField: sp(t)}
			for i, col := range cols {
				if vals[i].Valid {
					s := vals[i].String
					f[col] = &s
				} else {
					f[col] = nil
				}
			}
			c.rows = append(c.rows, row{fields: f})
			n++
			if c.spec.Limits.MaxRows > 0 && len(c.rows) > c.spec.Limits.MaxRows {
				rows.Close()
				return fmt.Errorf("row limit %d exceeded", c.spec.Limits.MaxRows)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return redact(err, c.secret)
		}
		rows.Close()
		// The snapshot keeps the schema and profile it was read with (SF-FR-04).
		c.bound["rows."+t] = strconv.Itoa(n)
		c.bound["columns."+t] = strings.Join(schema, ",")
		if snapshotHook != nil {
			if err := snapshotHook(ctx, q, "table:"+t); err != nil {
				return err
			}
		}
	}
	c.loaded = true
	return nil
}

// takeSnapshot is the snapshot read (a variable so tests can substitute the database).
var takeSnapshot = (*sqlConnector).snapshot

// SetSQLSnapshotForTest replaces the database read of every SQL connector with fixed rows
// and boundary values (tests of the service layer; it never touches a database). A row may
// name its table under SQLTableField. It returns a function that restores the real read.
func SetSQLSnapshotForTest(read func() (rows []map[string]*string, boundary map[string]string)) (restore func()) {
	orig := takeSnapshot
	takeSnapshot = func(c *sqlConnector, _ context.Context) error {
		rs, b := read()
		c.bound = map[string]string{"isolation": "repeatable-read", "read_only": "true"}
		for k, v := range b {
			c.bound[k] = v
		}
		for _, f := range rs {
			cp := make(map[string]*string, len(f)+1)
			for k, v := range f {
				cp[k] = v
			}
			c.rows = append(c.rows, row{fields: cp})
		}
		c.loaded = true
		return nil
	}
	return func() { takeSnapshot = orig }
}

// ReadPage pages through one snapshot. Each connector instance takes a new snapshot and
// reads it from the first row: a cursor stored by an earlier snapshot indexes different rows
// and is ignored, so a re-ingest never resumes into a stale position.
//
// Ledger identity is scoped to the read: records carry the partition "snapshot:<read id>"
// with the row position as offset, and (without a declared event id field) the event id
// "snap:<read id>:<n>". A re-snapshot is therefore a new set of observations of the same
// entities, never a conflicting redelivery of the earlier snapshot's positions (row order and
// row count change between snapshots). The service appends only rows that are new or changed
// against the source's current ledger state (sql snapshot dedup); the newest observation is
// the current state.
func (c *sqlConnector) ReadPage(ctx context.Context, cursor map[string]string, limit int) (Page, error) {
	const cursorKey = "snapshot"
	start := 0
	if c.loaded {
		start, _ = strconv.Atoi(cursor[cursorKey])
	} else {
		if err := takeSnapshot(c, ctx); err != nil {
			return Page{}, err
		}
		c.readID = snapshotReadID(c.bound, c.env.Now())
		c.bound["snapshot_id"] = c.readID
	}
	if limit <= 0 {
		limit = 5000
	}
	part := "snapshot:" + c.readID
	end := min(start+limit, len(c.rows))
	pg := Page{Next: map[string]string{cursorKey: strconv.Itoa(end)}, Done: end >= len(c.rows), Completeness: "snapshot-boundary", Method: "sql-repeatable-read", Boundary: c.bound, Fresh: start == 0}
	now := c.env.Now()
	for i := start; i < end; i++ {
		table := ""
		f := make(map[string]*string, len(c.rows[i].fields))
		for k, v := range c.rows[i].fields {
			if k == SQLTableField {
				if v != nil {
					table = *v
				}
				continue
			}
			f[k] = v
		}
		rec := buildRecordFor(c.spec, table, part, strconv.Itoa(i+1), f, now)
		if rec.EventID == nil {
			rec.EventID = sp(fmt.Sprintf("snap:%s:%d", c.readID, i+1))
		}
		pg.Records = append(pg.Records, rec)
	}
	return pg, nil
}

// snapshotReadID identifies one snapshot read: the read time (fixed width, so partitions of
// later reads sort after earlier ones when event times tie) and a digest of the database
// snapshot position plus random bytes, so two reads never share ledger positions even when
// the database snapshot id is unchanged or unavailable (MySQL without GTID).
func snapshotReadID(bound map[string]string, now time.Time) string {
	nonce := make([]byte, 8)
	_, _ = rand.Read(nonce)
	d := digest([]byte(bound["pg_snapshot"] + "|" + bound["gtid_executed"] + "|" + hex.EncodeToString(nonce)))
	return fmt.Sprintf("%019d-%s", now.UTC().UnixNano(), d[7:19])
}

func (c *sqlConnector) Close() error { return c.db.Close() }
