package sources

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// A captured signed webhook cannot be replayed by changing the unsigned nonce header
//.
func TestWebhookReplayWithFreshNonceRejected(t *testing.T) {
	spec := domain.SourceSpec{SourceID: "wh", Adapter: "webhook-v1", EventID: domain.EventIDSpec{Field: "event_id"}}
	secret := []byte("s3cret")
	now := fixedNow()
	body := []byte(`{"event_id":"e1"}`)
	sig := SignWebhook(secret, now, body)
	n := &MemNonces{}
	ctx := context.Background()
	if _, err := VerifyWebhook(ctx, spec, secret, sig, "nonce-a", body, now, n); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyWebhook(ctx, spec, secret, sig, "nonce-b", body, now, n); !errors.Is(err, ErrWebhookReplay) {
		t.Fatalf("replay with a fresh nonce accepted: %v", err)
	}
	if _, err := VerifyWebhook(ctx, spec, secret, sig, "", body, now, n); !errors.Is(err, ErrWebhookReplay) {
		t.Fatalf("replay without nonce accepted: %v", err)
	}
	// A different signed request that reuses an already seen nonce is a replay too.
	now2 := now.Add(time.Second)
	sig2 := SignWebhook(secret, now2, body)
	if _, err := VerifyWebhook(ctx, spec, secret, sig2, "nonce-a", body, now2, n); !errors.Is(err, ErrWebhookReplay) {
		t.Fatalf("reused nonce accepted: %v", err)
	}
	// The refused request left no key behind: the same signed request with a fresh nonce is
	// accepted, and a released key can be used again by a retry.
	if _, err := VerifyWebhook(ctx, spec, secret, sig2, "nonce-c", body, now2, n); err != nil {
		t.Fatalf("refused request recorded its signature: %v", err)
	}
	for _, k := range WebhookReplayKeys(spec, sig2, "nonce-c") {
		if err := n.Release(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := VerifyWebhook(ctx, spec, secret, sig2, "nonce-c", body, now2, n); err != nil {
		t.Fatalf("retry after release refused: %v", err)
	}
}
