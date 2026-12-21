package storage

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestExpectedSchemaVersionIsHighestEmbeddedMigration(t *testing.T) {
	if v := ExpectedSchemaVersion(); v < 1 {
		t.Fatalf("expected schema version %d", v)
	}
}

func TestFileStoreInfo(t *testing.T) {
	s, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var _ InfoProvider = s
	in, err := s.Info(context.Background())
	if err != nil || in.Backend != "file" || in.SchemaVersion != 0 || time.Since(in.Now) > time.Minute {
		t.Fatalf("file store info %+v %v", in, err)
	}
}

// §17.4 doctor: the PostgreSQL store reports its server version, the applied migration level
// (equal to the embedded level after start-up) and the database clock.
func TestPGStoreInfoReportsVersionSchemaAndClock(t *testing.T) {
	dsn := os.Getenv("SF_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("SF_TEST_PG_DSN not set (run `just go-test-pg`)")
	}
	s, err := NewPGStore(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var _ InfoProvider = s
	in, err := s.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if in.Backend != "postgres" || !strings.Contains(in.ServerVersion, ".") || in.SchemaVersion != ExpectedSchemaVersion() {
		t.Fatalf("pg info %+v, want schema %d", in, ExpectedSchemaVersion())
	}
	if d := time.Since(in.Now); d > time.Minute || d < -time.Minute {
		t.Fatalf("database clock %v far from local clock", in.Now)
	}
}
