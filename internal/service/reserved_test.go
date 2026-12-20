package service_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// In local mode the import root may contain the data dir; the CLI's
// own admin token file (cli.json) must still never be readable as a source.
func TestCLITokenFileIsProtected(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, ".stateforensics")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "cli.json"), []byte(`{"local_token":"sf_secret"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := storage.NewFileStore(filepath.Join(data, "meta"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st, cas.FS{Root: filepath.Join(data, "cas")}, engine.New(), service.Config{DataDir: data, ImportRoot: root})
	spec := domain.SourceSpec{SourceID: "x", Adapter: "jsonl-v1", Location: ".stateforensics/cli.json"}
	if _, err := sources.Open(spec, svc.Env); err == nil {
		t.Fatal("cli.json must not be readable as a source")
	}
}
