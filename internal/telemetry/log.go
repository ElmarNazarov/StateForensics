package telemetry

import (
	"context"
	"io"
	"log/slog"
	"strings"
)

type requestIDKey struct{}

// WithRequestID stores the API request id in ctx (jobs keep the id of the request that
// submitted them, so their logs and audit events correlate with it).
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID returns the request id stored in ctx ("" when none).
func RequestID(ctx context.Context) string {
	v, _ := ctx.Value(requestIDKey{}).(string)
	return v
}

// Redacted replaces the value of an attribute whose key names a secret or a raw payload.
const Redacted = "[REDACTED]"

// sensitiveKeys are attribute-name fragments whose values are never logged: credentials and
// raw business payloads (§11, §17.3: no secrets or raw sensitive payloads in logs).
var sensitiveKeys = []string{"token", "secret", "password", "passwd", "authorization", "cookie", "api_key", "apikey", "credential",
	"dsn", "private_key", "signing_key", "payload", "body", "raw", "record", "row", "fields", "before", "after"}

// SensitiveKey reports whether an attribute key must be redacted.
func SensitiveKey(k string) bool {
	k = strings.ToLower(k)
	for _, s := range sensitiveKeys {
		if k == s || strings.HasPrefix(k, s+"_") || strings.HasSuffix(k, "_"+s) || strings.Contains(k, "_"+s+"_") {
			return true
		}
	}
	return false
}

// RedactAttr is a slog ReplaceAttr function that drops the value of sensitive attributes.
// The ids that correlate logs (request_id, trace_id, span_id) are kept.
func RedactAttr(_ []string, a slog.Attr) slog.Attr {
	switch a.Key {
	case "request_id", "trace_id", "span_id", "token_id":
		return a
	}
	if SensitiveKey(a.Key) {
		return slog.String(a.Key, Redacted)
	}
	return a
}

// LogHandler adds trace_id, span_id and request_id from the record's context to every
// record, so log lines join the trace and the problem+json correlation_ref of a request.
type LogHandler struct{ next slog.Handler }

// NewLogHandler wraps h.
func NewLogHandler(h slog.Handler) *LogHandler { return &LogHandler{next: h} }

func (h *LogHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h *LogHandler) Handle(ctx context.Context, r slog.Record) error {
	if ctx != nil {
		if id := TraceID(ctx); id != "" {
			r.AddAttrs(slog.String("trace_id", id))
			if sc := spanID(ctx); sc != "" {
				r.AddAttrs(slog.String("span_id", sc))
			}
		}
		if rid := RequestID(ctx); rid != "" && !hasAttr(r, "request_id") {
			r.AddAttrs(slog.String("request_id", rid))
		}
	}
	return h.next.Handle(ctx, r)
}

func (h *LogHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &LogHandler{next: h.next.WithAttrs(as)}
}
func (h *LogHandler) WithGroup(n string) slog.Handler { return &LogHandler{next: h.next.WithGroup(n)} }

func hasAttr(r slog.Record, key string) bool {
	found := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			found = true
			return false
		}
		return true
	})
	return found
}

// NewJSONLogger is the structured logger of the server binaries: JSON lines, sensitive
// attributes redacted, trace and request ids attached from the context.
func NewJSONLogger(w io.Writer) *slog.Logger {
	return slog.New(NewLogHandler(slog.NewJSONHandler(w, &slog.HandlerOptions{ReplaceAttr: RedactAttr})))
}
