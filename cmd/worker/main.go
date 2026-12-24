// Command stateforensics-worker executes queued jobs (ingest, reconcile, rehearse) with
// leases and heartbeats, reaps expired leases, fires approved schedules and applies retention.
//
// Team profile: SF_WORKER_POOLS selects the pools it serves ("core" for ingest and
// reconciliation, "lab" for rehearsals; default every pool), SF_QUOTA_* the cluster-wide
// quotas, and SF_CLICKHOUSE_URL an optional analytical index kept in sync by core workers.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/stateforensics/stateforensics/internal/analytics"
	"github.com/stateforensics/stateforensics/internal/daemon"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

func main() {
	slog.SetDefault(telemetry.NewJSONLogger(os.Stdout))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// run serves jobs until ctx is cancelled and the workers have drained.
func run(ctx context.Context) error {
	rt, err := sfrt.Open(ctx, sfrt.Options{})
	if err != nil {
		return err
	}
	defer rt.Close()
	flush, err := daemon.Observe(ctx, "worker", rt.Svc, true)
	if err != nil {
		return err
	}
	defer flush()
	// Metrics (and /healthz) on SF_METRICS_LISTEN; SF_HEALTH_LISTEN keeps serving /healthz.
	if err := daemon.ServeProcessMetrics(ctx, rt.Svc); err != nil {
		return err
	}
	if addr := os.Getenv("SF_HEALTH_LISTEN"); addr != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"status":"ok"}`)) })
		go func() {
			_ = (&http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}).ListenAndServe()
		}()
	}
	host, _ := os.Hostname()
	pools := rt.Svc.Jobs.Pools
	if len(pools) == 0 {
		pools = service.KnownPools
	}
	slog.Info("worker started", "owner", host, "pools", pools, "quota", rt.Svc.Jobs.Quota)
	if rt.Svc.Jobs.Serves(service.PoolCore) {
		if ch := analytics.FromEnv(); ch != nil {
			go daemon.Analytics(ctx, rt.Svc, ch, time.Duration(daemon.EnvInt("SF_CLICKHOUSE_SYNC_SECONDS", 60))*time.Second)
		}
	}
	daemon.Worker(ctx, rt.Svc, "worker-"+host, daemon.EnvInt("SF_WORKER_CONCURRENCY", 4))
	slog.Info("worker drained")
	return nil
}
