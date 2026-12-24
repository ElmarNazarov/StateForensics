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

	"github.com/stateforensics/stateforensics/internal/backupstore"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

// lifecycleConfig reads audit retention and scheduled backup settings (§17.3):
// SF_AUDIT_DAYS (audit retention of deployment-wide events and deleted projects, default 90),
// SF_BACKUP_DIR or SF_BACKUP_S3_BUCKET (enables scheduled backups; see backupS3Config),
// SF_BACKUP_KEEP (default 7) and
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
	if err := backupS3Config(cfg); err != nil {
		return err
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

// backupS3Config sends scheduled backups to an S3-compatible bucket (SF-NFR-18: a copy off
// the host) when SF_BACKUP_S3_BUCKET is set: SF_BACKUP_S3_ENDPOINT, SF_BACKUP_S3_ACCESS_KEY,
// SF_BACKUP_S3_SECRET_KEY and SF_BACKUP_S3_INSECURE default to the CAS settings (SF_S3_*),
// SF_BACKUP_S3_PREFIX is an optional key prefix. A bucket and SF_BACKUP_DIR together are
// refused: backups go to exactly one place.
func backupS3Config(cfg *service.Config) error {
	bucket := os.Getenv("SF_BACKUP_S3_BUCKET")
	if bucket == "" {
		return nil
	}
	if cfg.BackupDir != "" {
		return fmt.Errorf("set SF_BACKUP_DIR or SF_BACKUP_S3_BUCKET, not both")
	}
	or := func(k, fallback string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return os.Getenv(fallback)
	}
	ep := or("SF_BACKUP_S3_ENDPOINT", "SF_S3_ENDPOINT")
	if ep == "" {
		return fmt.Errorf("SF_BACKUP_S3_BUCKET needs SF_BACKUP_S3_ENDPOINT (or SF_S3_ENDPOINT)")
	}
	host, secure, err := cas.ParseS3Endpoint(ep, or("SF_BACKUP_S3_INSECURE", "SF_S3_INSECURE") != "")
	if err != nil {
		return fmt.Errorf("SF_BACKUP_S3_ENDPOINT: %w", err)
	}
	t, err := backupstore.NewS3(host, or("SF_BACKUP_S3_ACCESS_KEY", "SF_S3_ACCESS_KEY"), or("SF_BACKUP_S3_SECRET_KEY", "SF_S3_SECRET_KEY"), bucket, os.Getenv("SF_BACKUP_S3_PREFIX"), secure)
	if err != nil {
		return fmt.Errorf("SF_BACKUP_S3_BUCKET: %w", err)
	}
	cfg.BackupTarget = t
	return nil
}
