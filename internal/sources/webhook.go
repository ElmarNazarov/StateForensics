package sources

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// webhookConnector is push-based: records arrive through VerifyWebhook. ReadPage is empty.
type webhookConnector struct{ spec domain.SourceSpec }

func (w webhookConnector) Discover(context.Context) (Discovery, error) {
	return Discovery{Capabilities: SupportedAdapters[w.spec.Adapter], EntityTypes: EntityTypes(w.spec),
		Partitions: []string{"webhook"}, ReadScopes: []string{"inbound POST /v1/webhooks/" + w.spec.SourceID}}, nil
}
func (w webhookConnector) ReadPage(context.Context, map[string]string, int) (Page, error) {
	return Page{Next: map[string]string{}, Done: true, Completeness: "unknown", Method: "push"}, nil
}
func (w webhookConnector) Close() error { return nil }

// NonceStore remembers accepted signatures/nonces for the replay window. Deployments with
// more than one API process must use a shared, persistent implementation (the service backs
// it with the metadata store); MemNonces is for single-process tests and tools.
type NonceStore interface {
	// Seen records key and reports whether it had already been recorded within ttl.
	Seen(ctx context.Context, key string, ttl time.Duration, now time.Time) (bool, error)
	// Release forgets a key recorded by Seen, for a delivery that was not ingested.
	Release(ctx context.Context, key string) error
}

// MemNonces is an in-process NonceStore.
type MemNonces struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func (n *MemNonces) Seen(_ context.Context, key string, ttl time.Duration, now time.Time) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.m == nil {
		n.m = map[string]time.Time{}
	}
	for k, t := range n.m {
		if now.Sub(t) > ttl {
			delete(n.m, k)
		}
	}
	if _, ok := n.m[key]; ok {
		return true, nil
	}
	n.m[key] = now
	return false, nil
}

func (n *MemNonces) Release(_ context.Context, key string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.m, key)
	return nil
}

// parseWebhookSignature splits an X-SF-Signature header into its timestamp and signature.
func parseWebhookSignature(sigHeader string) (ts, sig string) {
	for _, part := range strings.Split(sigHeader, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sig = v
		}
	}
	return ts, sig
}

// WebhookReplayKeys are the replay-protection keys VerifyWebhook records for a delivery: the
// signature and, when given, the nonce. A receiver releases them when it could not ingest a
// verified delivery, so the sender's retry is not refused as a replay.
func WebhookReplayKeys(spec domain.SourceSpec, sigHeader, nonce string) []string {
	_, sig := parseWebhookSignature(sigHeader)
	keys := []string{spec.SourceID + "|s|" + strings.ToLower(sig)}
	if nonce != "" {
		keys = append(keys, spec.SourceID+"|n|"+nonce)
	}
	return keys
}

var (
	ErrWebhookSignature = errors.New("invalid webhook signature")
	ErrWebhookStale     = errors.New("webhook timestamp outside tolerance")
	ErrWebhookReplay    = errors.New("webhook replay detected")
	// ErrWebhookBody: a correctly signed body that is not one JSON object or a non-empty
	// array of objects (a scalar, trailing data, invalid UTF-8, duplicate or colliding keys).
	ErrWebhookBody = errors.New("malformed webhook body")
)

const WebhookTolerance = 5 * time.Minute

// SignWebhook builds the X-SF-Signature header value: t=<unix>,v1=<hex(hmac_sha256(secret, t + "." + body))>.
func SignWebhook(secret []byte, t time.Time, body []byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts + "."))
	m.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

// VerifyWebhook checks signature (constant time), timestamp tolerance and replay, then
// parses the body (object or array of objects) into raw records. Replay detection is keyed on
// the signature, which the sender cannot vary without the secret; the optional X-SF-Nonce is
// not signed, so it is recorded in addition (a reused nonce is a replay) but never replaces
// the signature key.
func VerifyWebhook(ctx context.Context, spec domain.SourceSpec, secret []byte, sigHeader, nonce string, body []byte, now time.Time, nonces NonceStore) ([]RawRecord, error) {
	if len(secret) == 0 {
		return nil, ErrWebhookSignature
	}
	ts, sig := parseWebhookSignature(sigHeader)
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || sig == "" {
		return nil, ErrWebhookSignature
	}
	want := SignWebhook(secret, time.Unix(sec, 0), body)
	if !hmac.Equal([]byte(want), []byte("t="+ts+",v1="+sig)) {
		return nil, ErrWebhookSignature
	}
	if d := now.Sub(time.Unix(sec, 0)); d > WebhookTolerance || d < -WebhookTolerance {
		return nil, ErrWebhookStale
	}
	// The body is parsed before any replay key is recorded: a refused body leaves nothing
	// behind, and is reported as a bad request, not as an authentication failure.
	fields, err := parseWebhookBody(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrWebhookBody, err)
	}
	if nonces == nil {
		return nil, errors.New("webhook replay store unavailable")
	}
	// Keys recorded by this call are released again when a later key turns out to be a
	// replay (or the store fails), so a refused request leaves nothing behind.
	var recorded []string
	undo := func() {
		for _, k := range recorded {
			_ = nonces.Release(context.WithoutCancel(ctx), k)
		}
	}
	for _, key := range WebhookReplayKeys(spec, sigHeader, nonce) {
		seen, err := nonces.Seen(ctx, key, 2*WebhookTolerance, now)
		if err != nil {
			undo()
			return nil, fmt.Errorf("webhook replay store: %w", err)
		}
		if seen {
			undo()
			return nil, ErrWebhookReplay
		}
		recorded = append(recorded, key)
	}
	var out []RawRecord
	for i, f := range fields {
		rec := buildRecord(spec, "webhook", "", f, now)
		if rec.EventID == nil {
			rec.EventID = sp("wh:" + sig[:24] + ":" + strconv.Itoa(i))
		}
		out = append(out, rec)
	}
	return out, nil
}

// parseWebhookBody accepts one JSON object or a non-empty array of objects; anything else (a
// scalar, an empty array, an array element that is not an object) is refused as a whole.
func parseWebhookBody(body []byte) ([]map[string]*string, error) {
	doc, err := decodeStrict(body)
	if err != nil {
		return nil, err
	}
	items, isArray := doc.([]any)
	if !isArray {
		items = []any{doc}
	}
	if len(items) == 0 {
		return nil, errors.New("empty array")
	}
	out := make([]map[string]*string, 0, len(items))
	for i, it := range items {
		if _, ok := it.(map[string]any); !ok {
			return nil, fmt.Errorf("item %d is not a JSON object", i)
		}
		f, err := flattenStrict(it)
		if err != nil {
			return nil, fmt.Errorf("item %d: %v", i, err)
		}
		out = append(out, f)
	}
	return out, nil
}
