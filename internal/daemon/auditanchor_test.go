package daemon

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// TestWorkerAppliesAuditRetentionAndAnchorsHead (§17.3, §11): a worker applies retention when
// it starts (then hourly), so an audit event older than the 90-day default is pruned without
// any configuration; it anchors the audit head on its interval and once more at shutdown, so
// the events written before the stop are covered by a signed anchor.
func TestWorkerAppliesAuditRetentionAndAnchorsHead(t *testing.T) {
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	svc := newSvc(t)
	bg := context.Background()
	if _, err := svc.Store.AppendAudit(bg, domain.AuditEvent{ProjectID: storage.GlobalProject, Actor: "alice", Action: "test.old", Time: time.Now().Add(-91 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { Worker(ctx, svc, "w-test", 1); close(done) }()
	deadline := time.Now().Add(20 * time.Second)
	for {
		cp, _ := svc.Store.AuditCheckpoint(bg)
		if cp.Seq > 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the worker did not apply audit retention at start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Written after the interval anchor; only the shutdown anchor can cover it.
	last, err := svc.Store.AppendAudit(bg, domain.AuditEvent{ProjectID: storage.GlobalProject, Actor: "alice", Action: "test.before-stop", Time: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("worker did not stop")
	}
	anchors, err := svc.Store.ListAuditAnchors(bg)
	if err != nil || len(anchors) == 0 {
		t.Fatalf("no audit anchors: %v", err)
	}
	head := anchors[len(anchors)-1]
	if head.Seq < last.Seq || head.Reason != "shutdown" {
		t.Fatalf("the shutdown anchor must cover the last event %d: %+v", last.Seq, head)
	}
	rep, err := svc.VerifyAudit(bg)
	if err != nil || !rep.OK || rep.UnanchoredEvents != 0 {
		t.Fatalf("after shutdown: %+v %v", rep, err)
	}
}
