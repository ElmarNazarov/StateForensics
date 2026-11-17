package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
)

// Evidence purged by retention is a known condition, not an infrastructure failure.
func TestMissingCASObjectIsNotInternal(t *testing.T) {
	e := AsError(fmt.Errorf("plan inputs: %w", cas.ErrNotFound))
	if e.Code == CodeInternal || e.Status >= 500 {
		t.Fatalf("missing CAS object mapped to %s/%d", e.Code, e.Status)
	}
}

// A transient failure during signing-key initialisation (e.g. the first request was
// cancelled) must not be cached for the lifetime of the process.
func TestSigningKeyInitRetriesAfterTransientError(t *testing.T) {
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	s := newBareSvc(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := s.keys(cancelled); err == nil {
		t.Log("first key init succeeded despite a cancelled context")
	}
	if _, pk, err := s.keys(context.Background()); err != nil || pk == "" {
		t.Fatalf("key init after a transient error: pk=%q err=%v", pk, err)
	}
}

// A bundle signed by the caller's own key and replayed with ?trusted_key=<that key> must
// not be reported as trusted by the deployment.
func TestReplayCallerSuppliedKeyIsNotTrusted(t *testing.T) {
	s := newBareSvc(t)
	s.signingKey, s.publicKey, s.keyLoaded = "deploy-sk", "deploy-pk", true
	fake := func(signer string) func(ctx context.Context, op string, req, out any) error {
		return func(ctx context.Context, op string, req, out any) error {
			var b []byte
			switch op {
			case "bundle_verify":
				b, _ = json.Marshal(map[string]any{"manifest": map[string]any{"case_id": "case-1"}, "signer": signer,
					"files": map[string]string{"replay.json": `{"logical_id":"x","rule_id":"r"}`}})
			default:
				b = []byte(`{}`)
			}
			return json.Unmarshal(b, out)
		}
	}
	ctx := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user"})
	res, err := s.replayWith(ctx, fake("attacker-pk"), []byte("zip"), []string{"attacker-pk"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Trusted || !res.SignerMatchesSuppliedKey {
		t.Fatalf("attacker-signed bundle: trusted=%v supplied=%v", res.Trusted, res.SignerMatchesSuppliedKey)
	}
	res, err = s.replayWith(ctx, fake("deploy-pk"), []byte("zip"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Trusted || res.SignerMatchesSuppliedKey {
		t.Fatalf("deployment-signed bundle: trusted=%v supplied=%v", res.Trusted, res.SignerMatchesSuppliedKey)
	}
	// The offline helper derives trust from the signer, not from the list length.
	if r, _ := ReplayBundle(ctx, fake("someone"), []byte("zip"), []string{"other"}); r.Trusted {
		t.Fatal("signer not in the trusted list must not be trusted")
	}
}
