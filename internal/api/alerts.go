package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

// Pull-based schedule alerts (S10, ADR-0003): list, SSE stream and Prometheus counters. No
// handler here sends anything outbound.

func alertFilter(r *http.Request) service.AlertFilter {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	return service.AlertFilter{ScheduleID: q.Get("schedule_id"), Severity: q.Get("severity"), After: q.Get("cursor"), Limit: limit}
}

func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request) {
	v, next, err := s.Svc.ListAlerts(r.Context(), pp(r, "project"), alertFilter(r))
	s.respond(w, r, 200, page[domain.ScheduleAlert]{Items: v, Next: next}, err)
}

// alertStream streams alerts as Server-Sent Events in sequence order. The event id is the
// alert id (the list cursor); Last-Event-ID or ?cursor= resumes after a reconnect. Alerts are
// gapless per project, so a resumed stream never misses one.
func (s *Server) alertStream(w http.ResponseWriter, r *http.Request) {
	project := pp(r, "project")
	f := alertFilter(r)
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		f.After = v
	}
	f.Limit = 100
	// Authorize and validate the cursor before switching to the stream.
	if _, _, err := s.Svc.ListAlerts(r.Context(), project, service.AlertFilter{After: f.After, Severity: f.Severity, Limit: 1}); err != nil {
		s.fail(w, r, err)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		s.fail(w, r, service.Invalid("streaming unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	fl.Flush()
	ctx, cancel := s.streamContext(r)
	defer cancel()
	live := s.liveCheck(r)
	poll := 500 * time.Millisecond
	idle := 0
	for {
		if !live(ctx) {
			return // the credential was revoked or expired: end the stream
		}
		items, _, err := s.Svc.ListAlerts(ctx, project, f)
		if err != nil {
			return // membership revoked or store unavailable: end the stream
		}
		for _, a := range items {
			b, _ := json.Marshal(a)
			fmt.Fprintf(w, "id: %s\nevent: alert\ndata: %s\n\n", a.ID, b)
			f.After = a.ID
		}
		if len(items) > 0 {
			idle = 0
			fl.Flush()
			if len(items) == f.Limit {
				continue
			}
		} else if idle++; idle%30 == 0 {
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}

// alertCollector exports sf_schedule_alerts_total{project,severity} and the time of the last
// alert per series, read from the alert records (exact across API and worker processes).
type alertCollector struct {
	svc   *service.Service
	total *prometheus.Desc
	last  *prometheus.Desc
}

func newAlertCollector(svc *service.Service) *alertCollector {
	return &alertCollector{svc: svc,
		total: prometheus.NewDesc("sf_schedule_alerts_total", "Sanitized schedule result alerts by project and severity (info, warning, critical).", []string{"project", "severity"}, nil),
		last:  prometheus.NewDesc("sf_schedule_alert_last_timestamp_seconds", "Unix time of the latest schedule alert by project and severity.", []string{"project", "severity"}, nil)}
}

func (c *alertCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.total; ch <- c.last }

func (c *alertCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	counters, err := c.svc.AlertCounters(ctx)
	if err != nil {
		return
	}
	for _, x := range counters {
		ch <- prometheus.MustNewConstMetric(c.total, prometheus.CounterValue, float64(x.Count), x.Project, x.Severity)
		ch <- prometheus.MustNewConstMetric(c.last, prometheus.GaugeValue, float64(x.Last.Unix()), x.Project, x.Severity)
	}
}

// ---------------------------------------------------------------- plugins

func (s *Server) pluginConformance(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.RunPluginConformance(r.Context(), pp(r, "plugin"))
	s.respond(w, r, 200, v, err)
}

func (s *Server) listPluginConformance(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x domain.PluginConformance) string { return x.ID }, func() ([]domain.PluginConformance, error) {
		return s.Svc.ListPluginConformance(r.Context(), pp(r, "plugin"))
	})
}

func (s *Server) revokePlugin(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.RevokePlugin(r.Context(), pp(r, "plugin"))
	s.respond(w, r, 200, v, err)
}
