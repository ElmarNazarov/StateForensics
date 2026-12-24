package main

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// SF-FR-34: the §9 surface commands reach the API with the caller's token and map its
// stable error codes (entity views, reconciliation resume/review, rule components, plan
// cancel).
func TestCLISurfaceCommands(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir})
	srv := httptest.NewServer(api.New(svc).Handler())
	defer srv.Close()
	ctx := context.Background()
	alice, _, _ := auth.IssueToken(ctx, st, "alice", nil, nil, time.Hour)
	reader, _, _ := auth.IssueToken(ctx, st, "alice", []string{"read"}, nil, time.Hour)
	prj, err := svc.CreateProject(auth.With(ctx, &auth.Principal{Subject: "alice", Kind: "user"}), service.CreateProject{Name: "cli-surface"})
	if err != nil {
		t.Fatal(err)
	}
	plan := domain.RecoveryPlan{ID: "plan_1", ProjectID: prj.ID, State: "PROPOSED", CreatedBy: "alice", ExpiresAt: time.Now().Add(time.Hour)}
	if err := st.Create(ctx, storage.KPlan, prj.ID, plan.ID, plan); err != nil {
		t.Fatal(err)
	}
	as := func(tok string, args ...string) error {
		return runCLI(t, append([]string{"--server", srv.URL, "--token", tok, "--project", prj.ID}, args...)...)
	}
	codeOf := func(err error) string {
		if err == nil {
			return ""
		}
		return service.AsError(err).Code
	}
	for _, c := range []string{"mappings", "authorities", "invariants"} {
		if err := as(reader, "rules", c, "list"); err != nil {
			t.Fatalf("rules %s list: %v", c, err)
		}
	}
	if err := as(reader, "cancel-plan", "plan_1"); codeOf(err) != service.CodePolicyDenied {
		t.Fatalf("cancel-plan with a read token: %v", err)
	}
	if err := as(alice, "cancel-plan", "plan_1", "--reason", "replaced"); err != nil {
		t.Fatalf("cancel-plan: %v", err)
	}
	var got domain.RecoveryPlan
	if err := st.Get(ctx, storage.KPlan, prj.ID, plan.ID, &got); err != nil || got.State != service.PlanCancelled || got.CancelReason != "replaced" {
		t.Fatalf("plan after cancel: %+v %v", got, err)
	}
	if err := as(alice, "entity", "views", "order_line:10482|1"); codeOf(err) != service.CodeNotFound {
		t.Fatalf("entity views without a run: %v", err)
	}
	if err := as(alice, "reconcile", "resume", "rec_none"); codeOf(err) != service.CodeNotFound {
		t.Fatalf("reconcile resume: %v", err)
	}
	if err := as(alice, "reconcile", "review", "rec_none", "accept"); codeOf(err) != service.CodeNotFound {
		t.Fatalf("reconcile review: %v", err)
	}
	if err := as(alice, "rules", "invariants", "approve", "rs_none"); codeOf(err) != service.CodeNotFound {
		t.Fatalf("rules invariants approve: %v", err)
	}
}
