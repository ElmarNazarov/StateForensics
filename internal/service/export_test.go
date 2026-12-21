package service

import (
	"context"

	"github.com/stateforensics/stateforensics/internal/auth"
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
