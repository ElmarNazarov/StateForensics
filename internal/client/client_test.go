package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

// SF-FR-34: the CLI/MCP client sends the caller's traceparent (remote and in-process
// backends) and surfaces the server's request_id and correlation_ref on errors.
func TestClientPropagatesTraceAndSurfacesCorrelation(t *testing.T) {
	telemetrytest.Install(t)
	var seen []string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("traceparent"))
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"type":"x","title":"Not Found","status":404,"code":"NOT_FOUND","detail":"not found","request_id":"req_1","correlation_ref":"4bf92f3577b34da6a3ce929d0e0e4736"}`))
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx, span := telemetry.Start(context.Background(), "cli status")
	defer span.End()
	for _, c := range []*Client{New(srv.URL, "t"), InProcess(h, "t")} {
		err := c.Get(ctx, "/v1/jobs/job_1", nil)
		var e *service.Error
		if !errors.As(err, &e) || e.Code != service.CodeNotFound || e.RequestID != "req_1" || e.CorrelationRef != "4bf92f3577b34da6a3ce929d0e0e4736" {
			t.Fatalf("error %#v", err)
		}
	}
	if len(seen) != 2 {
		t.Fatalf("requests %d", len(seen))
	}
	for _, tp := range seen {
		if !strings.HasPrefix(tp, "00-"+telemetry.TraceID(ctx)+"-") {
			t.Fatalf("server saw traceparent %q, want trace %s", tp, telemetry.TraceID(ctx))
		}
	}
}
