package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// AuditAnchor is a signed statement that the audit chain had head Seq with hash Hash at
// Time. The hash chain alone is tamper-evident only against someone who cannot write the
// store: with write access every event can be edited and every later hash recomputed. An
// anchor is signed with the deployment's Ed25519 key (the bundle signing key), which the
// store never holds, so history up to an anchor cannot be rewritten without the key.
// Anchors are kept apart from the chain (they are not audit events); PublicKey names the
// signer so that anchors made before a key rotation stay verifiable against the list of
// trusted keys.
type AuditAnchor struct {
	Seq       int64     `json:"seq"`
	Hash      string    `json:"hash"`
	Time      time.Time `json:"time"`
	Reason    string    `json:"reason"` // interval | on_demand | backup | restore | shutdown
	KeyID     string    `json:"key_id"`
	PublicKey string    `json:"public_key"`
	Signature string    `json:"signature"`
}

// SigningPayload is the canonical byte string the anchor signature covers.
func (a AuditAnchor) SigningPayload() []byte {
	b, _ := json.Marshal(map[string]any{"v": "sf-audit-anchor-1", "seq": a.Seq, "hash": a.Hash,
		"time": a.Time.UTC().Format(time.RFC3339Nano), "reason": a.Reason, "key_id": a.KeyID, "public_key": a.PublicKey})
	return b
}

// CheckAuditAnchors checks that the chain (verified from cp with VerifyAuditChainFrom) still
// carries the head every anchor recorded: the event at the anchor's seq must have the
// anchor's hash. An anchor at the checkpoint's seq is compared with the checkpoint, anchors
// behind it are covered by the signed checkpoint. A chain that ends before an anchor lost
// events. The anchors' signatures are checked by the caller (the service holds the keys).
func CheckAuditAnchors(cp AuditCheckpoint, audit []domain.AuditEvent, anchors []AuditAnchor) error {
	bySeq := make(map[int64]string, len(audit))
	var last int64
	for _, e := range audit {
		bySeq[e.Seq] = e.Hash
		last = e.Seq
	}
	if last == 0 {
		last = cp.Seq
	}
	for _, a := range anchors {
		switch h, ok := bySeq[a.Seq]; {
		case a.Seq < cp.Seq:
			continue
		case a.Seq == cp.Seq && cp.Seq > 0:
			if a.Hash != cp.Hash {
				return fmt.Errorf("signed anchor at seq %d does not match the audit checkpoint: history was rewritten", a.Seq)
			}
		case a.Seq > last:
			return fmt.Errorf("audit chain ends at seq %d before the signed anchor at seq %d: events were removed", last, a.Seq)
		case !ok:
			return fmt.Errorf("audit event seq %d covered by a signed anchor is missing", a.Seq)
		case h != a.Hash:
			return fmt.Errorf("audit event seq %d does not match the signed anchor at seq %d: history was rewritten", a.Seq, a.Seq)
		}
	}
	return nil
}

// checkAnchorTarget validates a new anchor against the chain: hash is the stored hash of
// event seq ("" when the event is not stored), cp the current checkpoint.
func checkAnchorTarget(a AuditAnchor, hash string, found bool, cp AuditCheckpoint) error {
	if a.Seq <= 0 {
		return fmt.Errorf("%w: anchor seq %d", ErrConflict, a.Seq)
	}
	if !found {
		if a.Seq != cp.Seq || cp.Seq == 0 {
			return fmt.Errorf("%w: audit event %d not found", ErrNotFound, a.Seq)
		}
		hash = cp.Hash
	}
	if hash != a.Hash {
		return fmt.Errorf("%w: anchor hash does not match audit event %d", ErrConflict, a.Seq)
	}
	return nil
}

type anchorVerifierKey struct{}

// WithAnchorVerifier returns a context under which Restore accepts a backup carrying audit
// anchors whose signatures verify accepts (the deployment's trusted keys). Without one a
// backup with anchors is refused.
func WithAnchorVerifier(ctx context.Context, verify func(AuditAnchor) error) context.Context {
	return context.WithValue(ctx, anchorVerifierKey{}, verify)
}

// verifyBackupAnchors checks the anchors of a backup: their signatures with the verifier on
// ctx, and that the backup's chain still matches them.
func verifyBackupAnchors(ctx context.Context, cp AuditCheckpoint, d backupDoc) error {
	if len(d.Anchors) == 0 {
		return nil
	}
	verify, _ := ctx.Value(anchorVerifierKey{}).(func(AuditAnchor) error)
	if verify == nil {
		return fmt.Errorf("%w: the backup carries signed audit anchors that cannot be verified here", ErrInvalidBackup)
	}
	for _, a := range d.Anchors {
		if err := verify(a); err != nil {
			return fmt.Errorf("%w: audit anchor at seq %d: %v", ErrInvalidBackup, a.Seq, err)
		}
	}
	if err := CheckAuditAnchors(cp, d.Audit, d.Anchors); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidBackup, err)
	}
	return nil
}
