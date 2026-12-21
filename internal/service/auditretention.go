package service

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// defaultAuditDays is the audit retention of deployment-wide events and of events whose
// project no longer exists (Config.AuditDays, SF_AUDIT_DAYS; default 90 days, §17.3).
func (s *Service) defaultAuditDays() int {
	if s.Cfg.AuditDays > 0 {
		return s.Cfg.AuditDays
	}
	return domain.DefaultRetention().AuditDays
}

// checkpointKey returns the deployment's Ed25519 signing key (the bundle signing key) and
// the key id written into audit checkpoints.
func (s *Service) checkpointKey(ctx context.Context) (ed25519.PrivateKey, string, error) {
	sk, pk, err := s.keys(ctx)
	if err != nil {
		return nil, "", err
	}
	raw, err := base64.StdEncoding.DecodeString(sk)
	if err != nil {
		return nil, "", fmt.Errorf("signing key: %w", err)
	}
	var priv ed25519.PrivateKey
	switch len(raw) {
	case ed25519.SeedSize:
		priv = ed25519.NewKeyFromSeed(raw)
	case ed25519.PrivateKeySize:
		priv = ed25519.PrivateKey(raw)
	default:
		return nil, "", errors.New("signing key is not an Ed25519 seed or private key")
	}
	id, err := checkpointKeyID(pk)
	if err != nil {
		return nil, "", err
	}
	if base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)) != pk {
		return nil, "", errors.New("signing key does not match its public key")
	}
	return priv, id, nil
}

// checkpointKeyID names a public key: "ed25519:" and the first 16 hex digits of its SHA-256.
func checkpointKeyID(pub string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(pub)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return "", errors.New("public key is not a base64 Ed25519 key")
	}
	h := sha256.Sum256(raw)
	return "ed25519:" + hex.EncodeToString(h[:8]), nil
}

// VerifyAuditCheckpoint checks that cp was signed by this deployment's key. The zero
// checkpoint (nothing pruned) needs no signature.
func (s *Service) VerifyAuditCheckpoint(ctx context.Context, cp storage.AuditCheckpoint) error {
	if cp.Seq == 0 {
		return nil
	}
	_, pk, err := s.keys(ctx)
	if err != nil {
		return err
	}
	id, err := checkpointKeyID(pk)
	if err != nil {
		return err
	}
	if cp.KeyID != id {
		return fmt.Errorf("checkpoint signed by key %q, this deployment's key is %q", cp.KeyID, id)
	}
	sig, err := base64.StdEncoding.DecodeString(cp.Signature)
	if err != nil {
		return errors.New("checkpoint signature is not base64")
	}
	pub, _ := base64.StdEncoding.DecodeString(pk)
	if !ed25519.Verify(ed25519.PublicKey(pub), cp.SigningPayload(), sig) {
		return errors.New("checkpoint signature does not verify")
	}
	return nil
}

// VerifyAuditTrail verifies the whole stored audit trail: the checkpoint's signature and the
// hash chain from the checkpoint (or the genesis event) to the head.
func (s *Service) VerifyAuditTrail(ctx context.Context) error {
	cp, err := s.Store.AuditCheckpoint(ctx)
	if err != nil {
		return err
	}
	if err := s.VerifyAuditCheckpoint(ctx, cp); err != nil {
		return err
	}
	all, err := s.allAudit(ctx)
	if err != nil {
		return err
	}
	return storage.VerifyAuditChainFrom(cp, all)
}

func (s *Service) allAudit(ctx context.Context) ([]domain.AuditEvent, error) {
	var out []domain.AuditEvent
	var after int64
	for {
		page, err := s.Store.ListAudit(ctx, "*", after, 1000)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < 1000 {
			return out, nil
		}
		after = page[len(page)-1].Seq
	}
}

// AuditRetentionResult counts what one audit retention pass removed.
type AuditRetentionResult struct {
	Pruned        int   `json:"pruned"`
	Redacted      int   `json:"redacted"`
	CheckpointSeq int64 `json:"checkpoint_seq"`
}

// purgeExpiredAudit applies audit retention (§17.3). An event expires when it is older than
// the audit retention of its project (Retention.AuditDays; deployment-wide events and events
// of deleted projects use defaultAuditDays). A legal hold keeps every event of its project.
//
// The audit trail is one hash chain, so only its head can be removed: the longest prefix of
// expired events is pruned behind a checkpoint signed with the deployment key, and
// verification then starts at that checkpoint. Expired events behind a kept event cannot be
// removed without breaking the chain; their free-form detail is redacted instead (their hash
// commits to the detail digest, so the chain still verifies). Pre-digest events cannot be
// redacted and wait until they can be pruned. Without a signing key nothing is pruned (the
// pass reports the error); redaction needs no key.
func (s *Service) purgeExpiredAudit(ctx context.Context) (AuditRetentionResult, error) {
	var res AuditRetentionResult
	var projects []domain.Project
	if err := listAll(ctx, s.Store, storage.KProject, "*", nil, &projects); err != nil {
		return res, err
	}
	byID := make(map[string]domain.Retention, len(projects))
	for _, p := range projects {
		byID[p.ID] = p.Retention
	}
	now := s.Now()
	expired := func(e domain.AuditEvent) bool {
		days := s.defaultAuditDays()
		if r, ok := byID[e.ProjectID]; ok {
			if r.LegalHold {
				return false
			}
			if r.AuditDays > 0 {
				days = r.AuditDays
			}
		}
		return !e.Time.IsZero() && e.Time.Add(time.Duration(days)*24*time.Hour).Before(now)
	}
	all, err := s.allAudit(ctx)
	if err != nil {
		return res, err
	}
	head := 0
	for head < len(all) && expired(all[head]) {
		head++
	}
	var redact []int64
	for _, e := range all[head:] {
		if expired(e) && e.DetailDigest != "" && len(e.Detail) > 0 {
			redact = append(redact, e.Seq)
		}
	}
	for len(redact) > 0 {
		chunk := redact[:min(len(redact), 1000)]
		redact = redact[len(chunk):]
		n, err := s.Store.RedactAudit(ctx, chunk)
		res.Redacted += n
		if err != nil {
			return res, err
		}
	}
	var pruneErr error
	if head > 0 {
		pruneErr = s.pruneAuditThrough(ctx, all[head-1], int64(head), &res)
	}
	if res.Pruned > 0 || res.Redacted > 0 {
		s.audit(ctx, storage.GlobalProject, "retention.audit", "", res)
	}
	return res, pruneErr
}

// pruneAuditThrough prunes the n events of the audit chain up to and including last (the
// events after the current checkpoint) behind a signed checkpoint.
func (s *Service) pruneAuditThrough(ctx context.Context, last domain.AuditEvent, n int64, res *AuditRetentionResult) error {
	cur, err := s.Store.AuditCheckpoint(ctx)
	if err != nil {
		return err
	}
	if last.Seq <= cur.Seq {
		return nil
	}
	priv, id, err := s.checkpointKey(ctx)
	if err != nil {
		return fmt.Errorf("audit prune needs the signing key: %w", err)
	}
	cp := storage.AuditCheckpoint{Seq: last.Seq, Hash: last.Hash, Pruned: cur.Pruned + n, Time: s.Now(), KeyID: id}
	cp.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, cp.SigningPayload()))
	k, err := s.Store.PruneAudit(ctx, cp)
	if err != nil {
		return err
	}
	res.Pruned, res.CheckpointSeq = k, cp.Seq
	return nil
}
