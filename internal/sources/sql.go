package sources

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// sqlConnector takes a consistent read-only snapshot of approved tables inside ONE
// read-only transaction (REPEATABLE READ / CONSISTENT SNAPSHOT). It issues only SELECTs.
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

// writePrivileges reports tables on which the connection role could write (least privilege check).
func (c *sqlConnector) writePrivileges(ctx context.Context) []string {
	var out []string
	if c.driver != "pgx" {
		return out
	}
	for _, t := range c.tables {
		var can bool
		if err := c.db.QueryRowContext(ctx, `SELECT has_table_privilege($1, 'INSERT') OR has_table_privilege($1, 'UPDATE') OR has_table_privilege($1, 'DELETE')`, t).Scan(&can); err == nil && can {
			out = append(out, t)
		}
	}
	return out
}

func (c *sqlConnector) Discover(ctx context.Context) (Discovery, error) {
	d := Discovery{Capabilities: SupportedAdapters[c.spec.Adapter], EntityTypes: []string{entityTypeOf(c.spec)}, Partitions: c.tables}
	if err := c.db.PingContext(ctx); err != nil {
		return d, redact(err, c.secret)
	}
	if w := c.writePrivileges(ctx); len(w) > 0 {
		return d, fmt.Errorf("connection role has write privileges on %v; a dedicated read-only role is required", w)
	}
	for _, t := range c.tables {
		rows, err := c.db.QueryContext(ctx, "SELECT * FROM "+quoteIdent(c.driver, t)+" WHERE 1=0")
		if err != nil {
			return d, redact(err, c.secret)
		}
		cols, _ := rows.Columns()
		rows.Close()
		d.Fields = append(d.Fields, cols...)
		d.ReadScopes = append(d.ReadScopes, "select:"+t)
	}
	d.PIIPreview = piiPreview(c.spec, d.Fields)
	return d, nil
}

func (c *sqlConnector) snapshot(ctx context.Context) error {
	if w := c.writePrivileges(ctx); len(w) > 0 {
		return fmt.Errorf("connection role has write privileges on %v; refusing snapshot", w)
	}
	var tx *sql.Tx
	var err error
	if c.driver == "mysql" {
		conn, cerr := c.db.Conn(ctx)
		if cerr != nil {
			return redact(cerr, c.secret)
		}
		defer conn.Close()
		if _, err = conn.ExecContext(ctx, "SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ"); err != nil {
			return redact(err, c.secret)
		}
		tx, err = conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	} else {
		tx, err = c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	}
	if err != nil {
		return redact(err, c.secret)
	}
	defer tx.Rollback() //nolint:errcheck // read-only transaction is always rolled back
	c.bound = map[string]string{"isolation": "repeatable-read", "read_only": "true"}
	if c.driver == "pgx" {
		var snap, lsn string
		if tx.QueryRowContext(ctx, "SELECT pg_current_snapshot()::text").Scan(&snap) == nil {
			c.bound["pg_snapshot"] = snap
		}
		if tx.QueryRowContext(ctx, "SELECT pg_current_wal_lsn()::text").Scan(&lsn) == nil {
			c.bound["lsn"] = lsn
		}
	} else {
		var gtid sql.NullString
		if tx.QueryRowContext(ctx, "SELECT @@GLOBAL.gtid_executed").Scan(&gtid) == nil && gtid.Valid {
			c.bound["gtid_executed"] = gtid.String
		}
	}
	for _, t := range c.tables {
		rows, err := tx.QueryContext(ctx, "SELECT * FROM "+quoteIdent(c.driver, t))
		if err != nil {
			return redact(err, c.secret)
		}
		cols, _ := rows.Columns()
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
			f := map[string]*string{"_table": sp(t)}
			for i, col := range cols {
				if vals[i].Valid {
					s := vals[i].String
					f[col] = &s
				} else {
					f[col] = nil
				}
			}
			c.rows = append(c.rows, row{fields: f})
			if c.spec.Limits.MaxRows > 0 && len(c.rows) > c.spec.Limits.MaxRows {
				rows.Close()
				return fmt.Errorf("row limit %d exceeded", c.spec.Limits.MaxRows)
			}
		}
		rows.Close()
	}
	c.loaded = true
	return nil
}

// takeSnapshot is the snapshot read (a variable so tests can substitute the database).
var takeSnapshot = (*sqlConnector).snapshot

// SetSQLSnapshotForTest replaces the database read of every SQL connector with fixed rows
// and boundary values (tests of the service layer; it never touches a database). It returns
// a function that restores the real read.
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

// ReadPage pages through one REPEATABLE READ snapshot. Each connector instance takes a new
// snapshot and reads it from the first row: a cursor stored by an earlier snapshot indexes
// different rows and is ignored, so a re-ingest never resumes into a stale position.
//
// Ledger identity is scoped to the read: records carry the partition "snapshot:<read id>"
// with the row position as offset, and (without a declared event id field) the event id
// "snap:<read id>:<n>". A re-snapshot is therefore a new set of observations of the same
// entities, never a conflicting redelivery of the earlier snapshot's positions (row order and
// row count change between snapshots); the newest observation is the current state.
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
		f := c.rows[i].fields
		delete(f, "_table")
		rec := buildRecord(c.spec, part, strconv.Itoa(i+1), f, now)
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
