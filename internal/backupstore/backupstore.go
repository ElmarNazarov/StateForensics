// Package backupstore keeps scheduled backups (spec §17.3 backup/restore, SF-NFR-18) in a
// local directory or in an S3-compatible bucket. A backup is a set of named objects: the
// metadata snapshot, its object manifest and one copy of every CAS object. Names are
// relative, slash-separated and restricted to [A-Za-z0-9._-] segments, so a name can never
// leave the directory or the bucket prefix it is stored under.
package backupstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrNotFound reports a backup object that does not exist.
var ErrNotFound = errors.New("backup object not found")

// ErrChecksum reports a backup object whose bytes do not match the checksum recorded when it
// was written (a damaged or replaced object in the backup store).
var ErrChecksum = errors.New("backup object does not match its checksum")

// Target stores backup objects. Put replaces an object of the same name as a whole (a reader
// sees the old or the new bytes, never a mix); Get returns ErrNotFound for a missing object.
type Target interface {
	Put(ctx context.Context, name string, b []byte) error
	Get(ctx context.Context, name string) ([]byte, error)
	Has(ctx context.Context, name string) (bool, error)
	// List returns the names of the objects directly under dir ("" is the top level), sorted.
	List(ctx context.Context, dir string) ([]string, error)
	// Delete removes an object; a missing object is not an error.
	Delete(ctx context.Context, name string) error
	// Location describes where an object is kept (a path or an s3:// URL), for logs.
	Location(name string) string
}

// ValidName checks a backup object name: one or more segments separated by "/", each made of
// [A-Za-z0-9._-], not starting with "." (reserved for temporary files and "..").
func ValidName(name string) error {
	if name == "" {
		return errors.New("empty backup object name")
	}
	for _, seg := range strings.Split(name, "/") {
		if err := validSegment(seg); err != nil {
			return fmt.Errorf("invalid backup object name %q: %w", name, err)
		}
	}
	return nil
}

func validDir(dir string) error {
	if dir == "" {
		return nil
	}
	return ValidName(dir)
}

func validSegment(seg string) error {
	if seg == "" || strings.HasPrefix(seg, ".") {
		return errors.New("empty segment or segment starting with a dot")
	}
	for _, c := range seg {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("character %q is not allowed", c)
		}
	}
	return nil
}

func join(dir, base string) string {
	if dir == "" {
		return base
	}
	return dir + "/" + base
}
