package service_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Pods sharing one /data volume (the Helm default) start together; they must all end up with
// the same generated bundle signing key, never one each with the last writer winning.
func TestPodsSharingDataDirAgreeOnGeneratedSigningKey(t *testing.T) {
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	for round := 0; round < 10; round++ {
		dir := t.TempDir()
		const pods = 4
		keys := make([]string, pods)
		var wg sync.WaitGroup
		for i := 0; i < pods; i++ {
			st, err := storage.NewFileStore(filepath.Join(dir, "meta", string(rune('a'+i))))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			s := service.New(st, cas.FS{Root: filepath.Join(dir, "cas")}, engine.New(), service.Config{DataDir: dir, ImportRoot: filepath.Join(dir, "imports")})
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				pk, err := s.PublicKey(context.Background())
				if err != nil {
					t.Error(err)
				}
				keys[i] = pk
			}(i)
		}
		wg.Wait()
		for i := 1; i < pods; i++ {
			if keys[i] != keys[0] {
				t.Fatalf("round %d: pods generated different signing keys: %v", round, keys)
			}
		}
	}
}
