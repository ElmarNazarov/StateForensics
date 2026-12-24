package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
)

// Evidence purged by retention is a known condition, not an infrastructure failure: a
// missing CAS object (also when wrapped) is INCONCLUSIVE / 409 with a retention hint. The
// rehearsal path (plan inputs purged before a lab run) is covered end to end by
// recovery_stale_test.go::TestRehearsalWithPurgedPlanInputsIsInconclusive.
func TestMissingCASObjectIsNotInternal(t *testing.T) {
	for _, err := range []error{cas.ErrNotFound, fmt.Errorf("plan inputs: %w", cas.ErrNotFound), fmt.Errorf("lab: %w", fmt.Errorf("artifact: %w", cas.ErrNotFound))} {
		e := AsError(err)
		if e.Code != CodeInconclusive || e.Status != 409 || !strings.Contains(e.Message, "retention") {
			t.Fatalf("%v mapped to %s/%d %q, want INCONCLUSIVE/409 naming retention", err, e.Code, e.Status, e.Message)
		}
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

// signer_matches_supplied_key is true only when the signer equals a key supplied with the
// request: a foreign signer with no supplied key, or with a different supplied key, is not a
// match (the flag used to be set for every valid bundle not signed by the deployment key).
func TestReplaySignerMatchesSuppliedKeyOnlyForASuppliedSigner(t *testing.T) {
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
	for _, tc := range []struct {
		name     string
		signer   string
		supplied []string
		want     bool
	}{
		{"foreign signer, no supplied key", "foreign-pk", nil, false},
		{"foreign signer, other supplied key", "foreign-pk", []string{"other-pk"}, false},
		{"foreign signer, empty supplied key", "foreign-pk", []string{""}, false},
		{"signer among supplied keys", "foreign-pk", []string{"other-pk", "foreign-pk"}, true},
		{"deployment signer also supplied", "deploy-pk", []string{"deploy-pk"}, false},
	} {
		res, err := s.replayWith(ctx, fake(tc.signer), []byte("zip"), tc.supplied)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if res.SignerMatchesSuppliedKey != tc.want {
			t.Errorf("%s: signer_matches_supplied_key=%v, want %v", tc.name, res.SignerMatchesSuppliedKey, tc.want)
		}
		if res.Trusted != (tc.signer == "deploy-pk") {
			t.Errorf("%s: trusted=%v", tc.name, res.Trusted)
		}
	}
}
