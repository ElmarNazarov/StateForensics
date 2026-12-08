package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// localHandler serves the API from the local data directory (embedded file store). The
// file store holds an exclusive lock on the directory for as long as it is open, so the
// MCP server opens it only for the length of each request: the CLI (for example a human
// approving a plan) can use the same directory between MCP calls. Requests are serialised.
// A request that finds the directory held by another process waits up to wait, then fails
// with a CONFLICT that names the cause.
type localHandler struct {
	opts sfrt.Options
	wait time.Duration
	mu   sync.Mutex
}

func newLocalHandler(o sfrt.Options, wait time.Duration) *localHandler {
	return &localHandler{opts: o, wait: wait}
}

func (l *localHandler) open(ctx context.Context) (*sfrt.Runtime, error) {
	deadline := time.Now().Add(l.wait)
	for {
		rt, err := sfrt.Open(ctx, l.opts)
		if err == nil || !errors.Is(err, storage.ErrStoreLocked) || time.Now().After(deadline) {
			return rt, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// issueToken mints the agent's own token with the store opened just for that.
func (l *localHandler) issueToken(ctx context.Context, subject string, scopes []string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rt, err := l.open(ctx)
	if err != nil {
		return "", err
	}
	defer rt.Close()
	tok, _, err := auth.IssueToken(ctx, rt.Svc.Store, subject, scopes, nil, 12*time.Hour)
	return tok, err
}

func (l *localHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rt, err := l.open(r.Context())
	if err != nil {
		e := service.AsError(err)
		if errors.Is(err, storage.ErrStoreLocked) {
			e = service.Conflict("%v; the MCP server retries on the next call", err)
		}
		st := e.Status
		if st == 0 {
			st = http.StatusInternalServerError
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(st)
		_ = json.NewEncoder(w).Encode(map[string]any{"title": http.StatusText(st), "status": st, "code": e.Code, "detail": e.Message})
		return
	}
	defer rt.Close()
	api.New(rt.Svc).Handler().ServeHTTP(w, r)
}
