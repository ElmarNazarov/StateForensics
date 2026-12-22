package runtime

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/service"
)

// TestAuditKeyConfig: the anchor interval defaults to 15m, previous public keys are read from
// SF_AUDIT_TRUSTED_KEYS, and malformed values are refused at startup.
func TestAuditKeyConfig(t *testing.T) {
	var cfg service.Config
	if err := lifecycleConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.AuditAnchorInterval != service.DefaultAuditAnchorInterval || len(cfg.TrustedAuditKeys) != 0 || cfg.AuditDays != 0 {
		t.Fatalf("defaults: %+v", cfg)
	}
	pk, _, _ := ed25519.GenerateKey(rand.Reader)
	k := base64.StdEncoding.EncodeToString(pk)
	t.Setenv("SF_AUDIT_TRUSTED_KEYS", " "+k+" ,")
	t.Setenv("SF_AUDIT_ANCHOR_INTERVAL", "5m")
	cfg = service.Config{}
	if err := lifecycleConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.AuditAnchorInterval != 5*time.Minute || len(cfg.TrustedAuditKeys) != 1 || cfg.TrustedAuditKeys[0] != k {
		t.Fatalf("configured: %+v", cfg)
	}
	t.Setenv("SF_AUDIT_TRUSTED_KEYS", "not-a-key")
	if err := lifecycleConfig(&service.Config{}); err == nil {
		t.Fatal("a malformed trusted key must be refused")
	}
	t.Setenv("SF_AUDIT_TRUSTED_KEYS", "")
	t.Setenv("SF_AUDIT_ANCHOR_INTERVAL", "10s")
	if err := lifecycleConfig(&service.Config{}); err == nil {
		t.Fatal("an anchor interval below 1m must be refused")
	}
}
