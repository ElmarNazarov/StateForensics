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
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	return &PGStore{pool: pool}, nil
}

var _ = stdlib.GetDefaultDriver

func isUnique(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

func (s *PGStore) Create(ctx context.Context, kind, project, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO objects(kind, project_id, id, doc) VALUES ($1,$2,$3,$4)`, kind, project, id, b)
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

func (s *PGStore) Put(ctx context.Context, kind, project, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO objects(kind, project_id, id, doc) VALUES ($1,$2,$3,$4)
		ON CONFLICT (kind, project_id, id) DO UPDATE SET doc = EXCLUDED.doc, updated_at = now()`, kind, project, id, b)
	return err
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
		_, err = tx.Exec(ctx, `UPDATE objects SET doc=$4, updated_at=now() WHERE kind=$1 AND project_id=$2 AND id=$3`, kind, project, id, b)
		return err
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

func (s *PGStore) DeleteProject(ctx context.Context, project string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM objects WHERE project_id=$1`, project); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM events WHERE project_id=$1`, project)
		return err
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
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		e.Seq = seq + 1
		if e.Time.IsZero() {
			e.Time = time.Now().UTC()
		}
		e.PrevHash = prev
		e.Hash = AuditHash(prev, e)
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

// Backup writes a logical JSON backup (objects, events, audit). Production deployments
// should additionally use pg_dump/PITR (see docs/guides/operations.md).
func (s *PGStore) Backup(ctx context.Context, w io.Writer) error {
	d := backupDoc{Version: 1, Taken: time.Now().UTC(), Idem: map[string][2]string{}}
	rows, err := s.pool.Query(ctx, `SELECT kind, project_id, id, doc FROM objects ORDER BY kind, project_id, id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var o snapObj
		var raw []byte
		if err := rows.Scan(&o.Kind, &o.Project, &o.ID, &raw); err != nil {
			rows.Close()
			return err
		}
		o.Doc = raw
		d.Objects = append(d.Objects, o)
	}
	rows.Close()
	projects := map[string]bool{}
	for _, o := range d.Objects {
		projects[o.Project] = true
	}
	for p := range projects {
		evs, err := s.ListEvents(ctx, p, EventFilter{})
		if err != nil {
			return err
		}
		d.Events = append(d.Events, evs...)
	}
	// ListAudit returns at most 1000 events per call: page through the whole chain.
	var after int64
	for {
		page, err := s.ListAudit(ctx, "*", after, 1000)
		if err != nil {
			return err
		}
		d.Audit = append(d.Audit, page...)
		if len(page) < 1000 {
			break
		}
		after = page[len(page)-1].Seq
	}
	irows, err := s.pool.Query(ctx, `SELECT scope, key, input_hash, job_id FROM idempotency ORDER BY scope, key`)
	if err != nil {
		return err
	}
	for irows.Next() {
		var r idemRow
		if err := irows.Scan(&r.Scope, &r.Key, &r.InputHash, &r.JobID); err != nil {
			irows.Close()
			return err
		}
		d.IdemRows = append(d.IdemRows, r)
	}
	irows.Close()
	if err := irows.Err(); err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(d)
}

func (s *PGStore) Restore(ctx context.Context, r io.Reader) error {
	d, err := decodeBackup(r)
	if err != nil {
		return err
	}
	rows := d.IdemRows
	for k, v := range d.Idem { // FileStore backups keep scope and key joined
		scope, key := splitIdemKey(k)
		rows = append(rows, idemRow{Scope: scope, Key: key, InputHash: v[0], JobID: v[1]})
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, t := range []string{"objects", "events", "audit_events", "idempotency", "leases"} {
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
		_, err := tx.Exec(ctx, `SELECT setval('events_seq_seq', GREATEST((SELECT coalesce(max(seq),0) FROM events),1)); SELECT setval('audit_events_seq_seq', GREATEST((SELECT coalesce(max(seq),0) FROM audit_events),1))`)
		return err
	})
}

func (s *PGStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *PGStore) Close() error                   { s.pool.Close(); return nil }
