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
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/service"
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

	reqs    *prometheus.CounterVec
	latency *prometheus.HistogramVec
	reg     *prometheus.Registry
}

func New(svc *service.Service) *Server {
	s := &Server{Svc: svc, Log: slog.Default(), MaxBody: 32 << 20, reg: prometheus.NewRegistry()}
	s.reqs = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sf_http_requests_total", Help: "HTTP requests by route and status class."}, []string{"route", "method", "class"})
	s.latency = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "sf_http_request_seconds", Help: "HTTP latency by route.", Buckets: prometheus.DefBuckets}, []string{"route"})
	s.reg.MustRegister(s.reqs, s.latency, collectors.NewGoCollector())
	return s
}

// Registry exposes the metrics registry so workers can add their own collectors.
func (s *Server) Registry() *prometheus.Registry { return s.reg }

type problem struct {
	Type      string            `json:"type"`
	Title     string            `json:"title"`
	Status    int               `json:"status"`
	Code      string            `json:"code"`
	Detail    string            `json:"detail"`
	RequestID string            `json:"request_id"`
	Fields    map[string]string `json:"fields,omitempty"`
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
		s.Log.Error("request failed", "request_id", service.RequestID(r.Context()), "code", e.Code, "err", e.Message)
		detail = "internal error; see server logs with the request id"
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(st)
	_ = json.NewEncoder(w).Encode(problem{Type: "https://stateforensics.dev/problems/" + strings.ToLower(e.Code), Title: http.StatusText(st), Status: st, Code: e.Code,
		Detail: detail, RequestID: service.RequestID(r.Context()), Fields: e.Fields})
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
		rid := r.Header.Get("X-Request-ID")
		if rid == "" || len(rid) > 64 {
			rid = newReqID()
		}
		w.Header().Set("X-Request-ID", rid)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		ctx := service.WithRequestID(r.Context(), rid)
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r.WithContext(ctx))
		route := "unmatched"
		if rc := chi.RouteContext(ctx); rc != nil && rc.RoutePattern() != "" {
			route = rc.RoutePattern()
		}
		s.reqs.WithLabelValues(route, r.Method, strconv.Itoa(sw.status/100)+"xx").Inc()
		s.latency.WithLabelValues(route).Observe(time.Since(start).Seconds())
		s.Log.Info("http", "request_id", rid, "method", r.Method, "route", route, "status", sw.status, "ms", time.Since(start).Milliseconds())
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
	r.Handle("/metrics", promhttp.HandlerFor(s.reg, promhttp.HandlerOpts{}))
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
	r.Get("/ops/connector-health", s.connectorHealth)
	r.Get("/ops/worker-pools", s.workerPools)
	r.Post("/ops/purge", s.purge)
	r.Get("/ops/backup", s.backup)
	r.Post("/ops/restore", s.restore)
	r.Get("/ops/doctor", s.doctor)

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
		r.Post("/findings/{finding}/export", s.exportFinding)

		r.Get("/recovery-plans", s.listPlans)
		r.Get("/recovery-plans/{plan}", s.getPlan)
		r.Post("/recovery-plans/{plan}/approvals", s.approvePlan)
		r.Post("/recovery-plans/{plan}/lab-rehearse", s.rehearse)
		r.Get("/recovery-plans/{plan}/trials", s.trials)
		r.Get("/recovery-plans/{plan}/effects", s.effects)
		r.Post("/recovery-plans/{plan}/export", s.exportPlan)
		r.Post("/recovery-plans/{plan}/verify-current-state", s.verifyCurrent)

		r.Get("/bundles/{bundle}", s.getBundle)
		r.Get("/bundles/{bundle}/download", s.downloadBundle)
		r.Post("/bundles/{bundle}/replay", s.replayStored)

		r.Post("/schedules", s.createSchedule)
		r.Get("/schedules", s.listSchedules)
		r.Post("/schedules/{schedule}/approve", s.approveSchedule)
		r.Post("/schedules/{schedule}/revoke", s.revokeSchedule)
	})
}
