package storage

import (
	"context"
	"io/fs"
	"strconv"
	"strings"
	"time"
)

// Info describes the metadata store for `doctor` and the clock-skew gauge.
type Info struct {
	Backend       string    `json:"backend"`        // "postgres" or "file"
	ServerVersion string    `json:"server_version"` // PostgreSQL server_version; "" for the file store
	SchemaVersion int64     `json:"schema_version"` // applied goose migration level; 0 for the file store
	Now           time.Time `json:"now"`            // the store's clock (database now())
}

// InfoProvider is implemented by stores that can describe themselves.
type InfoProvider interface {
	Info(ctx context.Context) (Info, error)
}

// ExpectedSchemaVersion is the highest migration embedded in this binary: the level a
// PostgreSQL store must be at after start-up migrations.
func ExpectedSchemaVersion() int64 {
	var max int64
	entries, _ := fs.ReadDir(migrations, "migrations")
	for _, e := range entries {
		n, _, ok := strings.Cut(e.Name(), "_")
		if !ok || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		if v, err := strconv.ParseInt(n, 10, 64); err == nil && v > max {
			max = v
		}
	}
	return max
}

// Info reports the PostgreSQL server version, the applied migration level and the
// database clock (one round trip).
func (s *PGStore) Info(ctx context.Context) (Info, error) {
	in := Info{Backend: "postgres"}
	err := s.pool.QueryRow(ctx, `SELECT current_setting('server_version'), now(),
		COALESCE((SELECT max(version_id) FROM goose_db_version WHERE is_applied), 0)`).Scan(&in.ServerVersion, &in.Now, &in.SchemaVersion)
	return in, err
}

// Info reports the local file store; it has no server clock or migrations.
func (s *FileStore) Info(context.Context) (Info, error) {
	return Info{Backend: "file", Now: time.Now().UTC()}, nil
}
