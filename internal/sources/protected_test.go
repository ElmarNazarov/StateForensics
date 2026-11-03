package sources

import (
	"path/filepath"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// File sources never read the platform's reserved data paths, even when the import root
// overlaps the data directory.
func TestFileSourceRefusesProtectedPaths(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "bootstrap-admin.token", "sf_deadbeef\n")
	writeFile(t, dir, "ok.csv", "id\n1\n")
	env := Env{ImportRoot: dir, Protected: []string{filepath.Join(dir, "bootstrap-admin.token")}, Now: fixedNow}
	if _, err := Open(domain.SourceSpec{SourceID: "x", Adapter: "csv-v1", Location: "bootstrap-admin.token"}, env); err == nil {
		t.Fatal("protected path must not be readable as a source")
	}
	if _, err := Open(domain.SourceSpec{SourceID: "x", Adapter: "jsonl-v1", Location: "./bootstrap-admin.token"}, env); err == nil {
		t.Fatal("protected path must not be readable as a source")
	}
	if _, err := Open(domain.SourceSpec{SourceID: "x", Adapter: "kafka-v1", Location: "bootstrap-admin.token"}, env); err == nil {
		t.Fatal("protected path must not be readable as a stream fixture")
	}
	if _, err := Open(domain.SourceSpec{SourceID: "x", Adapter: "csv-v1", Location: "ok.csv"}, env); err != nil {
		t.Fatalf("ordinary import refused: %v", err)
	}
}
