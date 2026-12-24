// Command stateforensics-connector polls approved sources in the STREAMING state and submits
// bounded ingest jobs (Kafka without a consumer group, RabbitMQ mirror queues, REST/OData
// deltas). Checkpoints commit only after durable append.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/stateforensics/stateforensics/internal/daemon"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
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

// run polls streaming sources until ctx is cancelled.
func run(ctx context.Context) error {
	rt, err := sfrt.Open(ctx, sfrt.Options{})
	if err != nil {
		return err
	}
	defer rt.Close()
	flush, err := daemon.Observe(ctx, "connector", rt.Svc, true)
	if err != nil {
		return err
	}
	defer flush()
	if err := daemon.ServeProcessMetrics(ctx, rt.Svc); err != nil {
		return err
	}
	iv := time.Duration(daemon.EnvInt("SF_STREAM_INTERVAL_SECONDS", 30)) * time.Second
	slog.Info("connector started", "interval", iv.String())
	daemon.Connector(ctx, rt.Svc, iv)
	return nil
}
