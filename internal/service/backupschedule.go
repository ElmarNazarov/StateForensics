package service

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/backupstore"
	"github.com/stateforensics/stateforensics/internal/cas"
)

// DefaultBackupKeep is how many scheduled backups are kept when Config.BackupKeep is unset.
const DefaultBackupKeep = 7

// DefaultBackupInterval is the scheduled backup period when Config.BackupInterval is unset.
// It keeps the reference recovery point objective (SF-NFR-18: RPO <= 15 min).
const DefaultBackupInterval = 10 * time.Minute

const backupPrefix = "sf-backup-"

// ScheduledBackupInfo describes one scheduled backup written by ScheduledBackup.
type ScheduledBackupInfo struct {
	// Name is the metadata snapshot's name in the backup target; Path is where it is kept
	// (a file path for a backup directory, an s3:// URL for a bucket).
	Name    string `json:"name"`
	Path    string `json:"path"`
	Bytes   int    `json:"bytes"`
	Objects int    `json:"objects"`
	Copied  int    `json:"copied"`
	Removed int    `json:"removed"`
}

// BackupTarget returns where scheduled backups go: Config.BackupTarget (an S3-compatible
// bucket, SF_BACKUP_S3_BUCKET) or the directory Config.BackupDir (SF_BACKUP_DIR). It returns
// nil when scheduled backups are disabled.
func (s *Service) BackupTarget() backupstore.Target {
	if s.Cfg.BackupTarget != nil {
		return s.Cfg.BackupTarget
	}
	if s.Cfg.BackupDir != "" {
		return backupstore.Dir{Root: s.Cfg.BackupDir}
	}
	return nil
}

// ScheduledBackup writes a backup of the metadata store and the CAS into the backup target
// (§17.3 backup/restore; see BackupTarget). The metadata backup is one consistent snapshot
// (sf-backup-<time>.json, published as a whole and written last, so a crash never leaves a
// partial snapshot under that name). When the CAS can list its objects, every evidence object
// is copied to cas/<namespace>/<hex> (content-addressed: an object is copied once and never
// rewritten, and checked against its digest first) and the backup's manifest
// (sf-backup-<time>.cas) lists the objects it needs. Only the newest Config.BackupKeep
// backups are kept; objects no kept manifest lists are removed with them, so expired evidence
// leaves the backups when its last backup rotates out.
//
// The backup interval bounds the recovery point: a restore from the backups alone loses at
// most the writes since the newest backup. It runs as the system (no principal) and is
// meant for the worker loop, not for API callers (they use Backup).
func (s *Service) ScheduledBackup(ctx context.Context) (ScheduledBackupInfo, error) {
	var info ScheduledBackupInfo
	t := s.BackupTarget()
	if t == nil {
		return info, errors.New("scheduled backups are disabled (no backup directory or bucket)")
	}
	stamp := s.Now().UTC().Format("20060102T150405.000000000Z")
	base := backupPrefix + stamp
	// Objects first: the metadata snapshot taken afterwards may reference an object written
	// meanwhile, which the next backup copies; objects referenced at snapshot time and
	// written before it are all present.
	var manifest bytes.Buffer
	if l, ok := s.CAS.(cas.Lister); ok {
		for _, ns := range cas.Namespaces {
			err := l.List(ctx, ns, func(d string) error {
				info.Objects++
				copied, err := s.copyObject(ctx, t, ns, d)
				if err != nil {
					return err
				}
				if copied {
					info.Copied++
				}
				fmt.Fprintf(&manifest, "%s %s\n", ns, d)
				return nil
			})
			if err != nil {
				return info, fmt.Errorf("copy %s objects: %w", ns, err)
			}
		}
	}
	if err := t.Put(ctx, base+".cas", manifest.Bytes()); err != nil {
		return info, err
	}
	s.anchorBestEffort(ctx, "backup")
	var meta bytes.Buffer
	if err := s.Store.Backup(ctx, &meta); err != nil {
		_ = t.Delete(ctx, base+".cas")
		return info, err
	}
	if err := t.Put(ctx, base+".json", meta.Bytes()); err != nil {
		_ = t.Delete(ctx, base+".cas")
		return info, err
	}
	info.Name, info.Path, info.Bytes = base+".json", t.Location(base+".json"), meta.Len()
	removed, err := s.rotateBackups(ctx, t)
	info.Removed = removed
	return info, err
}

// objectName is where a backup keeps one CAS object.
func objectName(ns, digest string) (string, error) {
	hexd, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hexd) != 64 || strings.Trim(hexd, "0123456789abcdef") != "" {
		return "", fmt.Errorf("unexpected CAS digest %q", digest)
	}
	if !slices.Contains(cas.Namespaces, ns) {
		return "", fmt.Errorf("unexpected CAS namespace %q", ns)
	}
	return "cas/" + ns + "/" + hexd, nil
}

func (s *Service) copyObject(ctx context.Context, t backupstore.Target, ns, digest string) (bool, error) {
	n, err := objectName(ns, digest)
	if err != nil {
		return false, err
	}
	if ok, err := t.Has(ctx, n); err != nil || ok {
		return false, err
	}
	b, err := s.CAS.Get(ctx, ns, digest)
	if err != nil {
		return false, err
	}
	if cas.Digest(b) != digest {
		return false, fmt.Errorf("CAS object %s does not match its digest", digest)
	}
	return true, t.Put(ctx, n, b)
}

// rotateBackups keeps the newest BackupKeep backups and removes the objects that no kept
// manifest lists.
func (s *Service) rotateBackups(ctx context.Context, t backupstore.Target) (int, error) {
	keep := s.Cfg.BackupKeep
	if keep <= 0 {
		keep = DefaultBackupKeep
	}
	names, err := ListBackups(ctx, t)
	if err != nil {
		return 0, err
	}
	removed := 0
	if len(names) > keep {
		for _, n := range names[:len(names)-keep] {
			if err := t.Delete(ctx, n); err != nil {
				return removed, err
			}
			_ = t.Delete(ctx, strings.TrimSuffix(n, ".json")+".cas")
			removed++
		}
		names = names[len(names)-keep:]
	}
	if removed == 0 {
		return 0, nil
	}
	live := map[string]bool{}
	for _, n := range names {
		m, err := readManifest(ctx, t, strings.TrimSuffix(n, ".json")+".cas")
		if err != nil {
			return removed, err // keep every object when a manifest cannot be read
		}
		for _, o := range m {
			live[o] = true
		}
	}
	for _, ns := range cas.Namespaces {
		objs, err := t.List(ctx, "cas/"+ns)
		if err != nil {
			continue
		}
		for _, o := range objs {
			if !live[ns+" sha256:"+strings.TrimPrefix(o, "cas/"+ns+"/")] {
				_ = t.Delete(ctx, o)
			}
		}
	}
	return removed, nil
}

// ListBackups returns the names of the metadata backups in a backup target, oldest first.
func ListBackups(ctx context.Context, t backupstore.Target) ([]string, error) {
	all, err := t.List(ctx, "")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range all {
		if strings.HasPrefix(n, backupPrefix) && strings.HasSuffix(n, ".json") {
			out = append(out, n) // the UTC timestamp in the name sorts chronologically
		}
	}
	return out, nil
}

// ListScheduledBackups returns the metadata backups in the backup directory dir (file paths),
// oldest first.
func ListScheduledBackups(dir string) ([]string, error) {
	names, err := ListBackups(context.Background(), backupstore.Dir{Root: dir})
	if err != nil {
		return nil, err
	}
	for i, n := range names {
		names[i] = filepath.Join(dir, n)
	}
	return names, nil
}

func readManifest(ctx context.Context, t backupstore.Target, name string) ([]string, error) {
	b, err := t.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			out = append(out, l)
		}
	}
	return out, sc.Err()
}

// RestoreScheduledBackup restores a backup that ScheduledBackup wrote into a backup
// directory, given the path of its metadata snapshot (see RestoreScheduledBackupFrom).
func (s *Service) RestoreScheduledBackup(ctx context.Context, path string) (int, error) {
	return s.RestoreScheduledBackupFrom(ctx, backupstore.Dir{Root: filepath.Dir(path)}, filepath.Base(path))
}

// RestoreScheduledBackupFrom restores the backup named name (its metadata snapshot,
// sf-backup-<time>.json) from a backup target: the evidence objects its manifest lists are
// put back into the CAS (a digest that already holds the same bytes is left alone; the CAS
// never overwrites an object; a damaged object fails the restore before metadata is touched),
// then the metadata backup is restored with Restore (admin only, audited, the audit chain and
// its signed anchors verified).
func (s *Service) RestoreScheduledBackupFrom(ctx context.Context, t backupstore.Target, name string) (int, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return 0, err
	}
	if !strings.HasPrefix(name, backupPrefix) || !strings.HasSuffix(name, ".json") || strings.Contains(name, "/") {
		return 0, Invalid("backup name %q: want %s<time>.json", name, backupPrefix)
	}
	objs, err := readManifest(ctx, t, strings.TrimSuffix(name, ".json")+".cas")
	if err != nil {
		return 0, Invalid("backup manifest: %v", err)
	}
	meta, err := t.Get(ctx, name)
	if err != nil {
		return 0, Invalid("backup metadata: %v", err)
	}
	n := 0
	for _, o := range objs {
		ns, d, ok := strings.Cut(o, " ")
		if !ok {
			return n, Invalid("backup manifest line %q", o)
		}
		on, err := objectName(ns, d)
		if err != nil {
			return n, Invalid("%v", err)
		}
		b, err := t.Get(ctx, on)
		if err != nil {
			return n, fmt.Errorf("backup object %s: %w", d, err)
		}
		if cas.Digest(b) != d {
			return n, Invalid("backup object %s does not match its digest", d)
		}
		got, err := s.CAS.Put(ctx, ns, b)
		if err != nil {
			return n, err
		}
		if got != d {
			return n, Invalid("backup object %s holds bytes of %s", d, got)
		}
		n++
	}
	return n, s.Restore(ctx, bytes.NewReader(meta))
}
