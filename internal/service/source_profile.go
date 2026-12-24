package service

import (
	"context"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// saveSourceProfile keeps the discovery of a successful validation as the source's profile
// (SF-FR-04 "schema/profile preserved"): fields, column types and nullability, row counts per
// table, entity types, partitions, read scopes and the verified privileges. Each validation
// replaces the profile; the audit event records its digest.
func (s *Service) saveSourceProfile(ctx context.Context, project string, src domain.Source, d sources.Discovery) error {
	p := domain.SourceProfile{ID: src.ID, ProjectID: project, SourceID: src.ID, SpecHash: src.SpecHash, DiscoveredAt: s.Now(), Capabilities: d.Capabilities,
		Fields: d.Fields, Columns: d.Columns, RowCounts: d.RowCounts, EntityTypes: d.EntityTypes, Partitions: d.Partitions, ReadScopes: d.ReadScopes,
		Privileges: d.Privileges, Warnings: d.Warnings}
	if p.Fields == nil {
		p.Fields = []string{}
	}
	if err := s.Store.Put(ctx, storage.KSourceProfile, project, src.ID, p); err != nil {
		return err
	}
	s.audit(ctx, project, "source.profile", src.ID, map[string]any{"digest": hashJSON(p), "fields": len(p.Fields), "columns": len(p.Columns), "row_counts": p.RowCounts})
	return nil
}

// GetSourceProfile returns the profile kept from the source's latest successful validation.
func (s *Service) GetSourceProfile(ctx context.Context, project, id string) (domain.SourceProfile, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return domain.SourceProfile{}, err
	}
	if err := s.visibleSource(ctx, project, id); err != nil {
		return domain.SourceProfile{}, err
	}
	var p domain.SourceProfile
	return p, s.Store.Get(ctx, storage.KSourceProfile, project, id, &p)
}
