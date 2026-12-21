// Command stateforensics-api serves the REST API and, optionally, the static web UI and an
// embedded worker (SF_EMBEDDED_WORKER=1, the default for single-node installs).
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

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
	lc := listenConfig{Addr: daemon.Env("SF_LISTEN", "127.0.0.1:8080"), CertFile: os.Getenv("SF_TLS_CERT"), KeyFile: os.Getenv("SF_TLS_KEY"),
		TerminatedUpstream: envBool(os.Getenv("SF_TLS_TERMINATED_UPSTREAM")), PublishedLoopbackOnly: envBool(os.Getenv("SF_LISTEN_PUBLISHED_LOOPBACK_ONLY"))}
	mode, err := lc.tlsMode()
	if err != nil {
		return err // refuse before starting workers or writing a bootstrap token
	}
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
		v, err := auth.NewOIDC(ctx, auth.OIDCConfig{Issuer: iss, ClientID: os.Getenv("SF_OIDC_CLIENT_ID"), SubjectClaim: daemon.Env("SF_OIDC_SUBJECT_CLAIM", "sub"),
			Namespace: os.Getenv("SF_OIDC_NAMESPACE")})
		if err != nil {
			return err
		}
		srv.OIDC = v
	}
	if daemon.Env("SF_EMBEDDED_WORKER", "1") == "1" {
		host, _ := os.Hostname()
		go daemon.Worker(ctx, svc, "api-"+host, daemon.EnvInt("SF_WORKER_CONCURRENCY", 2))
	}
	srv.SecureCookies = secureCookies(mode)
	return serve(ctx, lc, srv.Handler())
}
