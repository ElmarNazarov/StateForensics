// Package api exposes the versioned REST API (/v1) with problem+json errors, bearer/OIDC
// authentication, per-object authorization (through the service layer), idempotency keys
// for job creation, SSE job events and Prometheus metrics (§9, §17.1).
package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	dto "github.com/prometheus/client_model/go"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

type Server struct {
	Svc    *service.Service
	OIDC   *auth.OIDCVerifier
	Log    *slog.Logger
	WebDir string
	// MaxBody caps JSON request bodies (server-enforced hard limit).
	MaxBody int64
	// SecureCookies marks the browser session cookie Secure (and __Host- prefixed): set when
	// the API serves TLS itself or behind a TLS-terminating proxy.
	SecureCookies bool
	// MetricsToken, when set, is required as a bearer token on /metrics (SF_METRICS_TOKEN).
	MetricsToken string

	reg *prometheus.Registry
}

func New(svc *service.Service) *Server {
	s := &Server{Svc: svc, Log: slog.Default(), MaxBody: 32 << 20, reg: prometheus.NewRegistry()}
	s.reg.MustRegister(collectors.NewGoCollector(), newAlertCollector(svc))
	return s
}

// Registry exposes the metrics registry so workers can add their own collectors. /metrics
// serves it together with the service's catalogued metrics (svc.Metrics).
func (s *Server) Registry() *prometheus.Registry { return s.reg }

type problem struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Code      string `json:"code"`
	Detail    string `json:"detail"`
	RequestID string `json:"request_id"`
	// CorrelationRef is the trace id of the request (W3C trace context): the same id is on
	// the server's logs and spans and on the jobs the request submitted (SF-FR-34, §17.1).
	CorrelationRef string            `json:"correlation_ref"`
	Fields         map[string]string `json:"fields,omitempty"`
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	e := service.AsError(err)
	st := e.Status
	if st == 0 {
		st = 500
	}
	if st == 499 {
		st = 409
	}
	detail := e.Message
	if st >= 500 {
		s.Log.ErrorContext(r.Context(), "request failed", "request_id", service.RequestID(r.Context()), "code", e.Code, "err", e.Message)
		detail = "internal error; see server logs with the request id"
	}
	if e.Code == service.CodeResourceLimit {
		s.Svc.Metrics.Inc(telemetry.MLoadShed, routePattern(r), strconv.Itoa(st))
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(st)
	_ = json.NewEncoder(w).Encode(problem{Type: "https://stateforensics.dev/problems/" + strings.ToLower(e.Code), Title: http.StatusText(st), Status: st, Code: e.Code,
		Detail: detail, RequestID: service.RequestID(r.Context()), CorrelationRef: telemetry.TraceID(r.Context()), Fields: e.Fields})
}

// requestIDPattern bounds caller-supplied X-Request-ID values.
var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// routePattern is the router pattern of the request, never its raw path (which holds ids).
func routePattern(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil && rc.RoutePattern() != "" {
		return rc.RoutePattern()
	}
	return "unmatched"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) decode(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, s.MaxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return &service.Error{Code: service.CodeResourceLimit, Status: 413, Message: "request body too large"}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		return service.Invalid("invalid JSON body: %v", err)
	}
	return nil
}

func newReqID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "req_" + hex.EncodeToString(b)
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(c int) { w.status = c; w.ResponseWriter.WriteHeader(c) }
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A caller-supplied request id is kept only when it is a short opaque token: it is
		// echoed into logs, spans and job records, so free text (an e-mail, a key) is replaced.
		rid := r.Header.Get("X-Request-ID")
		if !requestIDPattern.MatchString(rid) {
			rid = newReqID()
		}
		w.Header().Set("X-Request-ID", rid)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		// Continue the caller's W3C trace (CLI, SDK, web) or start one; the trace id is the
		// correlation ref of problem+json, logs and the jobs this request submits.
		ctx, span := telemetry.Start(telemetry.ExtractHTTP(r.Context(), r.Header), "HTTP "+r.Method, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		ctx = telemetry.EnsureTrace(service.WithRequestID(ctx, rid))
		w.Header().Set("X-Correlation-Ref", telemetry.TraceID(ctx))
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r.WithContext(ctx))
		route := routePattern(r.WithContext(ctx))
		span.SetName(r.Method + " " + route)
		span.SetAttributes(attribute.String("http.route", route), attribute.String("http.request.method", r.Method), attribute.Int("http.response.status_code", sw.status),
			attribute.String("sf.request_id", rid))
		if sw.status >= 500 {
			span.SetStatus(codes.Error, http.StatusText(sw.status))
		}
		s.Svc.Metrics.Inc(telemetry.MHTTPRequests, route, r.Method, strconv.Itoa(sw.status/100)+"xx")
		s.Svc.Metrics.Observe(telemetry.MHTTPSeconds, time.Since(start).Seconds(), route)
		s.Log.InfoContext(ctx, "http", "request_id", rid, "method", r.Method, "route", route, "status", sw.status, "ms", time.Since(start).Milliseconds())
	})
}

func (s *Server) authn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.principal(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.With(r.Context(), p)))
	})
}

func (s *Server) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(s.middleware)
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Svc.Store.Ping(r.Context()); err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ready"})
	})
	r.Handle("/metrics", s.metricsHandler())
	// Signed webhook receiver: authenticated by HMAC signature, not bearer token.
	r.Post("/v1/webhooks/{project}/{source}", s.webhook)
	r.Group(func(r chi.Router) {
		r.Use(s.authn)
		r.Route("/v1", s.routes)
	})
	if s.WebDir != "" {
		r.NotFound(s.web)
	}
	return r
}

// metricsHandler serves /metrics on the API listener. With SF_METRICS_TOKEN set, that token
// is required and the whole catalogue is served. Without it, a caller presenting a global
// administrator credential gets the whole catalogue; anyone else gets only the series
// without a project label (process, HTTP, queue and engine metrics): project ids are tenant
// identifiers and are not enumerable by whoever reaches the listener.
func (s *Server) metricsHandler() http.Handler {
	full := prometheus.Gatherers{s.reg, s.Svc.Metrics.Registry()}
	if s.MetricsToken != "" {
		return telemetry.MetricsHandler(s.MetricsToken, full)
	}
	fullH := telemetry.MetricsHandler("", full)
	anonH := telemetry.MetricsHandler("", withoutLabel{g: full, label: telemetry.ProjectLabel.Name})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			p, err := s.principal(r)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if p.Admin {
				fullH.ServeHTTP(w, r)
				return
			}
		}
		anonH.ServeHTTP(w, r)
	})
}

// withoutLabel gathers g and drops every series that carries label (and families left empty).
type withoutLabel struct {
	g     prometheus.Gatherer
	label string
}

func (x withoutLabel) Gather() ([]*dto.MetricFamily, error) {
	mfs, err := x.g.Gather()
	out := mfs[:0]
	for _, mf := range mfs {
		ms := mf.Metric[:0]
		for _, m := range mf.Metric {
			if !slices.ContainsFunc(m.GetLabel(), func(l *dto.LabelPair) bool { return l.GetName() == x.label }) {
				ms = append(ms, m)
			}
		}
		mf.Metric = ms
		if len(ms) > 0 {
			out = append(out, mf)
		}
	}
	return out, err
}

// web serves the statically exported UI with SPA fallback (no credentials in the bundle).
func (s *Server) web(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		s.fail(w, r, service.NotFound())
		return
	}
	clean := filepath.Clean("/" + r.URL.Path)
	p := filepath.Join(s.WebDir, filepath.FromSlash(clean))
	if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
		http.ServeFile(w, r, p)
		return
	}
	if fi, err := os.Stat(p + ".html"); err == nil && !fi.IsDir() {
		http.ServeFile(w, r, p+".html")
		return
	}
	http.ServeFile(w, r, filepath.Join(s.WebDir, "index.html"))
}

func pp(r *http.Request, k string) string { return chi.URLParam(r, k) }

func (s *Server) routes(r chi.Router) {
	// Unknown /v1 routes and methods answer with problem+json like every other API error.
	r.NotFound(func(w http.ResponseWriter, r *http.Request) { s.fail(w, r, service.NotFound()) })
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, &service.Error{Code: service.CodeUnsupported, Status: http.StatusMethodNotAllowed, Message: "method not allowed on this resource"})
	})
	r.Get("/capabilities", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.Svc.Capabilities(r.Context())) })
	r.Get("/whoami", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, auth.From(r.Context())) })
	r.Post("/tokens", s.issueToken)
	r.Get("/tokens", s.listTokens)
	r.Post("/tokens/{token}/revoke", s.revokeToken)
	r.Post("/sessions", s.createSession)
	r.Get("/sessions/current", s.currentSession)
	r.Delete("/sessions/current", s.endSession)
	r.Get("/jobs/{job}", s.getJob)
	r.Post("/jobs/{job}/cancel", s.cancelJob)
	r.Get("/jobs/{job}/events", s.jobEvents)
	r.Post("/bundles/replay", s.replay)
	r.Get("/plugins", s.listPlugins)
	r.Post("/plugins", s.registerPlugin)
	r.Post("/plugins/{plugin}/approve", s.approvePlugin)
	r.Post("/plugins/{plugin}/conformance", s.pluginConformance)
	r.Get("/plugins/{plugin}/conformance", s.listPluginConformance)
	r.Post("/plugins/{plugin}/revoke", s.revokePlugin)
	r.Get("/ops/connector-health", s.connectorHealth)
	r.Get("/ops/worker-pools", s.workerPools)
	r.Post("/ops/purge", s.purge)
	r.Get("/ops/backup", s.backup)
	r.Post("/ops/restore", s.restore)
	r.Get("/ops/doctor", s.doctor)
	r.Get("/ops/audit/verify", s.auditVerify)
	r.Post("/ops/audit/anchor", s.auditAnchor)

	r.Post("/projects", s.createProject)
	r.Get("/projects", s.listProjects)
	r.Route("/projects/{project}", func(r chi.Router) {
		r.Get("/", s.getProject)
		r.Delete("/", s.deleteProject)
		r.Put("/ai", s.setAI)
		r.Get("/limits", s.getLimits)
		r.Put("/limits", s.setLimits)
		r.Get("/policy", s.getPolicy)
		r.Put("/policy", s.setPolicy)
		r.Get("/policy/versions/{version}", s.getPolicyVersion)
		r.Post("/break-glass", s.breakGlass)
		r.Get("/members", s.listMembers)
		r.Post("/members", s.addMember)
		r.Delete("/members/{subject}", s.removeMember)
		r.Get("/audit", s.audit)
		r.Get("/jobs", s.listJobs)

		r.Post("/sources", s.createSource)
		r.Get("/sources", s.listSources)
		r.Get("/sources/{source}", s.getSource)
		r.Post("/sources/{source}/validate", s.validateSource)
		r.Post("/sources/{source}/approve", s.approveSource)
		r.Post("/sources/{source}/revoke", s.revokeSource)
		r.Post("/sources/{source}/snapshot", s.snapshot)
		r.Post("/sources/{source}/stream/{action}", s.stream)
		r.Get("/sources/{source}/checkpoints", s.checkpoints)
		r.Post("/sources/{source}/checkpoints/reset", s.resetCheckpoint)
		r.Get("/sources/{source}/gaps", s.gaps)
		r.Get("/sources/{source}/quarantine", s.quarantine)
		r.Get("/sources/{source}/quarantine/{record}/raw", s.quarantineRaw)
		r.Post("/sources/{source}/quarantine/reprocess", s.reprocessQuarantine)
		r.Get("/sources/{source}/profile", s.sourceProfile)
		r.Get("/sources/{source}/schema-versions", s.schemaVersions)
		r.Get("/sources/{source}/revisions", s.listRevisions)
		r.Post("/sources/{source}/revisions", s.proposeRevision)
		r.Post("/sources/{source}/revisions/{revision}/approve", s.approveRevision)
		r.Get("/sources/{source}/batches", s.batches)
		r.Get("/gaps", s.gaps)
		r.Post("/gaps/{gap}/resolve", s.resolveGap)
		r.Post("/gaps/{gap}/attest", s.attestGap)
		r.Post("/gaps/{gap}/attest/approve", s.approveGapAttestation)

		r.Post("/rulesets", s.createRuleSet)
		r.Get("/rulesets", s.listRuleSets)
		r.Get("/rulesets/{ruleset}", s.getRuleSet)
		r.Post("/rulesets/{ruleset}/approve", s.approveRuleSet)
		r.Get("/crosswalk", s.getCrosswalk)
		r.Post("/crosswalk", s.addCrosswalk)
		r.Get("/match-candidates", s.listCandidates)
		r.Post("/match-candidates/{candidate}/review", s.reviewCandidate)

		r.Post("/reconciliations", s.startReconciliation)
		r.Get("/reconciliations", s.listReconciliations)
		r.Get("/reconciliations/{rec}", s.getReconciliation)
		r.Get("/reconciliations/{rec}/findings", s.recFindings)
		r.Get("/reconciliations/{rec}/coverage", s.coverage)
		r.Get("/reconciliations/{rec}/events", s.recEvents)
		r.Post("/reconciliations/{rec}/cancel", s.cancelRec)

		r.Get("/findings", s.listFindings)
		r.Get("/findings/{finding}", s.getFinding)
		r.Get("/findings/{finding}/timeline", s.findingPart("timeline"))
		r.Get("/findings/{finding}/graph", s.findingPart("graph"))
		r.Get("/findings/{finding}/hypotheses", s.findingPart("hypotheses"))
		r.Post("/findings/{finding}/investigate", s.investigate)
		r.Post("/findings/{finding}/review", s.reviewFinding)
		r.Post("/findings/{finding}/recovery-plans", s.createPlan)
		r.Post("/findings/{finding}/experiments", s.startExperiment)
		r.Get("/findings/{finding}/experiments", s.listExperiments)
		r.Post("/findings/{finding}/experiments/approvals", s.approveExperiment)
		r.Post("/findings/{finding}/export", s.exportFinding)
		r.Post("/findings/{finding}/approvals", s.approveFinding)

		r.Get("/recovery-plans", s.listPlans)
		r.Get("/recovery-plans/{plan}", s.getPlan)
		r.Post("/recovery-plans/{plan}/approvals", s.approvePlan)
		r.Post("/recovery-plans/{plan}/lab-rehearse", s.rehearse)
		r.Get("/recovery-plans/{plan}/trials", s.trials)
		r.Get("/recovery-plans/{plan}/effects", s.effects)
		r.Get("/recovery-plans/{plan}/manifest", s.planManifest)
		r.Post("/recovery-plans/{plan}/export", s.exportPlan)
		r.Post("/recovery-plans/{plan}/verify-current-state", s.verifyCurrent)

		r.Get("/bundles/{bundle}", s.getBundle)
		r.Get("/bundles/{bundle}/download", s.downloadBundle)
		r.Post("/bundles/{bundle}/replay", s.replayStored)
		r.Post("/bundles/detokenize", s.detokenize)

		r.Post("/schedules", s.createSchedule)
		r.Get("/schedules", s.listSchedules)
		r.Post("/schedules/{schedule}/approve", s.approveSchedule)
		r.Post("/schedules/{schedule}/revoke", s.revokeSchedule)
		r.Get("/alerts", s.listAlerts)
		r.Get("/alerts/stream", s.alertStream)
	})
}
