// Package storage defines the metadata store contract (spec §7) with two implementations:
// an embedded file-backed store for local/offline mode and PostgreSQL for team profiles.
// Every object is project-scoped: reads with the wrong project return ErrNotFound (IDOR guard).
package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
	// ErrInvalidBackup wraps every reason a backup document is rejected before restore.
	ErrInvalidBackup = errors.New("invalid backup")
)

// Object kinds.
const (
	KProject        = "project"
	KMembership     = "membership"
	KSource         = "source"
	KCheckpoint     = "checkpoint"
	KGap            = "gap"
	KQuarantine     = "quarantine"
	KBatch          = "batch"
	KRuleSet        = "ruleset"
	KCrosswalk      = "crosswalk"
	KCandidate      = "match_candidate"
	KReconciliation = "reconciliation"
	KFinding        = "finding"
	KInvestigation  = "investigation"
	KPlan           = "plan"
	KTrial          = "trial"
	KVerification   = "verification"
	KExperiment     = "experiment"
	KBundle         = "bundle"
	KApproval       = "approval"
	KSchedule       = "schedule"
	KJob            = "job"
	KArtifact       = "artifact"
	KToken          = "token"
	KPlugin         = "plugin"
	KWebhookNonce   = "webhook_nonce"
	// KScheduleAlert holds sanitized schedule result alerts (ids alr_<seq>, gapless per project).
	KScheduleAlert = "schedule_alert"
	// KPluginConformance holds contract-suite runs (global project).
	KPluginConformance = "plugin_conformance"
	// KSnapshotMembers holds, per snapshot source, the entity keys of its latest complete snapshot.
	KSnapshotMembers = "snapshot_members"
	// KCompletenessState is the per-source completeness history (domain.CompletenessState).
	KCompletenessState = "completeness_state"
	KBootstrap         = "bootstrap" // one-time installation markers (global project)
	// KSchemaVersion holds the approved schema versions of a source (id "<source id>|<version>").
	KSchemaVersion = "schema_version"
	// KSourceRevision holds proposed and approved source spec revisions.
	KSourceRevision = "source_revision"
	// KSourceProfile holds the discovered schema/profile of a source (id = source id).
	KSourceProfile = "source_profile"
	// KFindingOccurrence: one immutable record per (reconciliation, finding revision) reported.
	KFindingOccurrence = "finding_occurrence"
)

// GlobalProject is the pseudo project for global objects (tokens, plugins).
const GlobalProject = "_global"

type ListQuery struct {
	// Equality filters on top-level JSON fields.
	Where map[string]any
	After string
	Limit int
	Desc  bool
}

type LedgerResult struct {
	Inserted    []domain.LedgerEvent `json:"-"`
	Duplicates  int                  `json:"duplicates"`
	Redelivered int                  `json:"redelivered"`
	Conflicts   []domain.LedgerEvent `json:"conflicts"`
}

type EventFilter struct {
	Sources  []string
	AfterSeq int64
	Limit    int
}

type Store interface {
	Create(ctx context.Context, kind, project, id string, v any) error
	Put(ctx context.Context, kind, project, id string, v any) error
	// Update applies fn atomically (optimistic in mem, row lock in pg).
	Update(ctx context.Context, kind, project, id string, out any, fn func() error) error
	Get(ctx context.Context, kind, project, id string, out any) error
	List(ctx context.Context, kind, project string, q ListQuery, out any) (next string, err error)
	Delete(ctx context.Context, kind, project, id string) error
	DeleteProject(ctx context.Context, project string) error

	// AppendEvents is the at-least-once event ledger: exact redeliveries are counted,
	// conflicting content for the same offset/event id is returned as conflicts and not stored.
	AppendEvents(ctx context.Context, project string, evs []domain.LedgerEvent) (LedgerResult, error)
	ListEvents(ctx context.Context, project string, f EventFilter) ([]domain.LedgerEvent, error)
	// PurgeEvents deletes the given ledger events (by seq) of one source. Retention decides
	// which events may go: only history superseded by a newer event of the same entity.
	PurgeEvents(ctx context.Context, project, source string, seqs []int64) (int, error)

	// CommitCheckpoint advances a source cursor only when expectedSeq matches (monotonic, restart-safe).
	CommitCheckpoint(ctx context.Context, project string, cp domain.Checkpoint, expectedSeq int64) error

	AcquireLease(ctx context.Context, name, owner string, ttl time.Duration) (bool, error)
	ReleaseLease(ctx context.Context, name, owner string) error

	AppendAudit(ctx context.Context, e domain.AuditEvent) (domain.AuditEvent, error)
	ListAudit(ctx context.Context, project string, afterSeq int64, limit int) ([]domain.AuditEvent, error)

	// Idempotency: returns the existing job id when key+hash match; ErrConflict when the key
	// was used with a different input hash.
	ClaimIdempotency(ctx context.Context, scope, key, inputHash, jobID string) (string, error)
	// DeleteIdempotency removes the idempotency records that point at the given jobs (job
	// retention), so a later request with the same key creates a new job.
	DeleteIdempotency(ctx context.Context, jobIDs []string) (int, error)

	// AuditCheckpoint returns the signed checkpoint behind which the head of the audit chain
	// was pruned (the zero value when nothing was pruned).
	AuditCheckpoint(ctx context.Context) (AuditCheckpoint, error)
	// PruneAudit deletes the audit events up to and including cp.Seq and records cp. cp.Hash
	// must be the hash of event cp.Seq and cp.Seq must lie after the current checkpoint.
	PruneAudit(ctx context.Context, cp AuditCheckpoint) (int, error)
	// RedactAudit removes the detail of the given audit events. Only events whose hash
	// commits to a detail digest are redacted (others are skipped), so the chain still verifies.
	RedactAudit(ctx context.Context, seqs []int64) (int, error)
	// AuditHead returns the seq and hash of the newest audit event (the checkpoint's when
	// every event was pruned; 0 and "" for an empty chain).
	AuditHead(ctx context.Context) (int64, string, error)
	// AppendAuditAnchor stores a signed head anchor. a.Hash must be the hash of event a.Seq
	// (ErrConflict otherwise, ErrNotFound when the event is not in the chain).
	AppendAuditAnchor(ctx context.Context, a AuditAnchor) error
	// ListAuditAnchors returns the stored anchors, oldest first. PruneAudit drops the anchors
	// behind the new checkpoint; Backup and Restore carry them.
	ListAuditAnchors(ctx context.Context) ([]AuditAnchor, error)

	// Outbox (§17.3): state-change events are written in the same transaction as the state.
	// ReadOutbox returns the events after the consumer's acknowledged position (oldest
	// first); events stay readable until acknowledged (at-least-once), so consumers dedup
	// by event id. AckOutbox advances the position monotonically. PruneOutbox deletes
	// events created before the given time that every known consumer acknowledged.
	ReadOutbox(ctx context.Context, consumer string, limit int) ([]OutboxEvent, error)
	AckOutbox(ctx context.Context, consumer string, id int64) error
	PruneOutbox(ctx context.Context, before time.Time) (int, error)

	Backup(ctx context.Context, w io.Writer) error
	Restore(ctx context.Context, r io.Reader) error
	Ping(ctx context.Context) error
	Close() error
}

// AuditHash chains audit events (tamper evidence). It hashes a canonical encoding: the
// free-form detail is re-encoded with sorted keys and no insignificant whitespace, so the
// hash survives a database that re-serialises JSON (PostgreSQL jsonb) and can be recomputed
// from any stored copy of the event. An event that carries a detail digest (every event
// written since audit retention) commits to the digest instead of the detail, so retention
// can redact the detail and the chain still verifies.
func AuditHash(prev string, e domain.AuditEvent) string {
	e.Redacted = false
	if e.DetailDigest != "" {
		e.Detail = nil
		return legacyAuditHash(prev, e)
	}
	e.Detail = canonicalJSON(e.Detail)
	return legacyAuditHash(prev, e)
}

// AuditDetailDigest is the digest an audit event's hash commits to ("" for no detail).
func AuditDetailDigest(detail json.RawMessage) string {
	if len(detail) == 0 {
		return ""
	}
	h := sha256.Sum256(canonicalJSON(detail))
	return "sha256:" + hex.EncodeToString(h[:])
}

// sealAudit fills the digest, prev hash and hash of an event appended after prev.
func sealAudit(prev string, e domain.AuditEvent) domain.AuditEvent {
	e.PrevHash = prev
	e.Redacted = false
	e.DetailDigest = AuditDetailDigest(e.Detail)
	e.Hash = AuditHash(prev, e)
	return e
}

// legacyAuditHash is the pre-canonical hash over the detail bytes as written. Chains written
// before canonical hashing used it; it still verifies them where the bytes were preserved.
func legacyAuditHash(prev string, e domain.AuditEvent) string {
	e.Hash = ""
	e.PrevHash = prev
	b, _ := json.Marshal(e)
	h := sha256.Sum256(append([]byte(prev), b...))
	return hex.EncodeToString(h[:])
}

// auditEventOK reports whether e carries the hash of its own content chained after prev.
func auditEventOK(prev string, e domain.AuditEvent) bool {
	if e.DetailDigest != "" {
		if len(e.Detail) > 0 && AuditDetailDigest(e.Detail) != e.DetailDigest {
			return false
		}
		return e.Hash == AuditHash(prev, e)
	}
	if e.Redacted {
		return false // a pre-digest event cannot be redacted and still verify
	}
	return e.Hash == AuditHash(prev, e) || e.Hash == legacyAuditHash(prev, e)
}

// canonicalJSON re-encodes raw JSON with object keys sorted and numbers kept verbatim.
func canonicalJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	b, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return b
}

// VerifyAuditChain recomputes every hash of a complete audit chain: it must start at the
// genesis (seq 1, empty prev_hash), have strictly increasing seq, link each prev_hash to the
// previous hash, and carry the hash of its own canonical content. An edited, spliced or
// head-truncated chain fails. A chain cut at the tail is still a valid chain; restores
// record the replaced head in an ops.restore event for that reason.
func VerifyAuditChain(audit []domain.AuditEvent) error {
	return VerifyAuditChainFrom(AuditCheckpoint{}, audit)
}

// VerifyAuditChainFrom verifies an audit chain whose head was pruned behind cp: the first
// event must follow cp.Seq and link to cp.Hash. With the zero checkpoint it is
// VerifyAuditChain. The checkpoint's own signature is verified by the caller (service).
func VerifyAuditChainFrom(cp AuditCheckpoint, audit []domain.AuditEvent) error {
	prev := cp.Hash
	for i, e := range audit {
		if i == 0 && cp.Seq == 0 && (e.Seq != 1 || e.PrevHash != "") {
			return fmt.Errorf("audit chain does not start at the genesis event (first seq %d)", e.Seq)
		}
		if i == 0 && cp.Seq > 0 && e.Seq <= cp.Seq {
			return fmt.Errorf("audit event seq %d lies behind the checkpoint (seq %d)", e.Seq, cp.Seq)
		}
		if i > 0 && e.Seq <= audit[i-1].Seq {
			return fmt.Errorf("audit seq not increasing at seq %d", e.Seq)
		}
		if e.PrevHash != prev {
			return fmt.Errorf("audit hash chain broken at seq %d", e.Seq)
		}
		if !auditEventOK(prev, e) {
			return fmt.Errorf("audit event seq %d does not match its hash", e.Seq)
		}
		prev = e.Hash
	}
	return nil
}

// decodeBackup parses and validates a backup document before anything is replaced: the
// version must be supported and the audit events must form an unbroken, recomputed hash
// chain from the genesis event (VerifyAuditChain), so a backup with edited, removed or
// reordered audit entries is refused.
//
// A backup whose audit chain was pruned carries the audit checkpoint: the chain must link to
// it, and the checkpoint's signature must pass the verifier the caller put on the context
// (WithCheckpointVerifier); without one such a backup is refused. Signed audit anchors in the
// backup must pass the anchor verifier (WithAnchorVerifier) and match the restored chain.
func decodeBackup(ctx context.Context, r io.Reader) (backupDoc, error) {
	var d backupDoc
	if err := json.NewDecoder(r).Decode(&d); err != nil {
		return d, fmt.Errorf("%w: %v", ErrInvalidBackup, err)
	}
	if d.Version != 1 {
		return d, fmt.Errorf("%w: unsupported backup version %d", ErrInvalidBackup, d.Version)
	}
	var cp AuditCheckpoint
	if d.Checkpoint != nil {
		cp = *d.Checkpoint
	}
	if cp.Seq > 0 {
		verify, _ := ctx.Value(cpVerifierKey{}).(func(AuditCheckpoint) error)
		if verify == nil {
			return d, fmt.Errorf("%w: the audit chain was pruned behind a checkpoint that cannot be verified here", ErrInvalidBackup)
		}
		if err := verify(cp); err != nil {
			return d, fmt.Errorf("%w: audit checkpoint: %v", ErrInvalidBackup, err)
		}
	}
	if err := VerifyAuditChainFrom(cp, d.Audit); err != nil {
		return d, fmt.Errorf("%w: %v", ErrInvalidBackup, err)
	}
	if err := verifyBackupAnchors(ctx, cp, d); err != nil {
		return d, err
	}
	return d, nil
}

type cpVerifierKey struct{}

// WithCheckpointVerifier returns a context under which Restore accepts a backup whose audit
// chain starts at a checkpoint that verify accepts (the deployment key's signature).
func WithCheckpointVerifier(ctx context.Context, verify func(AuditCheckpoint) error) context.Context {
	return context.WithValue(ctx, cpVerifierKey{}, verify)
}

// idemRow is one idempotency record with scope and key kept apart (PostgreSQL backups).
type idemRow struct {
	Scope     string `json:"scope"`
	Key       string `json:"key"`
	InputHash string `json:"input_hash"`
	JobID     string `json:"job_id"`
}

// splitIdemKey splits a FileStore idempotency key "project|kind|actor|key" into the scope
// used by the job service (project|kind|actor) and the client key.
func splitIdemKey(k string) (scope, key string) {
	parts := strings.SplitN(k, "|", 4)
	if len(parts) < 4 {
		return k, ""
	}
	return strings.Join(parts[:3], "|"), parts[3]
}
