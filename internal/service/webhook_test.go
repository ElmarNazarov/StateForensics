package service_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Webhook replay protection is shared through the metadata store, so a replay is refused by a
// second API replica and after a restart. file:// secrets resolve only
// inside the receiving project's own secrets directory.
func TestWebhookReplayAcrossReplicasAndProjectScopedSecrets(t *testing.T) {
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mk := func() *service.Service {
		s := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: filepath.Join(dir, "imports"), AllowSelfApproval: true})
		s.Now = func() time.Time { return fixed }
		s.Jobs.Inline = true
		return s
	}
	a, b := mk(), mk()
	ctx := as("alice")
	pa := m(a.CreateProject(ctx, service.CreateProject{Name: "a"}))
	pb := m(a.CreateProject(ctx, service.CreateProject{Name: "b"}))
	// Only project B owns the secret file; project A must not be able to use it.
	if err := os.MkdirAll(filepath.Join(dir, "secrets", pb.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets", pb.ID, "wh.key"), []byte("whsec-b"), 0o600); err != nil {
		t.Fatal(err)
	}
	srcA := m(a.CreateSource(ctx, pa.ID, webhookSpec("file://wh.key")))
	m(a.ApproveSource(ctx, pa.ID, srcA.ID))
	payload := []byte(`{"event_id":"e-1","order_id":"A1"}`)
	sigB := sources.SignWebhook([]byte("whsec-b"), fixed, payload)
	if _, err := a.ReceiveWebhook(ctx, pa.ID, srcA.ID, sigB, "", payload); err == nil {
		t.Fatal("project A must not resolve project B's file secret")
	}
	srcB := m(a.CreateSource(ctx, pb.ID, webhookSpec("file://wh.key")))
	m(a.ApproveSource(ctx, pb.ID, srcB.ID))
	if n, err := a.ReceiveWebhook(ctx, pb.ID, srcB.ID, sigB, "n-1", payload); err != nil || n != 1 {
		t.Fatalf("signed webhook on replica a: n=%d err=%v", n, err)
	}
	if _, err := b.ReceiveWebhook(ctx, pb.ID, srcB.ID, sigB, "n-2", payload); code(err) != service.CodeConflict {
		t.Fatalf("replay on replica b must be a conflict, got %v", err)
	}
	restarted := mk()
	if _, err := restarted.ReceiveWebhook(ctx, pb.ID, srcB.ID, sigB, "", payload); code(err) != service.CodeConflict {
		t.Fatalf("replay after restart must be a conflict, got %v", err)
	}
}

// The replay key of a delivery whose ingest failed after verification is released, so
// the sender's retry of the same signed body is accepted; once a delivery has been ingested a
// replay is still refused.
func TestWebhookRetryAfterFailedIngestIsAccepted(t *testing.T) {
	svc := newSvc(t)
	ctx := as("alice")
	prj := m(svc.CreateProject(ctx, service.CreateProject{Name: "wh"}))
	t.Setenv(sources.ProjectSecretEnvPrefix(prj.ID)+"WH_RETRY", "whsec-retry")
	src := m(svc.CreateSource(ctx, prj.ID, webhookSpec("env://"+sources.ProjectSecretEnvPrefix(prj.ID)+"WH_RETRY")))
	m(svc.ApproveSource(ctx, prj.ID, src.ID))
	payload := []byte(`{"event_id":"e-1","order_id":"A1"}`)
	sig := sources.SignWebhook([]byte("whsec-retry"), fixed, payload)
	// The ingest fails after the signature was verified (here: the request is cancelled while
	// the engine normalizes the records).
	failing, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := svc.ReceiveWebhook(failing, prj.ID, src.ID, sig, "n-1", payload); err == nil {
		t.Fatal("expected the cancelled delivery to fail")
	}
	if n, err := svc.ReceiveWebhook(ctx, prj.ID, src.ID, sig, "n-1", payload); err != nil || n != 1 {
		t.Fatalf("retry after a failed ingest: n=%d err=%v", n, err)
	}
	if _, err := svc.ReceiveWebhook(ctx, prj.ID, src.ID, sig, "n-2", payload); code(err) != service.CodeConflict {
		t.Fatalf("replay of an ingested delivery must be a conflict, got %v", err)
	}
}

// Push batches take their revision from the monotonic per-source batch counter, like
// pull batches, so batch listings of a webhook source are ordered.
func TestWebhookBatchesUseMonotonicRevision(t *testing.T) {
	svc := newSvc(t)
	ctx := as("alice")
	prj := m(svc.CreateProject(ctx, service.CreateProject{Name: "wh-rev"}))
	t.Setenv(sources.ProjectSecretEnvPrefix(prj.ID)+"WH_REV", "whsec-rev")
	src := m(svc.CreateSource(ctx, prj.ID, webhookSpec("env://"+sources.ProjectSecretEnvPrefix(prj.ID)+"WH_REV")))
	m(svc.ApproveSource(ctx, prj.ID, src.ID))
	for i, body := range []string{`{"event_id":"e-1","order_id":"A1"}`, `{"event_id":"e-2","order_id":"A2"}`} {
		svc.Now = func() time.Time { return fixed.Add(time.Duration(i) * time.Minute) }
		payload := []byte(body)
		if _, err := svc.ReceiveWebhook(ctx, prj.ID, src.ID, sources.SignWebhook([]byte("whsec-rev"), svc.Now(), payload), "", payload); err != nil {
			t.Fatal(err)
		}
	}
	revs := map[int]bool{}
	for _, b := range m(svc.ListBatches(ctx, prj.ID, src.ID)) {
		revs[b.Revision] = true
	}
	if !revs[1] || !revs[2] || len(revs) != 2 {
		t.Fatalf("webhook batch revisions %v, want 1 and 2", revs)
	}
	if got := m(svc.GetSource(ctx, prj.ID, src.ID)).BatchRevision; got != 2 {
		t.Fatalf("source batch_revision = %d, want 2", got)
	}
}
