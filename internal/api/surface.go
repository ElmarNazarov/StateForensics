package api

import (
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/stateforensics/stateforensics/internal/service"
)

// §9 surface routes: entity views, reconciliation resume/review, rule components and plan
// cancel. Authorization is in the service layer like every other project route.
func (s *Server) surfaceRoutes(r chi.Router) {
	r.Get("/entities/{entity}/views", s.entityViews)
	r.Post("/reconciliations/{rec}/resume", s.resumeRec)
	r.Post("/reconciliations/{rec}/review", s.reviewRec)
	for _, c := range []string{"mappings", "authorities", "invariants"} {
		r.Get("/"+c, s.listRuleComponents(c))
		r.Post("/"+c, s.proposeRuleComponent(c))
		r.Get("/"+c+"/{ruleset}", s.getRuleComponent(c))
		r.Post("/"+c+"/{ruleset}/approve", s.approveRuleComponent(c))
	}
	r.Post("/recovery-plans/{plan}/cancel", s.cancelPlan)
}

func (s *Server) entityViews(w http.ResponseWriter, r *http.Request) {
	id, err := url.PathUnescape(pp(r, "entity"))
	if err != nil {
		s.fail(w, r, service.Invalid("entity must be a URL-escaped logical id"))
		return
	}
	v, err := s.Svc.GetEntityViews(r.Context(), pp(r, "project"), id, r.URL.Query().Get("reconciliation"))
	s.respond(w, r, 200, v, err)
}

func (s *Server) resumeRec(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.ResumeReconciliation(r.Context(), pp(r, "project"), pp(r, "rec"), r.Header.Get("Idempotency-Key"))
	s.respond(w, r, 202, v, err)
}

func (s *Server) reviewRec(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.ReconciliationReview](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.ReviewReconciliation(r.Context(), pp(r, "project"), pp(r, "rec"), in)
	s.respond(w, r, 200, v, err)
}

func (s *Server) listRuleComponents(c string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		paged(s, w, r, func(x service.RuleComponent) string { return x.ID }, func() ([]service.RuleComponent, error) {
			return s.Svc.ListRuleComponents(r.Context(), pp(r, "project"), c, r.URL.Query().Get("ruleset"))
		})
	}
}

func (s *Server) proposeRuleComponent(c string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, ok := body[service.RuleComponentRequest](s, w, r)
		if !ok {
			return
		}
		v, err := s.Svc.ProposeRuleComponent(r.Context(), pp(r, "project"), c, in)
		s.respond(w, r, 201, v, err)
	}
}

func (s *Server) getRuleComponent(c string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Svc.GetRuleComponent(r.Context(), pp(r, "project"), c, pp(r, "ruleset"))
		s.respond(w, r, 200, v, err)
	}
}

func (s *Server) approveRuleComponent(c string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Svc.ApproveRuleComponent(r.Context(), pp(r, "project"), c, pp(r, "ruleset"))
		s.respond(w, r, 200, v, err)
	}
}

func (s *Server) cancelPlan(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.PlanCancelRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.CancelPlan(r.Context(), pp(r, "project"), pp(r, "plan"), in)
	s.respond(w, r, 200, v, err)
}
