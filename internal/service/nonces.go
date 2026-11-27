package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/stateforensics/stateforensics/internal/storage"
)

// webhookNonce is the persisted replay-protection record (kind storage.KWebhookNonce). It
// lives in the metadata store, so every API replica and every restart sees it.
type webhookNonce struct {
	ID        string    `json:"id"`
	SeenAt    time.Time `json:"seen_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// storeNonces is a sources.NonceStore backed by the metadata store, scoped to one project.
type storeNonces struct {
	st      storage.Store
	project string
}

var errNonceSeen = errors.New("nonce already recorded")

func (n storeNonces) Seen(ctx context.Context, key string, ttl time.Duration, now time.Time) (bool, error) {
	h := sha256.Sum256([]byte(key))
	id := "whn_" + hex.EncodeToString(h[:])
	rec := webhookNonce{ID: id, SeenAt: now, ExpiresAt: now.Add(ttl)}
	err := n.st.Create(ctx, storage.KWebhookNonce, n.project, id, rec)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, storage.ErrConflict) {
		return false, err
	}
	// The key exists: a replay unless the old record has expired, in which case it is
	// atomically renewed (row lock / store mutex), so two replicas cannot both renew it.
	var cur webhookNonce
	err = n.st.Update(ctx, storage.KWebhookNonce, n.project, id, &cur, func() error {
		if now.Before(cur.ExpiresAt) {
			return errNonceSeen
		}
		cur = rec
		return nil
	})
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, errNonceSeen):
		return true, nil
	default:
		return false, err
	}
}

// Release forgets a recorded key (the delivery that recorded it was not ingested).
func (n storeNonces) Release(ctx context.Context, key string) error {
	h := sha256.Sum256([]byte(key))
	err := n.st.Delete(ctx, storage.KWebhookNonce, n.project, "whn_"+hex.EncodeToString(h[:]))
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	return err
}

// purgeWebhookNonces deletes expired replay records of one project.
func (s *Service) purgeWebhookNonces(ctx context.Context, project string) int {
	var ns []webhookNonce
	_ = listAll(ctx, s.Store, storage.KWebhookNonce, project, nil, &ns)
	n := 0
	for _, x := range ns {
		if !x.ExpiresAt.IsZero() && !s.Now().Before(x.ExpiresAt) {
			if s.Store.Delete(ctx, storage.KWebhookNonce, project, x.ID) == nil {
				n++
			}
		}
	}
	return n
}
