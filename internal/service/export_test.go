package service

import (
	"context"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
)

// CoverageForTest exposes the completeness map a reconciliation with the knowledge time "now"
// would pass to the engine.
func (s *Service) CoverageForTest(ctx context.Context, project string, names []string, cutoff string) (map[string]any, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	m, _, err := s.completenessFor(ctx, project, names, cutoff)
	return m, err
}

// Test hooks for the external service_test package.

// SetBeforeScheduleClaim installs a hook run between listing a due schedule and claiming it,
// so a test can land a revocation in that window.
func (s *Service) SetBeforeScheduleClaim(f func(domain.Schedule)) { s.beforeScheduleClaim = f }

// ExecuteJob runs one queued job now, as a worker would.
func (j *Jobs) ExecuteJob(ctx context.Context, id string) bool {
	return j.execute(ctx, id, "test-worker")
}

// ScheduleSignature recomputes the keyed signature of a schedule with this service's key.
func (s *Service) ScheduleSignature(sc domain.Schedule) (string, error) { return s.scheduleSig(sc) }
