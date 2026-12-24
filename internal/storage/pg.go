package storage

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/stateforensics/stateforensics/internal/domain"
)

//go:embed migrations/*.sql
var migrations embed.FS

// PGStore is the team-profile metadata store (PostgreSQL is the source of truth; ClickHouse
// indexes are derived and rebuildable).
type PGStore struct {
	pool *pgxpool.Pool
}

func Migrate(ctx context.Context, dsn string) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	// Replicas start together (several workers, API, connector): serialise the migration with
	// a session advisory lock. One connection only, so the lock and goose share the session.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext('stateforensics:migrate'))`); err != nil {
		return err
	}
	defer func() {
		_, _ = db.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('stateforensics:migrate'))`)
	}()
	goose.SetBaseFS(migrations)
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.UpContext(ctx, db, "migrations")
}

func NewPGStore(ctx context.Context, dsn string) (*PGStore, error) {
	if err := Migrate(ctx, dsn); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	cfg, err := pgPoolConfig(dsn)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &PGStore{pool: pool}, nil
}

// sessionGuards are set on every pooled connection (SF-NFR-17). When a node is lost, the
// server never sees its connections close: no FIN or RST arrives, and a backend waiting for
// the next statement of an open transaction keeps that transaction, with its row locks and
// the project ledger lock (AppendEvents), until the TCP keepalive gives up, two hours by
// default. Every other writer of the project then waits behind it, and jobs re-run after
// their lease expired cannot finish. The idle-in-transaction timeout ends such a transaction
// and releases its locks; the keepalives also close idle connections of a lost node (and the
// session lock of an interrupted migration). Application transactions never idle between
// statements for anything near a minute. A parameter set in the DSN (for example
// ?idle_in_transaction_session_timeout=5min, or 0 to turn it off) wins over the default.
var sessionGuards = []struct{ name, value string }{
	{"idle_in_transaction_session_timeout", "60s"},
	{"tcp_keepalives_idle", "30"},
	{"tcp_keepalives_interval", "10"},
	{"tcp_keepalives_count", "3"},
}

// pgPoolConfig parses the DSN and applies the session guards the DSN does not set itself.
// They are set with set_config after connecting rather than as startup parameters, which
// connection poolers such as PgBouncer refuse.
func pgPoolConfig(dsn string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if q := sessionGuardSQL(cfg.ConnConfig.RuntimeParams); q != "" {
		cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
			_, err := c.Exec(ctx, q)
			return err
		}
	}
	return cfg, nil
}

// sessionGuardSQL is the statement that sets the guards missing from params ("" if none).
func sessionGuardSQL(params map[string]string) string {
	var sets []string
	for _, g := range sessionGuards {
		if _, ok := params[g.name]; ok {
			continue
		}
		sets = append(sets, fmt.Sprintf("set_config('%s', '%s', false)", g.name, g.value))
	}
	if len(sets) == 0 {
		return ""
	}
	return "SELECT " + strings.Join(sets, ", ")
}

var _ = stdlib.GetDefaultDriver

// isUnique reports a unique (23505) or exclusion (23P01) constraint violation.
func isUnique(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "23505" || pe.Code == "23P01")
}

// constraintErr maps an integrity constraint violation to ErrConflict.
func constraintErr(err error) error {
	if isUnique(err) {
		return fmt.Errorf("%w: %s", ErrConflict, err.Error())
	}
	return err
}

// insertOutbox writes the outbox event of a write in the write's transaction.
func insertOutbox(ctx context.Context, tx pgx.Tx, kind string, oldDoc, newDoc []byte) error {
	ev := outboxFor(kind, oldDoc, newDoc)
	if ev == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO outbox(project_id, topic, key, payload) VALUES ($1,$2,$3,$4)`, ev.ProjectID, ev.Topic, ev.Key, []byte(ev.Payload))
	return err
}

func (s *PGStore) Create(ctx context.Context, kind, project, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if kind == KCrosswalk {
		if err := CheckCrosswalkRevision(b); err != nil {
			return err
		}
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO objects(kind, project_id, id, doc) VALUES ($1,$2,$3,$4)`, kind, project, id, b); err != nil {
			return err
		}
		return insertOutbox(ctx, tx, kind, nil, b)
	})
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == "objects_pkey" {
		return ErrConflict
	}
	return constraintErr(err)
}

func (s *PGStore) Put(ctx context.Context, kind, project, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if kind == KCrosswalk {
		if err := CheckCrosswalkRevision(b); err != nil {
			return err
		}
	}
	return constraintErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var old []byte
		if kind == KJob {
			if err := tx.QueryRow(ctx, `SELECT doc FROM objects WHERE kind=$1 AND project_id=$2 AND id=$3 FOR UPDATE`, kind, project, id).Scan(&old); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO objects(kind, project_id, id, doc) VALUES ($1,$2,$3,$4)
		ON CONFLICT (kind, project_id, id) DO UPDATE SET doc = EXCLUDED.doc, updated_at = now()`, kind, project, id, b); err != nil {
			return err
		}
		return insertOutbox(ctx, tx, kind, old, b)
	}))
}

func (s *PGStore) Update(ctx context.Context, kind, project, id string, out any, fn func() error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT doc FROM objects WHERE kind=$1 AND project_id=$2 AND id=$3 FOR UPDATE`, kind, project, id).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return err
		}
		if err := fn(); err != nil {
			return err
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if kind == KCrosswalk {
			if err := CheckCrosswalkRevision(b); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE objects SET doc=$4, updated_at=now() WHERE kind=$1 AND project_id=$2 AND id=$3`, kind, project, id, b); err != nil {
			return constraintErr(err)
		}
		return insertOutbox(ctx, tx, kind, raw, b)
	})
}

func (s *PGStore) Get(ctx context.Context, kind, project, id string, out any) error {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT doc FROM objects WHERE kind=$1 AND project_id=$2 AND id=$3`, kind, project, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (s *PGStore) List(ctx context.Context, kind, project string, q ListQuery, out any) (string, error) {
	args := []any{kind}
	where := []string{"kind=$1"}
	if project != "*" {
		args = append(args, project)
		where = append(where, fmt.Sprintf("project_id=$%d", len(args)))
	}
	if len(q.Where) > 0 {
		keys := make([]string, 0, len(q.Where))
		for k := range q.Where {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		filter := map[string]any{}
		for _, k := range keys {
			filter[k] = q.Where[k]
		}
		b, _ := json.Marshal(filter)
		args = append(args, b)
		where = append(where, fmt.Sprintf("doc @> $%d::jsonb", len(args)))
	}
	order := "ASC"
	cmp := ">"
	if q.Desc {
		order, cmp = "DESC", "<"
	}
	// A cross-project listing is ordered by (project_id, id) and paged by that composite key
	// ("project\x00id"), matching FileStore; ids are only unique within a project.
	orderBy := "id " + order
	if project == "*" {
		orderBy = "project_id " + order + ", id " + order
	}
	if q.After != "" {
		if p, id, ok := strings.Cut(q.After, "\x00"); ok && project == "*" {
			args = append(args, p, id)
			where = append(where, fmt.Sprintf("(project_id, id) %s ($%d, $%d)", cmp, len(args)-1, len(args)))
		} else {
			args = append(args, q.After)
			where = append(where, fmt.Sprintf("id %s $%d", cmp, len(args)))
		}
	}
	limit := q.Limit
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT project_id, id, doc FROM objects WHERE %s ORDER BY %s LIMIT $%d`, strings.Join(where, " AND "), orderBy, len(args)), args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var raws []json.RawMessage
	var keys []string
	for rows.Next() {
		var raw []byte
		var pid, id string
		if err := rows.Scan(&pid, &id, &raw); err != nil {
			return "", err
		}
		raws = append(raws, raw)
		if project == "*" {
			id = pid + "\x00" + id
		}
		keys = append(keys, id)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	next := ""
	if len(raws) > limit {
		raws = raws[:limit]
		next = keys[limit-1]
	}
	return next, json.Unmarshal([]byte("["+joinRaw(raws)+"]"), out)
}

func (s *PGStore) Delete(ctx context.Context, kind, project, id string) error {
	t, err := s.pool.Exec(ctx, `DELETE FROM objects WHERE kind=$1 AND project_id=$2 AND id=$3`, kind, project, id)
	if err == nil && t.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// DeleteProject removes everything of the project in one transaction: its objects, ledger,
// the job documents kept in the global namespace, its idempotency records (scope
// "project|kind|actor") and its pending outbox events (§17.3 deletion cascade).
func (s *PGStore) DeleteProject(ctx context.Context, project string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, q := range []string{
			`DELETE FROM objects WHERE project_id=$1`,
			`DELETE FROM objects WHERE kind='` + KJob + `' AND project_id='` + GlobalProject + `' AND doc->>'project_id' = $1`,
			`DELETE FROM idempotency WHERE starts_with(scope, $1 || '|')`,
			`DELETE FROM outbox WHERE project_id=$1`,
			`DELETE FROM events WHERE project_id=$1`,
		} {
			if _, err := tx.Exec(ctx, q, project); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *PGStore) AppendEvents(ctx context.Context, project string, evs []domain.LedgerEvent) (LedgerResult, error) {
	var res LedgerResult
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		res = LedgerResult{}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "events:"+project); err != nil {
			return err
		}
		// Look up every offset and event id the page names in two set queries, decide in
		// order in memory (the same rules as one-by-one, including duplicates inside the
		// page), then pipeline the inserts: a few round trips per page instead of three per
		// event, which is what bounds stream ingest throughput.
		type offKey struct{ source, partition, offset string }
		type idKey struct{ source, eventID string }
		var oSrc, oPart, oOff, iSrc, iID []string
		seenO, seenI := map[offKey]bool{}, map[idKey]bool{}
		for _, e := range evs {
			if e.Offset != "" {
				if k := (offKey{e.Source, e.Partition, e.Offset}); !seenO[k] {
					seenO[k] = true
					oSrc, oPart, oOff = append(oSrc, e.Source), append(oPart, e.Partition), append(oOff, e.Offset)
				}
			}
			if k := (idKey{e.Source, e.EventID}); !seenI[k] {
				seenI[k] = true
				iSrc, iID = append(iSrc, e.Source), append(iID, e.EventID)
			}
		}
		byOff := map[offKey]string{}
		if len(oSrc) > 0 {
			rows, err := tx.Query(ctx, `SELECT e.source, e.partition, e."offset", e.content_digest FROM events e
				JOIN unnest($2::text[], $3::text[], $4::text[]) AS k(source, partition, "offset")
				ON e.source = k.source AND e.partition = k.partition AND e."offset" = k."offset"
				WHERE e.project_id = $1`, project, oSrc, oPart, oOff)
			if err != nil {
				return err
			}
			for rows.Next() {
				var k offKey
				var cd string
				if err := rows.Scan(&k.source, &k.partition, &k.offset, &cd); err != nil {
					rows.Close()
					return err
				}
				byOff[k] = cd
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		byID := map[idKey]string{}
		if len(iSrc) > 0 {
			rows, err := tx.Query(ctx, `SELECT e.source, e.event_id, e.content_digest FROM events e
				JOIN unnest($2::text[], $3::text[]) AS k(source, event_id)
				ON e.source = k.source AND e.event_id = k.event_id
				WHERE e.project_id = $1 AND NOT e.redelivery`, project, iSrc, iID)
			if err != nil {
				return err
			}
			for rows.Next() {
				var k idKey
				var cd string
				if err := rows.Scan(&k.source, &k.eventID, &cd); err != nil {
					rows.Close()
					return err
				}
				byID[k] = cd
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		type pending struct {
			e          domain.LedgerEvent
			redelivery bool
		}
		var toInsert []pending
		for _, e := range evs {
			e.ProjectID = project
			ok := offKey{e.Source, e.Partition, e.Offset}
			if e.Offset != "" {
				if cd, found := byOff[ok]; found {
					if cd != e.ContentDigest {
						res.Conflicts = append(res.Conflicts, e)
					} else {
						res.Duplicates++
					}
					continue
				}
			}
			ik := idKey{e.Source, e.EventID}
			redelivery := false
			if cd, found := byID[ik]; found {
				if cd != e.ContentDigest {
					res.Conflicts = append(res.Conflicts, e)
					continue
				}
				res.Redelivered++
				if e.Offset == "" {
					continue
				}
				redelivery = true
			}
			if e.Offset != "" {
				byOff[ok] = e.ContentDigest
			}
			if !redelivery {
				byID[ik] = e.ContentDigest
			}
			toInsert = append(toInsert, pending{e, redelivery})
		}
		if len(toInsert) == 0 {
			return nil
		}
		var b pgx.Batch
		for _, p := range toInsert {
			var off any
			if p.e.Offset != "" {
				off = p.e.Offset
			}
			doc, _ := json.Marshal(p.e.Event)
			b.Queue(`INSERT INTO events(project_id, source, partition, "offset", event_id, content_digest, digest, entity_type, observed_time, batch_id, redelivery, doc)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING seq`,
				project, p.e.Source, p.e.Partition, off, p.e.EventID, p.e.ContentDigest, p.e.Digest, p.e.EntityType, p.e.ObservedTime, p.e.BatchID, p.redelivery, doc)
		}
		br := tx.SendBatch(ctx, &b)
		for _, p := range toInsert {
			e := p.e
			if err := br.QueryRow().Scan(&e.Seq); err != nil {
				_ = br.Close()
				return err
			}
			if !p.redelivery {
				res.Inserted = append(res.Inserted, e)
			}
		}
		return br.Close()
	})
	return res, err
}

func (s *PGStore) ListEvents(ctx context.Context, project string, f EventFilter) ([]domain.LedgerEvent, error) {
	args := []any{project, f.AfterSeq}
	q := `SELECT seq, source, partition, coalesce("offset",''), event_id, content_digest, digest, entity_type, observed_time, batch_id, doc FROM events WHERE project_id=$1 AND seq > $2 AND NOT redelivery`
	if len(f.Sources) > 0 {
		args = append(args, f.Sources)
		q += ` AND source = ANY($3)`
	}
	q += ` ORDER BY seq`
	if f.Limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", f.Limit)
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.LedgerEvent
	for rows.Next() {
		e := domain.LedgerEvent{ProjectID: project}
		var doc []byte
		if err := rows.Scan(&e.Seq, &e.Source, &e.Partition, &e.Offset, &e.EventID, &e.ContentDigest, &e.Digest, &e.EntityType, &e.ObservedTime, &e.BatchID, &doc); err != nil {
			return nil, err
		}
		e.Event = doc
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PGStore) PurgeEvents(ctx context.Context, project, source string, seqs []int64) (int, error) {
	if len(seqs) == 0 {
		return 0, nil
	}
	t, err := s.pool.Exec(ctx, `DELETE FROM events WHERE project_id=$1 AND source=$2 AND seq = ANY($3) AND NOT redelivery`, project, source, seqs)
	if err != nil {
		return 0, err
	}
	return int(t.RowsAffected()), nil
}

func (s *PGStore) CommitCheckpoint(ctx context.Context, project string, cp domain.Checkpoint, expectedSeq int64) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT doc FROM objects WHERE kind=$1 AND project_id=$2 AND id=$3 FOR UPDATE`, KCheckpoint, project, cp.ID).Scan(&raw)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if expectedSeq != 0 {
				return ErrConflict
			}
		case err != nil:
			return err
		default:
			var cur domain.Checkpoint
			_ = json.Unmarshal(raw, &cur)
			if cur.Seq != expectedSeq {
				return ErrConflict
			}
		}
		cp.Seq = expectedSeq + 1
		b, _ := json.Marshal(cp)
		_, err = tx.Exec(ctx, `INSERT INTO objects(kind, project_id, id, doc) VALUES ($1,$2,$3,$4)
			ON CONFLICT (kind, project_id, id) DO UPDATE SET doc=EXCLUDED.doc, updated_at=now()`, KCheckpoint, project, cp.ID, b)
		return err
	})
}

func (s *PGStore) AcquireLease(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	t, err := s.pool.Exec(ctx, `INSERT INTO leases(name, owner, expires) VALUES ($1,$2, now() + $3::interval)
		ON CONFLICT (name) DO UPDATE SET owner=EXCLUDED.owner, expires=EXCLUDED.expires
		WHERE leases.owner = EXCLUDED.owner OR leases.expires < now()`, name, owner, fmt.Sprintf("%d milliseconds", ttl.Milliseconds()))
	if err != nil {
		return false, err
	}
	return t.RowsAffected() == 1, nil
}

func (s *PGStore) ReleaseLease(ctx context.Context, name, owner string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM leases WHERE name=$1 AND owner=$2`, name, owner)
	return err
}

func (s *PGStore) AppendAudit(ctx context.Context, e domain.AuditEvent) (domain.AuditEvent, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE audit_events IN EXCLUSIVE MODE`); err != nil {
			return err
		}
		var prev string
		var seq int64
		err := tx.QueryRow(ctx, `SELECT seq, hash FROM audit_events ORDER BY seq DESC LIMIT 1`).Scan(&seq, &prev)
		if errors.Is(err, pgx.ErrNoRows) {
			// Every event was pruned: the chain continues from the checkpoint.
			cp, cerr := auditCheckpointTx(ctx, tx)
			if cerr != nil {
				return cerr
			}
			seq, prev, err = cp.Seq, cp.Hash, nil
		}
		if err != nil {
			return err
		}
		e.Seq = seq + 1
		if e.Time.IsZero() {
			e.Time = time.Now().UTC()
		}
		e = sealAudit(prev, e)
		b, _ := json.Marshal(e)
		_, err = tx.Exec(ctx, `INSERT INTO audit_events(seq, project_id, doc, hash) VALUES ($1,$2,$3,$4)`, e.Seq, e.ProjectID, b, e.Hash)
		return err
	})
	return e, err
}

func (s *PGStore) ListAudit(ctx context.Context, project string, afterSeq int64, limit int) ([]domain.AuditEvent, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	rows, err := s.pool.Query(ctx, `SELECT doc FROM audit_events WHERE ($1='*' OR project_id=$1) AND seq > $2 ORDER BY seq LIMIT $3`, project, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.AuditEvent
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var a domain.AuditEvent
		_ = json.Unmarshal(raw, &a)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PGStore) ClaimIdempotency(ctx context.Context, scope, key, inputHash, jobID string) (string, error) {
	var h, j string
	err := s.pool.QueryRow(ctx, `INSERT INTO idempotency(scope, key, input_hash, job_id) VALUES ($1,$2,$3,$4)
		ON CONFLICT (scope, key) DO UPDATE SET scope=EXCLUDED.scope RETURNING input_hash, job_id`, scope, key, inputHash, jobID).Scan(&h, &j)
	if err != nil {
		return "", err
	}
	if h != inputHash {
		return "", ErrConflict
	}
	return j, nil
}

// backupStageHook is called after each table a PostgreSQL backup streamed (tests only).
var backupStageHook func(table string)

// Backup streams a logical JSON backup (objects, ledger, audit chain and checkpoint,
// idempotency) read inside one REPEATABLE READ, read-only transaction: every table is read
// from the same snapshot, so the backup is transactionally consistent while writers go on,
// and rows are written as they are read instead of being collected in memory. Physical
// backups and PITR are the PostgreSQL profile's job (deploy/compose/pitr.yml).
func (s *PGStore) Backup(ctx context.Context, w io.Writer) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	cp, err := auditCheckpointTx(ctx, tx)
	if err != nil {
		return err
	}
	b := newBackupStream(w, time.Now().UTC(), &cp)
	each := func(field, q string, scan func(pgx.Rows) (any, error)) error {
		rows, err := tx.Query(ctx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		b.open(field)
		for rows.Next() {
			v, err := scan(rows)
			if err != nil {
				return err
			}
			b.item(v)
		}
		b.close()
		if err := rows.Err(); err != nil {
			return err
		}
		if backupStageHook != nil {
			backupStageHook(field)
		}
		return nil
	}
	if err := each("objects", `SELECT kind, project_id, id, doc FROM objects ORDER BY kind, project_id, id`, func(r pgx.Rows) (any, error) {
		var o snapObj
		var raw []byte
		err := r.Scan(&o.Kind, &o.Project, &o.ID, &raw)
		o.Doc = raw
		return o, err
	}); err != nil {
		return err
	}
	if err := each("events", `SELECT seq, project_id, source, partition, coalesce("offset",''), event_id, content_digest, digest, entity_type, observed_time, batch_id, doc
		FROM events WHERE NOT redelivery ORDER BY seq`, func(r pgx.Rows) (any, error) {
		var e domain.LedgerEvent
		var doc []byte
		err := r.Scan(&e.Seq, &e.ProjectID, &e.Source, &e.Partition, &e.Offset, &e.EventID, &e.ContentDigest, &e.Digest, &e.EntityType, &e.ObservedTime, &e.BatchID, &doc)
		e.Event = doc
		return e, err
	}); err != nil {
		return err
	}
	if err := each("audit", `SELECT doc FROM audit_events ORDER BY seq`, func(r pgx.Rows) (any, error) {
		var raw []byte
		if err := r.Scan(&raw); err != nil {
			return nil, err
		}
		return json.RawMessage(raw), nil
	}); err != nil {
		return err
	}
	if err := each("audit_anchors", `SELECT doc FROM audit_anchors ORDER BY id`, func(r pgx.Rows) (any, error) {
		var raw []byte
		if err := r.Scan(&raw); err != nil {
			return nil, err
		}
		return json.RawMessage(raw), nil
	}); err != nil {
		return err
	}
	if err := each("idempotency_rows", `SELECT scope, key, input_hash, job_id FROM idempotency ORDER BY scope, key`, func(r pgx.Rows) (any, error) {
		var row idemRow
		err := r.Scan(&row.Scope, &row.Key, &row.InputHash, &row.JobID)
		return row, err
	}); err != nil {
		return err
	}
	return b.finish()
}

func (s *PGStore) Restore(ctx context.Context, r io.Reader) error {
	d, err := decodeBackup(ctx, r)
	if err != nil {
		return err
	}
	rows := d.IdemRows
	for k, v := range d.Idem { // FileStore backups keep scope and key joined
		scope, key := splitIdemKey(k)
		rows = append(rows, idemRow{Scope: scope, Key: key, InputHash: v[0], JobID: v[1]})
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, t := range []string{"objects", "events", "audit_events", "idempotency", "leases", "outbox", "audit_checkpoint", "audit_anchors"} {
			if _, err := tx.Exec(ctx, "DELETE FROM "+t); err != nil {
				return err
			}
		}
		for _, o := range d.Objects {
			if _, err := tx.Exec(ctx, `INSERT INTO objects(kind, project_id, id, doc) VALUES ($1,$2,$3,$4)`, o.Kind, o.Project, o.ID, []byte(o.Doc)); err != nil {
				return err
			}
		}
		for _, e := range d.Events {
			var off any
			if e.Offset != "" {
				off = e.Offset
			}
			if _, err := tx.Exec(ctx, `INSERT INTO events(seq, project_id, source, partition, "offset", event_id, content_digest, digest, entity_type, observed_time, batch_id, doc)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, e.Seq, e.ProjectID, e.Source, e.Partition, off, e.EventID, e.ContentDigest, e.Digest, e.EntityType, e.ObservedTime, e.BatchID, []byte(e.Event)); err != nil {
				return err
			}
		}
		for _, a := range d.Audit {
			b, _ := json.Marshal(a)
			if _, err := tx.Exec(ctx, `INSERT INTO audit_events(seq, project_id, doc, hash) VALUES ($1,$2,$3,$4)`, a.Seq, a.ProjectID, b, a.Hash); err != nil {
				return err
			}
		}
		for _, row := range rows {
			if _, err := tx.Exec(ctx, `INSERT INTO idempotency(scope, key, input_hash, job_id) VALUES ($1,$2,$3,$4) ON CONFLICT (scope, key) DO NOTHING`, row.Scope, row.Key, row.InputHash, row.JobID); err != nil {
				return err
			}
		}
		if d.Checkpoint != nil && d.Checkpoint.Seq > 0 {
			cb, _ := json.Marshal(d.Checkpoint)
			if _, err := tx.Exec(ctx, `INSERT INTO audit_checkpoint(id, doc) VALUES (1, $1)`, cb); err != nil {
				return err
			}
		}
		for _, a := range d.Anchors {
			ab, _ := json.Marshal(a)
			if _, err := tx.Exec(ctx, `INSERT INTO audit_anchors(seq, doc) VALUES ($1, $2)`, a.Seq, ab); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `SELECT setval('events_seq_seq', GREATEST((SELECT coalesce(max(seq),0) FROM events),1)); SELECT setval('audit_events_seq_seq', GREATEST((SELECT coalesce(max(seq),0) FROM audit_events),1))`)
		return err
	})
}

func (s *PGStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *PGStore) Close() error                   { s.pool.Close(); return nil }

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func auditCheckpointTx(ctx context.Context, q queryRower) (AuditCheckpoint, error) {
	var cp AuditCheckpoint
	var raw []byte
	err := q.QueryRow(ctx, `SELECT doc FROM audit_checkpoint WHERE id = 1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return cp, nil
	}
	if err != nil {
		return cp, err
	}
	return cp, json.Unmarshal(raw, &cp)
}

func (s *PGStore) AuditCheckpoint(ctx context.Context) (AuditCheckpoint, error) {
	return auditCheckpointTx(ctx, s.pool)
}

func (s *PGStore) PruneAudit(ctx context.Context, cp AuditCheckpoint) (int, error) {
	n := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE audit_events IN EXCLUSIVE MODE`); err != nil {
			return err
		}
		cur, err := auditCheckpointTx(ctx, tx)
		if err != nil {
			return err
		}
		if cp.Seq <= cur.Seq {
			return fmt.Errorf("%w: checkpoint seq %d does not advance the current checkpoint (seq %d)", ErrConflict, cp.Seq, cur.Seq)
		}
		var h string
		if err := tx.QueryRow(ctx, `SELECT hash FROM audit_events WHERE seq = $1`, cp.Seq).Scan(&h); errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: audit event %d not found", ErrNotFound, cp.Seq)
		} else if err != nil {
			return err
		}
		if h != cp.Hash {
			return fmt.Errorf("%w: checkpoint hash does not match audit event %d", ErrConflict, cp.Seq)
		}
		t, err := tx.Exec(ctx, `DELETE FROM audit_events WHERE seq <= $1`, cp.Seq)
		if err != nil {
			return err
		}
		n = int(t.RowsAffected())
		if _, err := tx.Exec(ctx, `DELETE FROM audit_anchors WHERE seq < $1`, cp.Seq); err != nil {
			return err
		}
		b, _ := json.Marshal(cp)
		_, err = tx.Exec(ctx, `INSERT INTO audit_checkpoint(id, doc) VALUES (1, $1) ON CONFLICT (id) DO UPDATE SET doc = EXCLUDED.doc`, b)
		return err
	})
	return n, err
}

func (s *PGStore) AuditHead(ctx context.Context) (int64, string, error) {
	var seq int64
	var hash string
	err := s.pool.QueryRow(ctx, `SELECT seq, hash FROM audit_events ORDER BY seq DESC LIMIT 1`).Scan(&seq, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		cp, err := auditCheckpointTx(ctx, s.pool)
		return cp.Seq, cp.Hash, err
	}
	return seq, hash, err
}

func (s *PGStore) AppendAuditAnchor(ctx context.Context, a AuditAnchor) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Blocks appends, prunes and restores until the anchor is stored next to its event.
		if _, err := tx.Exec(ctx, `LOCK TABLE audit_events IN SHARE MODE`); err != nil {
			return err
		}
		cp, err := auditCheckpointTx(ctx, tx)
		if err != nil {
			return err
		}
		var h string
		found := true
		if err := tx.QueryRow(ctx, `SELECT hash FROM audit_events WHERE seq = $1`, a.Seq).Scan(&h); errors.Is(err, pgx.ErrNoRows) {
			found = false
		} else if err != nil {
			return err
		}
		if err := checkAnchorTarget(a, h, found, cp); err != nil {
			return err
		}
		b, _ := json.Marshal(a)
		_, err = tx.Exec(ctx, `INSERT INTO audit_anchors(seq, doc) VALUES ($1, $2)`, a.Seq, b)
		return err
	})
}

func (s *PGStore) ListAuditAnchors(ctx context.Context) ([]AuditAnchor, error) {
	rows, err := s.pool.Query(ctx, `SELECT doc FROM audit_anchors ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditAnchor
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var a AuditAnchor
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PGStore) RedactAudit(ctx context.Context, seqs []int64) (int, error) {
	if len(seqs) == 0 {
		return 0, nil
	}
	t, err := s.pool.Exec(ctx, `UPDATE audit_events SET doc = (doc - 'detail') || '{"redacted":true}'::jsonb
		WHERE seq = ANY($1) AND coalesce(doc->>'detail_digest','') <> '' AND doc ? 'detail'`, seqs)
	if err != nil {
		return 0, err
	}
	return int(t.RowsAffected()), nil
}

func (s *PGStore) DeleteIdempotency(ctx context.Context, jobIDs []string) (int, error) {
	if len(jobIDs) == 0 {
		return 0, nil
	}
	t, err := s.pool.Exec(ctx, `DELETE FROM idempotency WHERE job_id = ANY($1)`, jobIDs)
	if err != nil {
		return 0, err
	}
	return int(t.RowsAffected()), nil
}

func (s *PGStore) ReadOutbox(ctx context.Context, consumer string, limit int) ([]OutboxEvent, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	rows, err := s.pool.Query(ctx, `SELECT id, project_id, topic, key, payload, created_at FROM outbox
		WHERE id > coalesce((SELECT position FROM outbox_consumers WHERE consumer = $1), 0) ORDER BY id LIMIT $2`, consumer, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OutboxEvent{}
	for rows.Next() {
		var ev OutboxEvent
		var p []byte
		if err := rows.Scan(&ev.ID, &ev.ProjectID, &ev.Topic, &ev.Key, &p, &ev.CreatedAt); err != nil {
			return nil, err
		}
		ev.Payload = p
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *PGStore) AckOutbox(ctx context.Context, consumer string, id int64) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO outbox_consumers(consumer, position) VALUES ($1, $2)
		ON CONFLICT (consumer) DO UPDATE SET position = GREATEST(outbox_consumers.position, EXCLUDED.position)`, consumer, id)
	return err
}

func (s *PGStore) PruneOutbox(ctx context.Context, before time.Time) (int, error) {
	t, err := s.pool.Exec(ctx, `DELETE FROM outbox WHERE created_at < $1
		AND EXISTS (SELECT 1 FROM outbox_consumers) AND id <= (SELECT min(position) FROM outbox_consumers)`, before)
	if err != nil {
		return 0, err
	}
	return int(t.RowsAffected()), nil
}
