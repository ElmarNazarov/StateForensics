package main

import (
	"context"
	"net/http/httptest"
	"os"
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

func runCLI(t *testing.T, args ...string) error {
	t.Helper()
	root := newRoot()
	root.SetArgs(args)
	devnull, _ := os.Open(os.DevNull)
	old := os.Stdout
	os.Stdout = devnull // the CLI prints to stdout; the test checks the server state
	defer func() { os.Stdout = old; devnull.Close() }()
	return root.ExecuteContext(context.Background())
}

// SF-NFR-15 / SF-T-01: `stateforensics token list` and `token revoke` work against a server;
// a revoked token is refused at once, and another subject's token cannot be revoked.
func TestCLITokenListAndRevoke(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() }) // an open store keeps its directory on Windows
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir})
	srv := httptest.NewServer(api.New(svc).Handler())
	defer srv.Close()
	ctx := context.Background()
	alice, _, _ := auth.IssueToken(ctx, st, "alice", nil, nil, time.Hour)
	_, bobRec, _ := auth.IssueToken(ctx, st, "bob", nil, nil, time.Hour)
	ci, ciRec, _ := auth.IssueToken(ctx, st, "alice", []string{"read"}, nil, time.Hour)

	if err := runCLI(t, "--server", srv.URL, "--token", alice, "token", "list"); err != nil {
		t.Fatalf("token list: %v", err)
	}
	if err := runCLI(t, "--server", srv.URL, "--token", alice, "token", "revoke", bobRec.ID); service.AsError(err).Code != service.CodeNotFound {
		t.Fatalf("revoking another subject's token: %v", err)
	}
	if err := runCLI(t, "--server", srv.URL, "--token", alice, "token", "revoke", ciRec.ID); err != nil {
		t.Fatalf("token revoke: %v", err)
	}
	if _, err := auth.Authenticate(ctx, st, ci); err == nil {
		t.Fatal("revoked token still authenticates")
	}
	if err := runCLI(t, "--server", srv.URL, "--token", ci, "token", "list"); service.AsError(err).Code != service.CodeUnauthenticated {
		t.Fatalf("revoked token used by the CLI: %v", err)
	}
	var got domain.APIToken
	if err := st.Get(ctx, storage.KToken, storage.GlobalProject, ciRec.ID, &got); err != nil || got.RevokedAt == nil {
		t.Fatalf("revocation not recorded: %+v %v", got, err)
	}
}
