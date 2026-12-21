package daemon

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// stateMetricsTTL bounds how often a process recomputes the store-derived gauges.
const stateMetricsTTL = 15 * time.Second

// Observe sets up the observability of a server process (§17.3): JSON logs with trace and
// request ids and redaction, the tracer provider (SF_OTEL_EXPORTER=none|otlp; spans are
// always created so ids correlate), build info and the store-derived gauges
// (SF_METRICS_STATE=0 turns them off for this process). With runtime set it also registers
// the Go runtime and process collectors on the service registry (worker, connector; the API
// registers its own). The returned function flushes pending spans.
func Observe(ctx context.Context, component string, svc *service.Service, runtime bool) (func(), error) {
	slog.SetDefault(telemetry.NewJSONLogger(os.Stdout))
	shutdown, err := telemetry.Setup(ctx, telemetry.ConfigFromEnv("stateforensics-"+component, service.Version))
	if err != nil {
		return nil, err
	}
	if runtime {
		svc.Metrics.RuntimeCollectors()
	}
	svc.Metrics.Set(telemetry.MBuildInfo, 1, service.Version, component)
	if os.Getenv("SF_METRICS_STATE") != "0" {
		if err := svc.EnableStateMetrics(stateMetricsTTL); err != nil {
			return nil, err
		}
	}
	return func() { _ = shutdown(context.WithoutCancel(ctx)) }, nil
}

// ServeProcessMetrics serves /metrics and /healthz on SF_METRICS_LISTEN (worker and
// connector; off when unset) with the optional SF_METRICS_TOKEN(_FILE) bearer token.
func ServeProcessMetrics(ctx context.Context, svc *service.Service) error {
	addr := os.Getenv("SF_METRICS_LISTEN")
	if addr == "" {
		return nil
	}
	tok, err := telemetry.MetricsToken()
	if err != nil {
		return err
	}
	bound, err := telemetry.ServeMetrics(ctx, addr, tok, svc.Metrics.Registry())
	if err != nil {
		return err
	}
	slog.Info("metrics listening", "addr", bound, "token_required", tok != "")
	return nil
}
