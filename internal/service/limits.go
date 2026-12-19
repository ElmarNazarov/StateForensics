package service

import (
	"context"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Reconciliation event budget (admitted limit "reconcile event budget"): the deployment sets
// the maximum (SF_MAX_EVENTS, Config.MaxEvents, default 5,000,000), which is also the default
// of every project; a project admin may set a lower or equal budget for the project. Both are
// discoverable: the deployment values in /v1/capabilities, the project's in its limits.

// ProjectLimitsView is the effective resource limits of a project.
type ProjectLimitsView struct {
	ReconcileEventBudget        int  `json:"reconcile_event_budget"`
	ReconcileEventBudgetMax     int  `json:"reconcile_event_budget_max"`
	ReconcileEventBudgetDefault bool `json:"reconcile_event_budget_default"`
}

// eventBudget is the event budget of reconciliations in a project.
func (s *Service) eventBudget(ctx context.Context, project string) int {
	var pr domain.Project
	if s.Store.Get(ctx, storage.KProject, project, project, &pr) == nil {
		if b := pr.Limits.ReconcileEventBudget; b > 0 && b <= s.Cfg.MaxEvents {
			return b
		}
	}
	return s.Cfg.MaxEvents
}

func (s *Service) limitsView(ctx context.Context, project string) ProjectLimitsView {
	b := s.eventBudget(ctx, project)
	return ProjectLimitsView{ReconcileEventBudget: b, ReconcileEventBudgetMax: s.Cfg.MaxEvents, ReconcileEventBudgetDefault: b == s.Cfg.MaxEvents}
}

// GetProjectLimits returns the effective limits of a project.
func (s *Service) GetProjectLimits(ctx context.Context, project string) (ProjectLimitsView, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return ProjectLimitsView{}, err
	}
	return s.limitsView(ctx, project), nil
}

// SetProjectLimits sets a project's limits (project admin). A budget of 0 restores the
// deployment default; a budget above the deployment maximum is refused.
func (s *Service) SetProjectLimits(ctx context.Context, project string, l domain.ProjectLimits) (ProjectLimitsView, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectAdmin); err != nil {
		return ProjectLimitsView{}, err
	}
	if l.ReconcileEventBudget < 0 || l.ReconcileEventBudget > s.Cfg.MaxEvents {
		return ProjectLimitsView{}, &Error{Code: CodeInvalidInput, Status: 400, Message: "invalid limits",
			Fields: map[string]string{"reconcile_event_budget": "must be between 1 and the deployment maximum " + itoa(s.Cfg.MaxEvents) + " (0 restores the default)"}}
	}
	var pr domain.Project
	if err := s.Store.Update(ctx, storage.KProject, project, project, &pr, func() error { pr.Limits = l; return nil }); err != nil {
		return ProjectLimitsView{}, err
	}
	v := s.limitsView(ctx, project)
	s.audit(ctx, project, "project.limits", project, map[string]any{"reconcile_event_budget": v.ReconcileEventBudget, "max": v.ReconcileEventBudgetMax})
	return v, nil
}
