package service

import (
	"context"

	"github.com/stateforensics/stateforensics/internal/domain"
)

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
