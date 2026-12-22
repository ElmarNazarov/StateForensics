package service

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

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
	Path    string `json:"path"`
	Bytes   int    `json:"bytes"`
	Objects int    `json:"objects"`
	Copied  int    `json:"copied"`
	Removed int    `json:"removed"`
}

// ScheduledBackup writes a backup of the metadata store into Config.BackupDir (§17.3
// backup/restore). The metadata backup is one consistent snapshot (sf-backup-<time>.json,
// published by rename, so a crash never leaves a partial file under that name). When the CAS
// can list its objects, every evidence object is copied to BackupDir/cas/<namespace>/<hex>
// (content-addressed: an object is copied once and never rewritten) and the backup's
// manifest (sf-backup-<time>.cas) lists the objects it needs. Only the newest
// Config.BackupKeep backups are kept; objects no kept manifest lists are removed with them,
// so expired evidence leaves the backups when its last backup rotates out.
//
// The backup interval bounds the recovery point: a restore from the backups alone loses at
// most the writes since the newest backup. It runs as the system (no principal) and is
// meant for the worker loop, not for API callers (they use Backup).
func (s *Service) ScheduledBackup(ctx context.Context) (ScheduledBackupInfo, error) {
	var info ScheduledBackupInfo
	dir := s.Cfg.BackupDir
	if dir == "" {
		return info, errors.New("scheduled backups are disabled (no backup directory)")
	}
	if err := os.MkdirAll(filepath.Join(dir, "cas"), 0o700); err != nil {
		return info, err
	}
	stamp := s.Now().UTC().Format("20060102T150405.000000000Z")
	base := filepath.Join(dir, backupPrefix+stamp)
	// Objects first: the metadata snapshot taken afterwards may reference an object written
	// meanwhile, which the next backup copies; objects referenced at snapshot time and
	// written before it are all present.
	var manifest bytes.Buffer
	if l, ok := s.CAS.(cas.Lister); ok {
		for _, ns := range cas.Namespaces {
			err := l.List(ctx, ns, func(d string) error {
				info.Objects++
				copied, err := s.copyObject(ctx, dir, ns, d)
				if err != nil {
					return err
				}
				if copied {
					info.Copied++
				}
				fmt.Fprintf(&manifest, "%s %s\n", ns, d)
				return nil
			})
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return info, fmt.Errorf("copy %s objects: %w", ns, err)
			}
		}
	}
	if err := writeFileAtomic(base+".cas", manifest.Bytes()); err != nil {
		return info, err
	}
	s.anchorBestEffort(ctx, "backup")
	var meta bytes.Buffer
	if err := s.Store.Backup(ctx, &meta); err != nil {
		_ = os.Remove(base + ".cas")
		return info, err
	}
	if err := writeFileAtomic(base+".json", meta.Bytes()); err != nil {
		_ = os.Remove(base + ".cas")
		return info, err
	}
	info.Path, info.Bytes = base+".json", meta.Len()
	removed, err := s.rotateBackups(dir)
	info.Removed = removed
	return info, err
}

// objectPath is where a backup keeps one CAS object.
func objectPath(dir, ns, digest string) (string, error) {
	hexd, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hexd) != 64 || strings.Trim(hexd, "0123456789abcdef") != "" {
		return "", fmt.Errorf("unexpected CAS digest %q", digest)
	}
	return filepath.Join(dir, "cas", ns, hexd), nil
}

func (s *Service) copyObject(ctx context.Context, dir, ns, digest string) (bool, error) {
	p, err := objectPath(dir, ns, digest)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(p); err == nil {
		return false, nil
	}
	b, err := s.CAS.Get(ctx, ns, digest)
	if err != nil {
		return false, err
	}
	if cas.Digest(b) != digest {
		return false, fmt.Errorf("CAS object %s does not match its digest", digest)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return false, err
	}
	return true, writeFileAtomic(p, b)
}

// rotateBackups keeps the newest BackupKeep backups and removes the objects that no kept
// manifest lists.
func (s *Service) rotateBackups(dir string) (int, error) {
	keep := s.Cfg.BackupKeep
	if keep <= 0 {
		keep = DefaultBackupKeep
	}
	names, err := ListScheduledBackups(dir)
	if err != nil {
		return 0, err
	}
	removed := 0
	if len(names) > keep {
		for _, n := range names[:len(names)-keep] {
			if err := os.Remove(n); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return removed, err
			}
			_ = os.Remove(strings.TrimSuffix(n, ".json") + ".cas")
			removed++
		}
		names = names[len(names)-keep:]
	}
	if removed == 0 {
		return 0, nil
	}
	live := map[string]bool{}
	for _, n := range names {
		m, err := readManifest(strings.TrimSuffix(n, ".json") + ".cas")
		if err != nil {
			return removed, err // keep every object when a manifest cannot be read
		}
		for _, o := range m {
			live[o] = true
		}
	}
	for _, ns := range cas.Namespaces {
		root := filepath.Join(dir, "cas", ns)
		ents, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !e.IsDir() && !live[ns+" sha256:"+e.Name()] && !strings.HasPrefix(e.Name(), ".") {
				_ = os.Remove(filepath.Join(root, e.Name()))
			}
		}
	}
	return removed, nil
}

// ListScheduledBackups returns the metadata backups in dir, oldest first.
func ListScheduledBackups(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if n := e.Name(); !e.IsDir() && strings.HasPrefix(n, backupPrefix) && strings.HasSuffix(n, ".json") {
			out = append(out, filepath.Join(dir, n))
		}
	}
	sort.Strings(out) // the UTC timestamp in the name sorts chronologically
	return out, nil
}

func readManifest(p string) ([]string, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			out = append(out, l)
		}
	}
	return out, sc.Err()
}

// RestoreScheduledBackup restores a backup written by ScheduledBackup: the evidence objects
// its manifest lists are put back into the CAS (a digest that already holds the same bytes
// is left alone; the CAS never overwrites an object), then the metadata backup is restored
// with Restore (admin only, audited, the audit chain verified).
func (s *Service) RestoreScheduledBackup(ctx context.Context, path string) (int, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return 0, err
	}
	dir := filepath.Dir(path)
	objs, err := readManifest(strings.TrimSuffix(path, ".json") + ".cas")
	if err != nil {
		return 0, Invalid("backup manifest: %v", err)
	}
	n := 0
	for _, o := range objs {
		ns, d, ok := strings.Cut(o, " ")
		if !ok || !slices.Contains(cas.Namespaces, ns) {
			return n, Invalid("backup manifest line %q", o)
		}
		p, err := objectPath(dir, ns, d)
		if err != nil {
			return n, Invalid("%v", err)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return n, fmt.Errorf("backup object %s: %w", d, err)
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
	f, err := os.Open(path)
	if err != nil {
		return n, err
	}
	defer f.Close()
	return n, s.Restore(ctx, f)
}

// writeFileAtomic writes b to a unique temporary file next to p and renames it into place.
func writeFileAtomic(p string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}
