package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

// TestBootstrapAdminIssuesOnlyOnce: pods with their own (emptyDir) data directory share one
// metadata store; restarts and replicas must not each mint another 90-day admin token.
func TestBootstrapAdminIssuesOnlyOnce(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	pod1, pod2 := t.TempDir(), t.TempDir()
	for _, dir := range []string{pod1, pod2, pod1} {
		if err := BootstrapAdmin(ctx, svc, dir, "admin"); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(pod1, "bootstrap-admin.token")) // emptyDir lost on restart
	}
	var toks []domain.APIToken
	if _, err := svc.Store.List(ctx, storage.KToken, storage.GlobalProject, storage.ListQuery{}, &toks); err != nil {
		t.Fatal(err)
	}
	if len(toks) != 1 {
		t.Fatalf("bootstrap must issue exactly one admin token, got %d", len(toks))
	}
	if _, err := os.Stat(filepath.Join(pod2, "bootstrap-admin.token")); err == nil {
		t.Fatal("a pod that did not issue the token must not write a token file")
	}
}
