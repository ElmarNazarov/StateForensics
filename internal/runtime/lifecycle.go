package runtime

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

// lifecycleConfig reads audit retention and scheduled backup settings (§17.3):
// SF_AUDIT_DAYS (audit retention of deployment-wide events and deleted projects, default 90),
// SF_BACKUP_DIR (enables scheduled backups), SF_BACKUP_KEEP (default 7) and
// SF_BACKUP_INTERVAL (default 10m; at most 15m keeps the reference recovery point), and the
// keyed audit chain (§11): SF_AUDIT_ANCHOR_INTERVAL (default 15m) and SF_AUDIT_TRUSTED_KEYS
// (previous public keys, comma-separated, whose anchors and checkpoints still verify).
// Invalid values are refused at startup instead of being silently replaced.
func lifecycleConfig(cfg *service.Config) error {
	if v := os.Getenv("SF_AUDIT_DAYS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < domain.MinAuditDays || n > domain.MaxAuditDays {
			return fmt.Errorf("SF_AUDIT_DAYS must be a number of days between %d and %d", domain.MinAuditDays, domain.MaxAuditDays)
		}
		cfg.AuditDays = n
	}
	if v := os.Getenv("SF_BACKUP_DIR"); v != "" {
		abs, err := filepath.Abs(v)
		if err != nil {
			return fmt.Errorf("SF_BACKUP_DIR: %w", err)
		}
		cfg.BackupDir = abs
	}
	cfg.BackupKeep = service.DefaultBackupKeep
	if v := os.Getenv("SF_BACKUP_KEEP"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return fmt.Errorf("SF_BACKUP_KEEP must be a positive number of backups")
		}
		cfg.BackupKeep = n
	}
	cfg.BackupInterval = service.DefaultBackupInterval
	if v := os.Getenv("SF_BACKUP_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Minute {
			return fmt.Errorf("SF_BACKUP_INTERVAL must be a duration of at least 1m (e.g. 10m)")
		}
		cfg.BackupInterval = d
	}
	cfg.AuditAnchorInterval = service.DefaultAuditAnchorInterval
	if v := os.Getenv("SF_AUDIT_ANCHOR_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Minute {
			return fmt.Errorf("SF_AUDIT_ANCHOR_INTERVAL must be a duration of at least 1m (e.g. 15m)")
		}
		cfg.AuditAnchorInterval = d
	}
	for _, k := range strings.Split(os.Getenv("SF_AUDIT_TRUSTED_KEYS"), ",") {
		if k = strings.TrimSpace(k); k == "" {
			continue
		}
		if raw, err := base64.StdEncoding.DecodeString(k); err != nil || len(raw) != ed25519.PublicKeySize {
			return fmt.Errorf("SF_AUDIT_TRUSTED_KEYS must list base64 Ed25519 public keys (as printed by `stateforensics keygen`)")
		}
		cfg.TrustedAuditKeys = append(cfg.TrustedAuditKeys, k)
	}
	return nil
}
