// Package storage defines the metadata store contract (spec §7) with two implementations:
// an embedded file-backed store for local/offline mode and PostgreSQL for team profiles.
// Every object is project-scoped: reads with the wrong project return ErrNotFound (IDOR guard).
package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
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
	KBundle         = "bundle"
	KApproval       = "approval"
	KSchedule       = "schedule"
	KJob            = "job"
	KArtifact       = "artifact"
	KToken          = "token"
	KPlugin         = "plugin"
	KWebhookNonce   = "webhook_nonce"
	// KSnapshotMembers holds, per snapshot source, the entity keys of its latest complete snapshot.
	KSnapshotMembers = "snapshot_members"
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
	PurgeEvents(ctx context.Context, project, source string, olderThan time.Time) (int, error)

	// CommitCheckpoint advances a source cursor only when expectedSeq matches (monotonic, restart-safe).
	CommitCheckpoint(ctx context.Context, project string, cp domain.Checkpoint, expectedSeq int64) error

	AcquireLease(ctx context.Context, name, owner string, ttl time.Duration) (bool, error)
	ReleaseLease(ctx context.Context, name, owner string) error

	AppendAudit(ctx context.Context, e domain.AuditEvent) (domain.AuditEvent, error)
	ListAudit(ctx context.Context, project string, afterSeq int64, limit int) ([]domain.AuditEvent, error)

	// Idempotency: returns the existing job id when key+hash match; ErrConflict when the key
	// was used with a different input hash.
	ClaimIdempotency(ctx context.Context, scope, key, inputHash, jobID string) (string, error)

	Backup(ctx context.Context, w io.Writer) error
	Restore(ctx context.Context, r io.Reader) error
	Ping(ctx context.Context) error
	Close() error
}

// AuditHash chains audit events (tamper evidence).
func AuditHash(prev string, e domain.AuditEvent) string {
	e.Hash = ""
	e.PrevHash = prev
	b, _ := json.Marshal(e)
	h := sha256.Sum256(append([]byte(prev), b...))
	return hex.EncodeToString(h[:])
}
