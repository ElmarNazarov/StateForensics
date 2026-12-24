package sources

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// SF-FR-07: a signed webhook body must be one JSON object or a non-empty array of objects.
// Anything else is refused as a bad body before a replay key is recorded, so a corrected
// delivery with the same nonce is still accepted.
func TestWebhookRefusesScalarAndMalformedBodies(t *testing.T) {
	spec := domain.SourceSpec{SourceID: "wh", Adapter: "webhook-v1", EventID: domain.EventIDSpec{Field: "event_id"}}
	secret := []byte("synthetic-webhook-secret")
	now := time.Unix(1_800_000_000, 0)
	n := &MemNonces{}
	for _, body := range []string{`"just a string"`, `42`, `[]`, `[{"event_id":"e1"},"x"]`, `{"event_id":"e1"}{"event_id":"e2"}`, `{"event_id":"e1","event_id":"e2"}`, `{"a.b":"1","a":{"b":"2"}}`, "{\"event_id\":\"\xff\"}"} {
		sig := SignWebhook(secret, now, []byte(body))
		if _, err := VerifyWebhook(context.Background(), spec, secret, sig, "nonce-1", []byte(body), now, n); !errors.Is(err, ErrWebhookBody) {
			t.Errorf("body %q: want ErrWebhookBody, got %v", body, err)
		}
	}
	good := []byte(`[{"event_id":"e1"},{"event_id":"e2"}]`)
	recs, err := VerifyWebhook(context.Background(), spec, secret, SignWebhook(secret, now, good), "nonce-1", good, now, n)
	if err != nil || len(recs) != 2 || *recs[1].EventID != "e2" {
		t.Fatalf("valid body after refused ones: %v %v", recs, err)
	}
}
