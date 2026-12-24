package api_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"sigs.k8s.io/yaml"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

func telemetryServer(t *testing.T, configure func(*api.Server)) (*service.Service, string, func(string, bool) string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir})
	svc.Jobs.Inline = true
	srv := api.New(svc)
	if configure != nil {
		configure(srv)
	}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	mint := func(subject string, admin bool) string {
		var scopes []string
		if admin {
			scopes = []string{"admin"}
		}
		tok, _, err := auth.IssueToken(context.Background(), st, subject, scopes, nil, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	return svc, hs.URL, mint
}

var hex32 = regexp.MustCompile(`^[0-9a-f]{32}$`)

// SF-FR-34 / §17.1: problem+json carries a correlation ref (the request's trace id) next to
// request_id; an incoming W3C traceparent (CLI, SDK, web) is continued, not replaced.
func TestProblemCarriesCorrelationRef(t *testing.T) {
	_, base, mint := telemetryServer(t, nil)
	c := client{t: t, base: base, token: mint("alice", false)}
	const tid = "4bf92f3577b34da6a3ce929d0e0e4736"
	code, body, hdr := c.do("GET", "/v1/jobs/job_unknown", nil, map[string]string{"traceparent": "00-" + tid + "-00f067aa0ba902b7-01"})
	if code != 404 || body["code"] != "NOT_FOUND" || body["request_id"] == "" {
		t.Fatalf("problem: %d %v", code, body)
	}
	if body["correlation_ref"] != tid || hdr.Get("X-Correlation-Ref") != tid {
		t.Fatalf("correlation_ref %v / header %q, want the caller's trace %s", body["correlation_ref"], hdr.Get("X-Correlation-Ref"), tid)
	}
	// Without a caller trace the server still assigns one.
	code, body, hdr = c.do("GET", "/v1/jobs/job_unknown", nil, nil)
	ref, _ := body["correlation_ref"].(string)
	if code != 404 || !hex32.MatchString(ref) || ref == tid || hdr.Get("X-Correlation-Ref") != ref {
		t.Fatalf("server-assigned correlation_ref %q (header %q)", ref, hdr.Get("X-Correlation-Ref"))
	}
	anon := client{t: t, base: base}
	if code, body, _ := anon.do("GET", "/v1/projects", nil, nil); code != 401 || !hex32.MatchString(body["correlation_ref"].(string)) {
		t.Fatalf("auth problem without correlation_ref: %d %v", code, body)
	}
}

// SF-FR-34: a job submitted through the API stores the request's traceparent and request id,
// so the worker continues the same trace (and GET /v1/jobs/{id} shows them).
func TestAPISubmittedJobKeepsTrace(t *testing.T) {
	svc, base, mint := telemetryServer(t, nil)
	alice := client{t: t, base: base, token: mint("alice", false)}
	_, prj, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "trace"}, nil)
	pid := prj["id"].(string)
	if err := os.WriteFile(svc.Cfg.ImportRoot+"/orders.csv", []byte("order_no,qty\n1,2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	actx := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user"})
	src, err := svc.CreateSource(actx, pid, domain.SourceSpec{SourceID: "orders", Adapter: "csv-v1", Location: "orders.csv", SchemaVersion: "v1",
		Scope: domain.SourceScope{EntityType: "order"}, Keys: map[string][]string{"order": {"order_no"}},
		Fields: map[string]domain.FieldDef{"order_no": {Type: "id"}, "qty": {Type: "integer"}}, Completeness: "declared-complete"})
	if err != nil {
		t.Fatal(err)
	}
	approveAsSecondMember(t, svc, actx, pid, src.ID)
	const tid = "0af7651916cd43dd8448eb211c80319c"
	hdr := map[string]string{"traceparent": "00-" + tid + "-b7ad6b7169203331-01", "X-Request-ID": "req_trace_1"}
	code, job, _ := alice.do("POST", "/v1/projects/"+pid+"/sources/"+src.ID+"/snapshot", map[string]any{"max_pages": 1}, hdr)
	if code != 202 {
		t.Fatalf("snapshot: %d %v", code, job)
	}
	if tp, _ := job["traceparent"].(string); !strings.HasPrefix(tp, "00-"+tid+"-") || job["request_id"] != "req_trace_1" {
		t.Fatalf("job traceparent %v request_id %v, want trace %s and req_trace_1", job["traceparent"], job["request_id"], tid)
	}
	code, got, _ := alice.do("GET", "/v1/jobs/"+job["id"].(string), nil, nil)
	if code != 200 || got["traceparent"] != job["traceparent"] {
		t.Fatalf("stored job: %d %v", code, got)
	}
}

// allowedFamilies: besides the catalogue, /metrics may only expose runtime collectors.
func runtimeFamily(name string) bool {
	return strings.HasPrefix(name, "go_") || strings.HasPrefix(name, "process_") || strings.HasPrefix(name, "promhttp_")
}

// SF-FR-38 / §11 cardinality guard on the live endpoint: every exported family is in the
// catalogue with exactly its labels, every label value satisfies its rule, and no request
// path, id or business key reaches a label.
func TestMetricsEndpointIsCataloguedAndSanitized(t *testing.T) {
	svc, base, mint := telemetryServer(t, nil)
	if err := svc.EnableStateMetrics(0); err != nil {
		t.Fatal(err)
	}
	alice := client{t: t, base: base, token: mint("alice", false)}
	_, prj, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "ORDER-4711 customer alice@example.com"}, nil)
	pid := prj["id"].(string)
	alice.do("GET", "/v1/projects/"+pid+"/findings/ORDER-4711", nil, nil)
	alice.do("GET", "/v1/not/a/route/ORDER-4711", nil, nil)
	resp, err := http.Get(base + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("/metrics: %d", resp.StatusCode)
	}
	text := string(raw)
	for _, leak := range []string{"ORDER-4711", "alice@example.com", pid + "/findings", "customer"} {
		if strings.Contains(text, leak) {
			t.Fatalf("/metrics leaks %q", leak)
		}
	}
	p := expfmt.NewTextParser(model.LegacyValidation)
	fams, err := p.TextToMetricFamilies(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{telemetry.MHTTPRequests, telemetry.MHTTPSeconds, telemetry.MQueueDepth, telemetry.MStateUp} {
		if _, ok := fams[want]; !ok {
			t.Errorf("/metrics lacks %s", want)
		}
	}
	for name, mf := range fams {
		spec, ok := telemetry.Spec(name)
		if !ok {
			if !runtimeFamily(name) {
				t.Errorf("uncatalogued metric family %s", name)
			}
			continue
		}
		rules := map[string]telemetry.LabelRule{}
		for _, r := range spec.Labels {
			rules[r.Name] = r
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "le" && spec.Type == telemetry.Histogram {
					continue
				}
				r, ok := rules[l.GetName()]
				if !ok {
					t.Errorf("%s has uncatalogued label %s", name, l.GetName())
					continue
				}
				v := l.GetValue()
				if v != "other" && v != "invalid" && (r.Pattern != nil && !r.Pattern.MatchString(v) || r.Pattern == nil && !slices.Contains(r.Values, v)) {
					t.Errorf("%s{%s=%q} escaped its rule", name, l.GetName(), v)
				}
			}
		}
	}
	if !strings.Contains(text, `route="/v1/projects/{project}/findings/{finding}"`) ||
		!strings.Contains(text, `route="unmatched"`) && !strings.Contains(text, `route="/v1/*"`) {
		t.Fatalf("routes must be patterns: %s", text)
	}
}

// SF-FR-38: /metrics can require a bearer token (SF_METRICS_TOKEN / _FILE).
func TestMetricsTokenProtectsEndpoint(t *testing.T) {
	_, base, _ := telemetryServer(t, func(s *api.Server) { s.MetricsToken = "m-token" })
	for _, tc := range []struct {
		auth string
		want int
	}{{"", 401}, {"Bearer nope", 401}, {"Bearer m-token", 200}} {
		req, _ := http.NewRequest(http.MethodGet, base+"/metrics", nil)
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("auth %q: %d, want %d", tc.auth, resp.StatusCode, tc.want)
		}
	}
}

// §13 load shed / resource limits: requests refused by a server-enforced limit are counted.
func TestResourceLimitRefusalsAreCounted(t *testing.T) {
	svc, base, mint := telemetryServer(t, func(s *api.Server) { s.MaxBody = 64 })
	alice := client{t: t, base: base, token: mint("alice", false)}
	code, body, _ := alice.do("POST", "/v1/projects", map[string]any{"name": strings.Repeat("x", 200)}, nil)
	if code != 413 || body["code"] != service.CodeResourceLimit {
		t.Fatalf("oversized body: %d %v", code, body)
	}
	mfs, _ := svc.Metrics.Registry().Gather()
	found := false
	for _, mf := range mfs {
		if mf.GetName() != telemetry.MLoadShed {
			continue
		}
		for _, m := range mf.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			found = found || labels["status"] == "413" && labels["route"] == "/v1/projects" && m.GetCounter().GetValue() == 1
		}
	}
	if !found {
		t.Fatal("413 refusal not counted in sf_load_shed_total")
	}
}

// The API contract version doctor reports is the one api/openapi.yaml declares.
func TestAPIContractVersionMatchesOpenAPI(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Info.Version != service.APIContractVersion {
		t.Fatalf("openapi %s, service.APIContractVersion %s", doc.Info.Version, service.APIContractVersion)
	}
	if _, ok := doc.Components.Schemas["Problem"].Properties["correlation_ref"]; !ok {
		t.Fatal("Problem schema must document correlation_ref")
	}
	if _, ok := doc.Components.Schemas["Job"].Properties["traceparent"]; !ok {
		t.Fatal("Job schema must document traceparent")
	}
}

// SF-FR-34 / §17.3: spans carry platform ids, enums and counts only. Across an API request,
// the job it submits and the engine call, no attribute or span name holds a record value, a
// source name or file, a request path, a bearer token or a caller-chosen free-text id.
func TestSpansCarryNoSecretsOrBusinessValues(t *testing.T) {
	exp := telemetrytest.Install(t)
	svc, base, mint := telemetryServer(t, nil)
	tok := mint("alice", false)
	alice := client{t: t, base: base, token: tok}
	_, prj, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "spans"}, nil)
	pid := prj["id"].(string)
	if err := os.WriteFile(svc.Cfg.ImportRoot+"/customer-orders.csv", []byte("order_no,qty,email\nORDER-4711,2,alice@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	actx := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user"})
	src, err := svc.CreateSource(actx, pid, domain.SourceSpec{SourceID: "customer-orders", Adapter: "csv-v1", Location: "customer-orders.csv", SchemaVersion: "v1",
		Scope: domain.SourceScope{EntityType: "order"}, Keys: map[string][]string{"order": {"order_no"}},
		Fields: map[string]domain.FieldDef{"order_no": {Type: "id"}, "qty": {Type: "integer"}, "email": {Type: "string"}}, Completeness: "declared-complete"})
	if err != nil {
		t.Fatal(err)
	}
	approveAsSecondMember(t, svc, actx, pid, src.ID)
	hdr := map[string]string{"X-Request-ID": "alice@example.com"}
	if code, job, h := alice.do("POST", "/v1/projects/"+pid+"/sources/"+src.ID+"/snapshot", map[string]any{"max_pages": 1}, hdr); code != 202 {
		t.Fatalf("snapshot: %d %v", code, job)
	} else if rid := h.Get("X-Request-ID"); rid == "" || strings.Contains(rid, "@") || job["request_id"] != rid {
		t.Fatalf("free-text request id kept: header %q, job %v", rid, job["request_id"])
	}
	alice.do("GET", "/v1/projects/"+pid+"/findings/ORDER-4711", nil, nil)

	spans := exp.GetSpans()
	if len(spans) < 3 {
		t.Fatalf("expected request, job and engine spans, got %d", len(spans))
	}
	allowedKey := regexp.MustCompile(`^(sf\.[a-z_.]+|http\.(route|request\.method|response\.status_code)|server\.address)$`)
	forbidden := []string{"ORDER-4711", "alice@example.com", "customer-orders", tok, "Bearer", "/v1/projects/" + pid}
	var kinds []string
	for _, s := range spans {
		kinds = append(kinds, s.Name)
		for _, f := range forbidden {
			if strings.Contains(s.Name, f) {
				t.Errorf("span name %q contains %q", s.Name, f)
			}
		}
		for _, a := range s.Attributes {
			if !allowedKey.MatchString(string(a.Key)) {
				t.Errorf("span %q: attribute %s outside the allowlist", s.Name, a.Key)
			}
			v := a.Value.String()
			for _, f := range forbidden {
				if strings.Contains(v, f) {
					t.Errorf("span %q: %s=%q contains %q", s.Name, a.Key, v, f)
				}
			}
		}
		for _, e := range s.Events {
			for _, a := range e.Attributes {
				for _, f := range forbidden {
					if strings.Contains(a.Value.String(), f) {
						t.Errorf("span %q event %s: %s contains %q", s.Name, e.Name, a.Key, f)
					}
				}
			}
		}
	}
	joined := strings.Join(kinds, ",")
	if !strings.Contains(joined, "job ingest") || !strings.Contains(joined, "POST /v1/projects/{project}/sources/{source}/snapshot") {
		t.Fatalf("missing request or job span: %s", joined)
	}
}

// approveAsSecondMember approves a source as a second project admin: source approval is
// four-eyes, so the registrant cannot approve their own source.
func approveAsSecondMember(t *testing.T, svc *service.Service, author context.Context, project, id string) {
	t.Helper()
	if err := svc.AddMember(author, project, "src-approver", domain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	approver := auth.With(context.Background(), &auth.Principal{Subject: "src-approver", Kind: "user"})
	if _, err := svc.ApproveSource(approver, project, id); err != nil {
		t.Fatal(err)
	}
}
