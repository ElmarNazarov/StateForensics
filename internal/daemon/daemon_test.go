package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func newSvc(t *testing.T) *service.Service {
	t.Helper()
	st, err := storage.NewFileStore("")
	if err != nil {
		t.Fatal(err)
	}
	return service.New(st, cas.FS{Root: t.TempDir()}, engine.New(), service.Config{DataDir: t.TempDir()})
}

// TestConnectorPollsEveryStreamingSource: the poller must page past the store's 1000-item
// list limit, otherwise sources sorted later are silently never polled.
func TestConnectorPollsEveryStreamingSource(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	for i := 0; i < 1002; i++ {
		src := domain.Source{ID: fmt.Sprintf("src_%04d", i), ProjectID: fmt.Sprintf("p%d", i%3), State: domain.SrcStreaming, Approved: true}
		if i == 0 {
			src.State = domain.SrcStopped
		}
		if err := svc.Store.Put(ctx, storage.KSource, src.ProjectID, src.ID, src); err != nil {
			t.Fatal(err)
		}
	}
	polled := pollStreaming(ctx, svc, time.Minute)
	if len(polled) != 1001 {
		t.Fatalf("streaming source beyond the first page was not polled: %d of 1001", len(polled))
	}
}
