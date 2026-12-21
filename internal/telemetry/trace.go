// Package telemetry is the observability plumbing shared by every binary (§6, §11, §17.3):
// OpenTelemetry tracing with W3C trace-context propagation (CLI → API → job → worker →
// engine subprocess and lab calls), structured logs that carry the trace and request ids
// but never secrets or raw payloads, and a catalogue of sanitized Prometheus metrics whose
// labels can only hold project ids, source ids or bounded enums (never a business key).
package telemetry

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// InstrumentationName names the tracer of every StateForensics span.
const InstrumentationName = "github.com/stateforensics/stateforensics"

// TraceparentEnv is the environment variable that carries the W3C traceparent into
// subprocesses (the Rust engine, the AI helper).
const TraceparentEnv = "TRACEPARENT"

// Exporters accepted in SF_OTEL_EXPORTER.
const (
	ExporterNone = "none"
	ExporterOTLP = "otlp"
)

// Config selects the trace exporter. With ExporterNone (the default) spans are created, so
// every request and job still gets a trace id for correlation, but nothing leaves the process.
type Config struct {
	ServiceName string
	Version     string
	// Exporter is "none" (default) or "otlp" (OTLP over HTTP; endpoint, headers and TLS come
	// from the standard OTEL_EXPORTER_OTLP_* variables).
	Exporter string
	// SpanExporter overrides the exporter (tests use an in-memory exporter).
	SpanExporter sdktrace.SpanExporter
}

// ConfigFromEnv reads SF_OTEL_EXPORTER (none|otlp) and OTEL_SERVICE_NAME.
func ConfigFromEnv(service, version string) Config {
	c := Config{ServiceName: service, Version: version, Exporter: strings.ToLower(strings.TrimSpace(os.Getenv("SF_OTEL_EXPORTER")))}
	if v := os.Getenv("OTEL_SERVICE_NAME"); v != "" {
		c.ServiceName = v
	}
	if c.Exporter == "" {
		c.Exporter = ExporterNone
	}
	return c
}

var propagator = propagation.TraceContext{}

// Setup installs the global tracer provider and the W3C trace-context propagator. The
// returned function flushes and stops the provider. Sampling follows the standard
// OTEL_TRACES_SAMPLER / OTEL_TRACES_SAMPLER_ARG variables (default: parent-based, always on).
func Setup(ctx context.Context, c Config) (func(context.Context) error, error) {
	otel.SetTextMapPropagator(propagator)
	res, err := resource.Merge(resource.Environment(), resource.NewSchemaless(
		attribute.String("service.name", c.ServiceName), attribute.String("service.version", c.Version)))
	if err != nil {
		res = resource.NewSchemaless(attribute.String("service.name", c.ServiceName))
	}
	opts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res)}
	exp := c.SpanExporter
	switch {
	case exp != nil:
		opts = append(opts, sdktrace.WithSyncer(exp))
	case c.Exporter == ExporterOTLP:
		e, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, err
		}
		opts = append(opts, sdktrace.WithBatcher(e))
	case c.Exporter == "" || c.Exporter == ExporterNone:
	default:
		return nil, errors.New("SF_OTEL_EXPORTER must be none or otlp")
	}
	tp := sdktrace.NewTracerProvider(opts...)
	otel.SetTracerProvider(tp)
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return tp.Shutdown(ctx)
	}, nil
}

// Tracer returns the StateForensics tracer of the global provider.
func Tracer() trace.Tracer { return otel.Tracer(InstrumentationName) }

// Start starts a span on the StateForensics tracer.
func Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	return Tracer().Start(ctx, name, opts...)
}

// SpanAttributes is trace.WithAttributes, re-exported so callers need not import the API.
func SpanAttributes(kv ...attribute.KeyValue) trace.SpanStartOption {
	return trace.WithAttributes(kv...)
}

// TraceID is the hex trace id of the span in ctx ("" when there is none). It is the
// correlation reference shown next to request_id in problem+json and logs.
func TraceID(ctx context.Context) string {
	if sc := trace.SpanContextFromContext(ctx); sc.HasTraceID() {
		return sc.TraceID().String()
	}
	return ""
}

// Traceparent renders the W3C traceparent of the span in ctx ("" when there is none).
func Traceparent(ctx context.Context) string {
	c := propagation.MapCarrier{}
	propagator.Inject(ctx, c)
	return c.Get("traceparent")
}

// ContextWithTraceparent returns ctx with the remote span context of a W3C traceparent, so
// a span started from it continues that trace. An empty or malformed value leaves ctx as is.
func ContextWithTraceparent(ctx context.Context, tp string) context.Context {
	if tp == "" {
		return ctx
	}
	return propagator.Extract(ctx, propagation.MapCarrier{"traceparent": tp})
}

// ExtractHTTP continues the trace of an incoming request's traceparent header.
func ExtractHTTP(ctx context.Context, h http.Header) context.Context {
	return propagator.Extract(ctx, propagation.HeaderCarrier(h))
}

// InjectHTTP writes the traceparent of ctx into outgoing request headers.
func InjectHTTP(ctx context.Context, h http.Header) {
	propagator.Inject(ctx, propagation.HeaderCarrier(h))
}

// SubprocessEnv returns the TRACEPARENT=… entry for a subprocess environment (nil when ctx
// has no span), so the engine and the AI helper run inside the caller's trace.
func SubprocessEnv(ctx context.Context) []string {
	if tp := Traceparent(ctx); tp != "" {
		return []string{TraceparentEnv + "=" + tp}
	}
	return nil
}

// Transport wraps an HTTP round tripper: each request gets a client span and carries the
// traceparent header. Span names use the method and host only: never the path or query,
// which may contain identifiers.
func Transport(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}
	if _, ok := rt.(*transport); ok {
		return rt
	}
	return &transport{next: rt}
}

type transport struct{ next http.RoundTripper }

func (t *transport) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx, span := Start(r.Context(), "HTTP "+r.Method+" "+r.URL.Hostname(), trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("http.request.method", r.Method), attribute.String("server.address", r.URL.Hostname())))
	defer span.End()
	r = r.Clone(ctx)
	InjectHTTP(ctx, r.Header)
	resp, err := t.next.RoundTrip(r)
	if err != nil {
		span.RecordError(errors.New("request failed"))
		return resp, err
	}
	span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	return resp, nil
}

func spanID(ctx context.Context) string {
	if sc := trace.SpanContextFromContext(ctx); sc.HasSpanID() {
		return sc.SpanID().String()
	}
	return ""
}

// EnsureTrace returns ctx unchanged when it carries a valid span context. Otherwise (no
// tracer provider installed, as in embedded or library use) it attaches a fresh random,
// unsampled span context, so a request or job still has a correlation reference.
func EnsureTrace(ctx context.Context) context.Context {
	if trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}
	var tid trace.TraceID
	var sid trace.SpanID
	for !tid.IsValid() || !sid.IsValid() {
		_, _ = rand.Read(tid[:])
		_, _ = rand.Read(sid[:])
	}
	return trace.ContextWithSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid}))
}
