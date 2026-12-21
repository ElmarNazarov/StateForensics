// Command stateforensics-api serves the REST API and, optionally, the static web UI and an
// embedded worker (SF_EMBEDDED_WORKER=1, the default for single-node installs).
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/daemon"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

func main() {
	slog.SetDefault(telemetry.NewJSONLogger(os.Stdout))
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rt, err := sfrt.Open(ctx, sfrt.Options{})
	if err != nil {
		return err
	}
	defer rt.Close()
	svc := rt.Svc
	flush, err := daemon.Observe(ctx, "api", svc, false)
	if err != nil {
		return err
	}
	defer flush()
	if err := daemon.BootstrapAdmin(ctx, svc, sfrt.DefaultDataDir(), os.Getenv("SF_BOOTSTRAP_ADMIN")); err != nil {
		return err
	}
	srv := api.New(svc)
	srv.WebDir = os.Getenv("SF_WEB_DIR")
	if srv.MetricsToken, err = telemetry.MetricsToken(); err != nil {
		return err
	}
	if iss := os.Getenv("SF_OIDC_ISSUER"); iss != "" {
		v, err := auth.NewOIDCVerifier(ctx, iss, os.Getenv("SF_OIDC_CLIENT_ID"), daemon.Env("SF_OIDC_SUBJECT_CLAIM", "sub"))
		if err != nil {
			return err
		}
		srv.OIDC = v
	}
	if daemon.Env("SF_EMBEDDED_WORKER", "1") == "1" {
		host, _ := os.Hostname()
		go daemon.Worker(ctx, svc, "api-"+host, daemon.EnvInt("SF_WORKER_CONCURRENCY", 2))
	}
	addr := daemon.Env("SF_LISTEN", "127.0.0.1:8080")
	hs := &http.Server{Addr: addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	slog.Info("listening", "addr", addr)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
