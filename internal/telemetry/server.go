package telemetry

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// MetricsToken returns the bearer token that protects /metrics: the content of the file
// named by SF_METRICS_TOKEN_FILE (preferred: secrets come from files, not environment
// dumps) or SF_METRICS_TOKEN. Empty means /metrics is open to whoever reaches the listener,
// which binds to loopback unless SF_METRICS_LISTEN says otherwise.
func MetricsToken() (string, error) {
	if f := os.Getenv("SF_METRICS_TOKEN_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	return os.Getenv("SF_METRICS_TOKEN"), nil
}

// MetricsHandler serves the gatherers in the Prometheus text format, requiring
// "Authorization: Bearer <token>" when token is not empty.
func MetricsHandler(token string, g prometheus.Gatherer) http.Handler {
	h := promhttp.HandlerFor(g, promhttp.HandlerOpts{})
	if token == "" {
		return h
	}
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
			http.Error(w, "metrics token required", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// RuntimeCollectors registers the Go runtime and process collectors on m's registry.
func (m *Metrics) RuntimeCollectors() {
	if m == nil {
		return
	}
	_ = m.reg.Register(collectors.NewGoCollector())
	_ = m.reg.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
}

// ServeMetrics serves /metrics (and /healthz) on addr until ctx ends. It is how the worker
// and connector expose their metrics (SF_METRICS_LISTEN); the API serves /metrics on its
// own listener. It returns the bound address (useful with port 0) or an error.
func ServeMetrics(ctx context.Context, addr, token string, g prometheus.Gatherer) (string, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", MetricsHandler(token, g))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("metrics listener stopped", "err", err)
		}
	}()
	return ln.Addr().String(), nil
}
