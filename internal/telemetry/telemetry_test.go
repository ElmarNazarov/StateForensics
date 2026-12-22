package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

var traceparentRe = regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-0[0-9a-f]$`)

// SF-FR-34: a traceparent round-trips: a span started from a stored traceparent continues
// the same trace with the stored span as parent.
func TestTraceparentRoundTripContinuesTrace(t *testing.T) {
	exp := telemetrytest.Install(t)
	ctx, parent := telemetry.Start(context.Background(), "parent")
	tp := telemetry.Traceparent(ctx)
	m := traceparentRe.FindStringSubmatch(tp)
	if m == nil {
		t.Fatalf("traceparent %q is not W3C", tp)
	}
	if m[1] != telemetry.TraceID(ctx) || m[2] != parent.SpanContext().SpanID().String() {
		t.Fatalf("traceparent %q does not name the span", tp)
	}
	parent.End()
	cctx, child := telemetry.Start(telemetry.ContextWithTraceparent(context.Background(), tp), "child")
	child.End()
	if telemetry.TraceID(cctx) != m[1] {
		t.Fatalf("child trace %s, want %s", telemetry.TraceID(cctx), m[1])
	}
	var found bool
	for _, s := range exp.GetSpans() {
		if s.Name == "child" {
			found = true
			if s.Parent.SpanID() != parent.SpanContext().SpanID() || !s.Parent.IsRemote() {
				t.Fatalf("child parent %v, want remote %v", s.Parent.SpanID(), parent.SpanContext().SpanID())
			}
		}
	}
	if !found {
		t.Fatal("child span not exported")
	}
	if got := telemetry.ContextWithTraceparent(context.Background(), "garbage"); telemetry.TraceID(got) != "" {
		t.Fatal("a malformed traceparent must not create a trace")
	}
}

// Without an SDK provider (or with tracing off) EnsureTrace still gives every request a
// correlation reference.
func TestEnsureTraceAlwaysYieldsCorrelationRef(t *testing.T) {
	ctx := telemetry.EnsureTrace(context.Background())
	if id := telemetry.TraceID(ctx); len(id) != 32 || id == strings.Repeat("0", 32) {
		t.Fatalf("trace id %q", id)
	}
	exp := telemetrytest.Install(t)
	_ = exp
	sctx, span := telemetry.Start(context.Background(), "x")
	defer span.End()
	if telemetry.EnsureTrace(sctx) != sctx {
		t.Fatal("EnsureTrace must keep an existing span context")
	}
}

// SF-FR-34: outgoing HTTP calls (CLI → API, worker → lab) carry the caller's traceparent.
func TestTransportInjectsTraceparent(t *testing.T) {
	telemetrytest.Install(t)
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("traceparent") }))
	defer srv.Close()
	ctx, span := telemetry.Start(context.Background(), "caller")
	defer span.End()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/lab/profile?secret=x", nil)
	resp, err := (&http.Client{Transport: telemetry.Transport(nil)}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	m := traceparentRe.FindStringSubmatch(got)
	if m == nil || m[1] != telemetry.TraceID(ctx) {
		t.Fatalf("server saw traceparent %q, want trace %s", got, telemetry.TraceID(ctx))
	}
}

// SF-FR-34: subprocesses (engine, AI helper) receive TRACEPARENT; nothing without a span.
func TestSubprocessEnv(t *testing.T) {
	if env := telemetry.SubprocessEnv(context.Background()); env != nil {
		t.Fatalf("no span → no env, got %v", env)
	}
	telemetrytest.Install(t)
	ctx, span := telemetry.Start(context.Background(), "x")
	defer span.End()
	env := telemetry.SubprocessEnv(ctx)
	if len(env) != 1 || !strings.HasPrefix(env[0], "TRACEPARENT=00-"+telemetry.TraceID(ctx)) {
		t.Fatalf("env %v", env)
	}
}

// §17.3: structured logs carry trace_id, span_id and request_id and never secrets or raw
// payloads.
func TestLogsCarryCorrelationIdsAndRedactSecrets(t *testing.T) {
	telemetrytest.Install(t)
	var buf bytes.Buffer
	log := telemetry.NewJSONLogger(&buf)
	ctx, span := telemetry.Start(telemetry.WithRequestID(context.Background(), "req_1"), "x")
	defer span.End()
	log.InfoContext(ctx, "ingest", "source", "src_1", "token", "sf_live_secret", "api_key", "k-123", "payload", `{"iban":"DE00"}`,
		"raw_row", "a,b,c", "password", "p", "secret_ref_value", "v", "count", 3)
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["trace_id"] != telemetry.TraceID(ctx) || rec["span_id"] == nil || rec["request_id"] != "req_1" {
		t.Fatalf("missing correlation ids: %v", rec)
	}
	for _, k := range []string{"token", "api_key", "payload", "raw_row", "password", "secret_ref_value"} {
		if rec[k] != telemetry.Redacted {
			t.Errorf("%s not redacted: %v", k, rec[k])
		}
	}
	if rec["source"] != "src_1" || rec["count"] != float64(3) {
		t.Fatalf("operational attributes must stay: %v", rec)
	}
	for _, leak := range []string{"sf_live_secret", "k-123", "DE00", "a,b,c"} {
		if strings.Contains(buf.String(), leak) {
			t.Fatalf("log leaked %q: %s", leak, buf.String())
		}
	}
}

// allowedLabels are the only label names a StateForensics metric may use: platform ids
// (project, source) and bounded enums. Router patterns, configured lab profiles and the build
// version are bounded by their patterns.
var allowedLabels = map[string]bool{"project": true, "source": true, "route": true, "method": true, "class": true, "status": true, "outcome": true,
	"completeness": true, "state": true, "category": true, "kind": true, "code": true, "profile": true, "environment": true, "verdict": true,
	"provider": true, "direction": true, "object": true, "operation": true, "version": true, "component": true,
	"reason": true, "quota": true, "pool": true}

var patternLabels = map[string]bool{"project": true, "source": true, "route": true, "profile": true, "version": true}

// SF-FR-38/SF-NFR-22 cardinality guard: every catalogued label is a platform id or a
// bounded enum; nothing could carry a business key.
func TestCatalogLabelsCannotCarryBusinessKeys(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range telemetry.Catalog {
		if seen[s.Name] {
			t.Errorf("%s declared twice", s.Name)
		}
		seen[s.Name] = true
		if !strings.HasPrefix(s.Name, "sf_") || s.Help == "" {
			t.Errorf("%s: needs the sf_ prefix and help", s.Name)
		}
		if (s.Type == telemetry.Counter) != strings.HasSuffix(s.Name, "_total") {
			t.Errorf("%s: counters and only counters end in _total", s.Name)
		}
		for _, l := range s.Labels {
			if !allowedLabels[l.Name] {
				t.Errorf("%s: label %q is not an allowed (id or enum) label", s.Name, l.Name)
			}
			if !l.Bounded() {
				t.Errorf("%s: label %q is unbounded", s.Name, l.Name)
			}
			if l.Pattern != nil && !patternLabels[l.Name] {
				t.Errorf("%s: label %q must be an enum, not a pattern", s.Name, l.Name)
			}
			if l.Name == "project" && l.Pattern != telemetry.ProjectLabel.Pattern || l.Name == "source" && l.Pattern != telemetry.SourceLabel.Pattern {
				t.Errorf("%s: %s label must use the platform id rule", s.Name, l.Name)
			}
		}
	}
}

// Property: whatever a caller passes as label values (business keys, e-mails, raw paths,
// random bytes), the exported label values stay inside each rule's bounded set.
func TestLabelValuesAreSanitizedWhateverCallersPass(t *testing.T) {
	m := telemetry.NewMetrics()
	rng := rand.New(rand.NewSource(7))
	canaries := []string{"ORDER-4711", "alice@example.com", "DE89370400440532013000", "/v1/projects/prj_01jabcdefghjkmnpqrstvwxyz0/findings/f-1", "10482", "erp", ""}
	random := func() string {
		if rng.Intn(3) == 0 {
			return canaries[rng.Intn(len(canaries))]
		}
		b := make([]byte, rng.Intn(40))
		for i := range b {
			b[i] = byte(32 + rng.Intn(95))
		}
		return string(b)
	}
	for i := 0; i < 300; i++ {
		for _, s := range telemetry.Catalog {
			lv := make([]string, len(s.Labels))
			for j := range lv {
				lv[j] = random()
			}
			switch s.Type {
			case telemetry.Counter:
				m.Inc(s.Name, lv...)
			case telemetry.Gauge:
				m.Set(s.Name, 1, lv...)
				if s.State {
					if g, ok := m.StateGauge(s.Name, 1, lv...); !ok || g == nil {
						t.Fatalf("state gauge %s not built", s.Name)
					}
				}
			case telemetry.Histogram:
				m.Observe(s.Name, 1, lv...)
			}
		}
	}
	mfs, err := m.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		spec, ok := telemetry.Spec(mf.GetName())
		if !ok {
			t.Fatalf("uncatalogued metric %s", mf.GetName())
		}
		rules := map[string]telemetry.LabelRule{}
		for _, r := range spec.Labels {
			rules[r.Name] = r
		}
		for _, sm := range mf.GetMetric() {
			for _, l := range sm.GetLabel() {
				rule, ok := rules[l.GetName()]
				if !ok {
					t.Fatalf("%s: unexpected label %s", mf.GetName(), l.GetName())
				}
				v := l.GetValue()
				if v == "other" || v == "invalid" {
					continue
				}
				if rule.Pattern != nil && !rule.Pattern.MatchString(v) || rule.Pattern == nil && !slices.Contains(rule.Values, v) {
					t.Fatalf("%s{%s=%q} escaped its rule", mf.GetName(), l.GetName(), v)
				}
				for _, c := range canaries {
					if c != "" && strings.Contains(v, c) {
						t.Fatalf("%s{%s=%q} carries a canary", mf.GetName(), l.GetName(), v)
					}
				}
			}
		}
	}
	// Valid ids and enum values pass unchanged.
	m.Inc(telemetry.MIngestRecords, "prj_01jabcdefghjkmnpqrstvwxyz0", "src_01jabcdefghjkmnpqrstvwxyz0", "accepted")
	if v := telemetrytest.Value(t, m.Registry(), telemetry.MIngestRecords, map[string]string{"project": "prj_01jabcdefghjkmnpqrstvwxyz0",
		"source": "src_01jabcdefghjkmnpqrstvwxyz0", "outcome": "accepted"}); v != 1 {
		t.Fatalf("valid labels changed: %v", v)
	}
	// Wrong arity is ignored, never a panic.
	m.Inc(telemetry.MIngestRecords, "only-one")
	m.Inc("sf_not_catalogued_total")
}

// SF-FR-38: the worker/connector metrics listener serves /metrics and /healthz, and
// requires the bearer token when one is configured.
func TestServeMetricsWithToken(t *testing.T) {
	m := telemetry.NewMetrics()
	m.Inc(telemetry.MConnectorPolls, "submitted")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, err := telemetry.ServeMetrics(ctx, "127.0.0.1:0", "s3cret", m.Registry())
	if err != nil {
		t.Fatal(err)
	}
	get := func(path, tok string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := get("/metrics", ""); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := get("/metrics", "wrong"); code != 401 {
		t.Fatalf("wrong token: %d", code)
	}
	code, body := get("/metrics", "s3cret")
	if code != 200 || !strings.Contains(body, `sf_connector_polls_total{outcome="submitted"} 1`) {
		t.Fatalf("metrics: %d %s", code, body)
	}
	if code, _ := get("/healthz", ""); code != 200 {
		t.Fatalf("healthz: %d", code)
	}
	open := telemetry.MetricsHandler("", prometheus.NewRegistry())
	rec := httptest.NewRecorder()
	open.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != 200 {
		t.Fatalf("open handler: %d", rec.Code)
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("SF_OTEL_EXPORTER", "")
	if c := telemetry.ConfigFromEnv("stateforensics-api", "1"); c.Exporter != telemetry.ExporterNone || c.ServiceName != "stateforensics-api" {
		t.Fatalf("default config %+v", c)
	}
	t.Setenv("SF_OTEL_EXPORTER", "bogus")
	if _, err := telemetry.Setup(context.Background(), telemetry.ConfigFromEnv("x", "1")); err == nil {
		t.Fatal("unknown exporter must be refused")
	}
	_ = slog.Default()
}
