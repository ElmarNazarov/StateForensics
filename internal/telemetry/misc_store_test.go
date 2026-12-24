package telemetry_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// The metrics token is read from SF_METRICS_TOKEN_FILE (trimmed) before SF_METRICS_TOKEN; an
// unreadable file is an error, not an open endpoint.
func TestStoreMetricsTokenSources(t *testing.T) {
	t.Setenv("SF_METRICS_TOKEN_FILE", "")
	t.Setenv("SF_METRICS_TOKEN", "env-token")
	if tok, err := telemetry.MetricsToken(); err != nil || tok != "env-token" {
		t.Fatalf("env token: %q %v", tok, err)
	}
	f := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(f, []byte("  file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SF_METRICS_TOKEN_FILE", f)
	if tok, err := telemetry.MetricsToken(); err != nil || tok != "file-token" {
		t.Fatalf("file token: %q %v", tok, err)
	}
	t.Setenv("SF_METRICS_TOKEN_FILE", filepath.Join(t.TempDir(), "missing"))
	if _, err := telemetry.MetricsToken(); err == nil {
		t.Fatal("an unreadable token file must fail")
	}
}

// A nil *Metrics is a no-op sink, and values for unknown metrics or with the wrong number of
// labels are dropped instead of creating series.
func TestStoreMetricsNilAndUnknown(t *testing.T) {
	var nilM *telemetry.Metrics
	nilM.RuntimeCollectors()
	nilM.Set(telemetry.MModelCalls, 1)
	if nilM.Registry() == nil || nilM.Register(prometheus.NewCounter(prometheus.CounterOpts{Name: "x_total"})) != nil {
		t.Fatal("nil metrics registry/register")
	}
	if _, ok := nilM.StateGauge("x", 1); ok {
		t.Fatal("nil metrics state gauge")
	}
	m := telemetry.NewMetrics()
	m.RuntimeCollectors()
	m.Set("sf_unknown_metric", 1)
	m.Set(telemetry.MModelCalls, 1)
	m.Observe("sf_unknown_metric", 1)
	m.Observe(telemetry.MModelSeconds, 1, "local", "extra")
	if _, ok := m.StateGauge("sf_unknown_metric", 1); ok {
		t.Fatal("state gauge for an unknown metric")
	}
	mfs, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	sawGo := false
	for _, f := range mfs {
		if f.GetName() == telemetry.MModelSeconds && len(f.GetMetric()) > 0 {
			t.Fatalf("a value with the wrong labels created a series: %v", f)
		}
		if strings.HasPrefix(f.GetName(), "go_") {
			sawGo = true
		}
	}
	if !sawGo {
		t.Fatal("runtime collectors not registered")
	}
}

// Derived log handlers keep attaching request ids, and an explicit request_id attribute is
// not duplicated.
func TestStoreLogHandlerDerivedHandlers(t *testing.T) {
	var buf bytes.Buffer
	h := telemetry.NewLogHandler(slog.NewJSONHandler(&buf, nil))
	log := slog.New(h.WithAttrs([]slog.Attr{slog.String("component", "test")}).WithGroup("g"))
	ctx := telemetry.WithRequestID(context.Background(), "req_store_1")
	log.InfoContext(ctx, "hello", "request_id", "explicit")
	out := buf.String()
	if !strings.Contains(out, `"component":"test"`) || strings.Count(out, "request_id") != 1 || !strings.Contains(out, "explicit") {
		t.Fatalf("log line: %s", out)
	}
}

type storeFailingRT struct{}

func (storeFailingRT) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("dial failed")
}

// Wrapping an instrumented transport again is a no-op, and transport errors pass through.
func TestStoreTransportWrapAndErrors(t *testing.T) {
	rt := telemetry.Transport(storeFailingRT{})
	if telemetry.Transport(rt) != rt {
		t.Fatal("double wrapping must return the same transport")
	}
	req, _ := http.NewRequest(http.MethodGet, "http://lab.invalid/x", nil)
	if _, err := rt.RoundTrip(req); err == nil || !strings.Contains(err.Error(), "dial failed") {
		t.Fatalf("transport error: %v", err)
	}
	if _, err := telemetry.ServeMetrics(context.Background(), "256.0.0.1:0", "", prometheus.NewRegistry()); err == nil {
		t.Fatal("an invalid listen address must fail")
	}
}
