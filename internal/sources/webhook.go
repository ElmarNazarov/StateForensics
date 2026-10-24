package sources

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// webhookConnector is push-based: records arrive through VerifyWebhook. ReadPage is empty.
type webhookConnector struct{ spec domain.SourceSpec }

func (w webhookConnector) Discover(context.Context) (Discovery, error) {
	return Discovery{Capabilities: SupportedAdapters[w.spec.Adapter], EntityTypes: []string{entityTypeOf(w.spec)},
		Partitions: []string{"webhook"}, ReadScopes: []string{"inbound POST /v1/webhooks/" + w.spec.SourceID}}, nil
}
func (w webhookConnector) ReadPage(context.Context, map[string]string, int) (Page, error) {
	return Page{Next: map[string]string{}, Done: true, Completeness: "unknown", Method: "push"}, nil
}
func (w webhookConnector) Close() error { return nil }

// NonceStore remembers accepted signatures/nonces for the replay window.
type NonceStore interface {
	// Seen records key and reports whether it had already been recorded within ttl.
	Seen(key string, ttl time.Duration, now time.Time) bool
}

type MemNonces struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func (n *MemNonces) Seen(key string, ttl time.Duration, now time.Time) bool {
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
		return true
	}
	n.m[key] = now
	return false
}

var (
	ErrWebhookSignature = errors.New("invalid webhook signature")
	ErrWebhookStale     = errors.New("webhook timestamp outside tolerance")
	ErrWebhookReplay    = errors.New("webhook replay detected")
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

// VerifyWebhook checks signature (constant time), timestamp tolerance and nonce replay, then
// parses the body (object or array of objects) into raw records.
func VerifyWebhook(spec domain.SourceSpec, secret []byte, sigHeader, nonce string, body []byte, now time.Time, nonces NonceStore) ([]RawRecord, error) {
	if len(secret) == 0 {
		return nil, ErrWebhookSignature
	}
	var ts, sig string
	for _, part := range strings.Split(sigHeader, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sig = v
		}
	}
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
	key := spec.SourceID + "|" + sig
	if nonce != "" {
		key = spec.SourceID + "|n|" + nonce
	}
	if nonces.Seen(key, 2*WebhookTolerance, now) {
		return nil, ErrWebhookReplay
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, errors.New("malformed JSON body")
	}
	items, ok := doc.([]any)
	if !ok {
		items = []any{doc}
	}
	var out []RawRecord
	for i, it := range items {
		f := map[string]*string{}
		flatten("", it, f)
		rec := buildRecord(spec, "webhook", "", f, now)
		if rec.EventID == nil {
			rec.EventID = sp("wh:" + sig[:24] + ":" + strconv.Itoa(i))
		}
		out = append(out, rec)
	}
	return out, nil
}
