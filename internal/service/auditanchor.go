package service

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/stateforensics/stateforensics/internal/storage"
)

// DefaultAuditAnchorInterval is how often workers sign the audit chain head
// (SF_AUDIT_ANCHOR_INTERVAL). History written since the latest anchor is protected by the
// hash links only, so the interval bounds what someone with database write access could
// rewrite undetected.
const DefaultAuditAnchorInterval = 15 * time.Minute

// Audit verification statuses.
const (
	// AuditVerified: the chain verifies and matches every signed anchor and checkpoint;
	// UnanchoredEvents counts the events after the latest anchor.
	AuditVerified = "verified"
	// AuditUnanchored: the hash chain verifies but no signed anchor covers it, so a rewrite
	// with recomputed hashes would not be detected.
	AuditUnanchored = "unanchored"
	// AuditTampered: the chain is broken, or does not match a signed anchor or checkpoint, or
	// an anchor or checkpoint signature does not verify.
	AuditTampered = "tampered"
	// AuditKeyUnavailable: the deployment signing key cannot be loaded, so anchors and
	// checkpoints cannot be verified (or made).
	AuditKeyUnavailable = "key_unavailable"
)

// AuditVerification is the result of verifying the stored audit trail (GET
// /v1/ops/audit/verify, `stateforensics audit verify`).
type AuditVerification struct {
	Status string `json:"status"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
	// Events is the number of stored events; HeadSeq/HeadHash the newest one.
	Events   int    `json:"events"`
	HeadSeq  int64  `json:"head_seq"`
	HeadHash string `json:"head_hash,omitempty"`
	// CheckpointSeq is the retention checkpoint the chain starts after (0: from genesis).
	CheckpointSeq int64 `json:"checkpoint_seq"`
	// Anchors counts the anchors signed by a trusted key; UntrustedAnchors those signed by a
	// key this deployment does not trust (ignored, never counted as proof).
	Anchors          int `json:"anchors"`
	UntrustedAnchors int `json:"untrusted_anchors"`
	// AnchoredSeq is the head the latest trusted anchor signed; UnanchoredEvents the events
	// after it (protected by the hash links only).
	AnchoredSeq      int64      `json:"anchored_seq"`
	AnchoredAt       *time.Time `json:"anchored_at,omitempty"`
	AnchorKeyID      string     `json:"anchor_key_id,omitempty"`
	UnanchoredEvents int        `json:"unanchored_events"`
	// KeyID is the deployment's current signing key.
	KeyID string `json:"key_id,omitempty"`
}

// trustedAuditKeys returns the public keys whose anchors and checkpoints this deployment
// accepts, by key id: the current signing key and the previous keys listed in
// Cfg.TrustedAuditKeys (SF_AUDIT_TRUSTED_KEYS) after a rotation.
func (s *Service) trustedAuditKeys(ctx context.Context) (map[string]ed25519.PublicKey, string, error) {
	_, pk, err := s.keys(ctx)
	if err != nil {
		return nil, "", err
	}
	cur, err := checkpointKeyID(pk)
	if err != nil {
		return nil, "", err
	}
	out := map[string]ed25519.PublicKey{}
	for _, k := range append([]string{pk}, s.Cfg.TrustedAuditKeys...) {
		id, err := checkpointKeyID(k)
		if err != nil {
			return nil, "", fmt.Errorf("trusted audit key: %w", err)
		}
		raw, _ := base64.StdEncoding.DecodeString(k)
		out[id] = ed25519.PublicKey(raw)
	}
	return out, cur, nil
}

// verifyAnchor checks an anchor's signature against the trusted keys. trusted is false (and
// err nil) for an anchor signed by a key that is not trusted.
func verifyAnchor(keys map[string]ed25519.PublicKey, a storage.AuditAnchor) (trusted bool, err error) {
	id, err := checkpointKeyID(a.PublicKey)
	if err != nil {
		return false, fmt.Errorf("anchor at seq %d: %w", a.Seq, err)
	}
	if id != a.KeyID {
		return false, fmt.Errorf("anchor at seq %d names key %q but carries the public key of %q", a.Seq, a.KeyID, id)
	}
	pub, ok := keys[id]
	if !ok {
		return false, nil
	}
	sig, err := base64.StdEncoding.DecodeString(a.Signature)
	if err != nil || !ed25519.Verify(pub, a.SigningPayload(), sig) {
		return true, fmt.Errorf("signature of the anchor at seq %d does not verify", a.Seq)
	}
	return true, nil
}

// VerifyAuditAnchor checks that an anchor was signed by a trusted key (restore of a backup).
func (s *Service) VerifyAuditAnchor(ctx context.Context, a storage.AuditAnchor) error {
	keys, _, err := s.trustedAuditKeys(ctx)
	if err != nil {
		return err
	}
	trusted, err := verifyAnchor(keys, a)
	if err != nil {
		return err
	}
	if !trusted {
		return fmt.Errorf("anchor signed by key %q, which this deployment does not trust (list previous public keys in SF_AUDIT_TRUSTED_KEYS)", a.KeyID)
	}
	return nil
}

// AnchorAudit signs the current audit chain head with the deployment key and stores the
// anchor (reason: interval, on_demand, backup, restore or shutdown). A head already anchored
// by the current key is not anchored again; an empty chain has nothing to anchor (zero
// anchor, no error). Without the signing key it fails: the caller reports the error.
func (s *Service) AnchorAudit(ctx context.Context, reason string) (storage.AuditAnchor, error) {
	priv, id, err := s.checkpointKey(ctx)
	if err != nil {
		return storage.AuditAnchor{}, fmt.Errorf("audit anchor needs the signing key: %w", err)
	}
	seq, hash, err := s.Store.AuditHead(ctx)
	if err != nil || seq == 0 {
		return storage.AuditAnchor{}, err
	}
	anchors, err := s.Store.ListAuditAnchors(ctx)
	if err != nil {
		return storage.AuditAnchor{}, err
	}
	for i := len(anchors) - 1; i >= 0; i-- {
		if a := anchors[i]; a.Seq == seq && a.Hash == hash && a.KeyID == id {
			return a, nil
		}
	}
	a := storage.AuditAnchor{Seq: seq, Hash: hash, Time: s.Now().UTC(), Reason: reason, KeyID: id,
		PublicKey: base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))}
	a.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, a.SigningPayload()))
	if err := s.Store.AppendAuditAnchor(ctx, a); err != nil {
		return storage.AuditAnchor{}, err
	}
	return a, nil
}

// anchorBestEffort anchors the head before a backup or after a restore. A failure (no key)
// does not stop the operation; verification reports the unanchored events instead.
func (s *Service) anchorBestEffort(ctx context.Context, reason string) {
	_, _ = s.AnchorAudit(context.WithoutCancel(ctx), reason)
}

// VerifyAudit verifies the whole stored audit trail and reports its status: the retention
// checkpoint's signature, the hash chain from the checkpoint (or genesis) to the head, every
// anchor's signature, and that the chain still carries the head each trusted anchor signed.
// A chain rewritten with recomputed hashes passes the hash check but not the anchor check.
// The error is reserved for failures to read the store.
func (s *Service) VerifyAudit(ctx context.Context) (AuditVerification, error) {
	var rep AuditVerification
	cp, err := s.Store.AuditCheckpoint(ctx)
	if err != nil {
		return rep, err
	}
	all, err := s.allAudit(ctx)
	if err != nil {
		return rep, err
	}
	anchors, err := s.Store.ListAuditAnchors(ctx)
	if err != nil {
		return rep, err
	}
	rep.Events, rep.CheckpointSeq = len(all), cp.Seq
	if n := len(all); n > 0 {
		rep.HeadSeq, rep.HeadHash = all[n-1].Seq, all[n-1].Hash
	} else {
		rep.HeadSeq, rep.HeadHash = cp.Seq, cp.Hash
	}
	fail := func(status, reason string) (AuditVerification, error) {
		rep.Status, rep.Reason, rep.OK = status, reason, false
		return rep, nil
	}
	chainErr := storage.VerifyAuditChainFrom(cp, all)
	keys, cur, kerr := s.trustedAuditKeys(ctx)
	if chainErr != nil {
		return fail(AuditTampered, chainErr.Error())
	}
	if kerr != nil {
		return fail(AuditKeyUnavailable, "the deployment signing key is unavailable, so anchors and checkpoints cannot be verified: "+kerr.Error())
	}
	rep.KeyID = cur
	var trusted []storage.AuditAnchor
	var anchorErr error
	for _, a := range anchors {
		ok, err := verifyAnchor(keys, a)
		switch {
		case err != nil:
			anchorErr = cmp.Or(anchorErr, err)
		case !ok:
			rep.UntrustedAnchors++
		default:
			trusted = append(trusted, a)
		}
	}
	rep.Anchors = len(trusted)
	if cp.Seq > 0 {
		if err := verifyCheckpoint(keys, cp); err != nil {
			return fail(AuditTampered, "audit checkpoint: "+err.Error())
		}
	}
	if anchorErr != nil {
		return fail(AuditTampered, anchorErr.Error())
	}
	if err := storage.CheckAuditAnchors(cp, all, trusted); err != nil {
		return fail(AuditTampered, err.Error())
	}
	var latest *storage.AuditAnchor
	for i := range trusted {
		if latest == nil || trusted[i].Seq >= latest.Seq {
			latest = &trusted[i]
		}
	}
	if latest != nil {
		t := latest.Time
		rep.AnchoredSeq, rep.AnchoredAt, rep.AnchorKeyID = latest.Seq, &t, latest.KeyID
		for _, e := range all {
			if e.Seq > latest.Seq {
				rep.UnanchoredEvents++
			}
		}
	} else {
		rep.UnanchoredEvents = len(all)
	}
	if latest == nil && len(all) > 0 {
		return fail(AuditUnanchored, "no signed anchor covers the audit chain: it is protected by its hash links only (anchor it: POST /v1/ops/audit/anchor)")
	}
	rep.Status, rep.OK = AuditVerified, true
	return rep, nil
}

// VerifyAuditTrail verifies the stored audit trail (VerifyAudit) and returns an error when
// it is tampered or the key to verify it is unavailable. An unanchored chain whose hash links
// verify is not an error here; VerifyAudit reports it.
func (s *Service) VerifyAuditTrail(ctx context.Context) error {
	rep, err := s.VerifyAudit(ctx)
	if err != nil {
		return err
	}
	switch rep.Status {
	case AuditTampered, AuditKeyUnavailable:
		return errors.New(rep.Status + ": " + rep.Reason)
	}
	return nil
}

// AnchorAuditNow anchors the audit head on an administrator's request.
func (s *Service) AnchorAuditNow(ctx context.Context) (storage.AuditAnchor, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return storage.AuditAnchor{}, err
	}
	a, err := s.AnchorAudit(ctx, "on_demand")
	if err != nil {
		return a, err
	}
	if a.Seq == 0 {
		return a, Conflict("the audit chain is empty: nothing to anchor")
	}
	return a, nil
}

// VerifyAuditNow verifies the audit trail on an administrator's request.
func (s *Service) VerifyAuditNow(ctx context.Context) (AuditVerification, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return AuditVerification{}, err
	}
	return s.VerifyAudit(ctx)
}
