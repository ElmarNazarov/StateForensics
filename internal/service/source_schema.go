package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// validateEntityTypesAndFormat adds the static checks of entity type routing, file encoding
// and schema history options to a SourceSpec validation (SF-FR-02, SF-FR-03, SF-FR-10).
//
// Every record must map to a declared entity type deterministically: with one key type that
// type is used; with several, scope.entityType names the type of every record, and/or
// scope.entityTypeMap maps each table (SQL, XLSX sheet), topic (Debezium, Kafka) or entity set
// (REST, OData) of the scope to one. An unmapped item without scope.entityType is refused.
func validateEntityTypesAndFormat(spec domain.SourceSpec, errs map[string]string) {
	if et := spec.Scope.EntityType; et != "" {
		if _, ok := spec.Keys[et]; !ok {
			errs["scope.entityType"] = fmt.Sprintf("entity type %q is not declared in keys", et)
		}
	}
	kind, items := sources.RoutingScope(spec)
	if len(spec.Scope.EntityTypeMap) > 0 {
		inScope := map[string]bool{}
		for _, it := range items {
			inScope[it] = true
		}
		var problems []string
		if kind == "" {
			problems = append(problems, "adapter "+spec.Adapter+" has no tables, topics or entity sets to map; use scope.entityType")
		}
		names := make([]string, 0, len(spec.Scope.EntityTypeMap))
		for it := range spec.Scope.EntityTypeMap {
			names = append(names, it)
		}
		sort.Strings(names)
		for _, it := range names {
			et := spec.Scope.EntityTypeMap[it]
			if kind != "" && !inScope[it] {
				problems = append(problems, fmt.Sprintf("%q is not in scope.%s", it, kind))
			}
			if _, ok := spec.Keys[et]; !ok {
				problems = append(problems, fmt.Sprintf("%q maps to entity type %q, which is not declared in keys", it, et))
			}
		}
		if spec.Scope.EntityType == "" {
			for _, it := range items {
				if _, ok := spec.Scope.EntityTypeMap[it]; !ok {
					problems = append(problems, fmt.Sprintf("%q has no entity type (map it or set scope.entityType)", it))
				}
			}
		}
		if len(problems) > 0 {
			errs["scope.entityTypeMap"] = strings.Join(problems, "; ")
		}
	} else if spec.Scope.EntityType == "" && len(spec.Keys) > 1 {
		hint := "set scope.entityType"
		if kind != "" {
			hint += " or map each of scope." + kind + " in scope.entityTypeMap"
		}
		errs["scope.entityType"] = "keys declare several entity types: " + hint + " so every record has a declared entity type"
	}
	switch strings.ToLower(spec.Format.Encoding) {
	case "", "utf-8", "utf8", "windows-1251", "cp1251", "latin1", "iso-8859-1":
	default:
		errs["format.encoding"] = "utf-8|windows-1251|latin1"
	}
	if spec.Format.Encoding != "" && spec.Adapter != "csv-v1" {
		errs["format.encoding"] = "a declared encoding applies to csv-v1 sources (JSON is UTF-8 by definition, XLSX stores Unicode)"
	}
	switch spec.SchemaCompatibility {
	case "", "backward", "full", "none":
	default:
		errs["schemaCompatibility"] = "backward|full|none"
	}
	if f := spec.SchemaVersionField; f != "" {
		if _, declared := spec.Fields[f]; declared {
			errs["schemaVersionField"] = fmt.Sprintf("%q is record metadata (the schema version), not a declared field", f)
		}
	}
	if spec.Limits.MaxRows < 0 || spec.Limits.MaxBytes < 0 || spec.Limits.MaxColumns < 0 {
		errs["limits"] = "limits must be >= 0"
	}
}

// ---------------------------------------------------------------- schema versions (SF-FR-10)

// schemaVersionID is the storage id of one approved schema version of a source.
func schemaVersionID(sourceID, version string) string { return sourceID + "|" + version }

// schemaCompatibility is the compatibility rule of a spec (backward by default).
func schemaCompatibility(spec domain.SourceSpec) string {
	if spec.SchemaCompatibility == "" {
		return "backward"
	}
	return spec.SchemaCompatibility
}

// recordSchemaVersion stores the schema version of an approved spec. Versions are immutable:
// an existing version is kept as approved (the compatibility check refuses a revision that
// would redefine it).
func (s *Service) recordSchemaVersion(ctx context.Context, project string, src domain.Source, spec domain.SourceSpec, rev int, createdBy, approvedBy string) error {
	id := schemaVersionID(src.ID, spec.SchemaVersion)
	var existing domain.SchemaVersion
	if err := s.Store.Get(ctx, storage.KSchemaVersion, project, id, &existing); err == nil {
		return nil
	} else if !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	sv := domain.SchemaVersion{ID: id, ProjectID: project, SourceID: src.ID, Source: spec.SourceID, Version: spec.SchemaVersion, Fields: spec.Fields, Keys: spec.Keys,
		Compatibility: schemaCompatibility(spec), SpecRevision: rev, SpecHash: hashJSON(spec), Status: "approved", CreatedBy: createdBy, ApprovedBy: approvedBy, CreatedAt: s.Now()}
	if err := s.Store.Create(ctx, storage.KSchemaVersion, project, id, sv); err != nil && !errors.Is(err, storage.ErrConflict) {
		return err
	}
	s.audit(ctx, project, "source.schema_version", src.ID, map[string]any{"version": sv.Version, "spec_revision": rev, "spec_hash": sv.SpecHash})
	return nil
}

// schemaVersions returns the approved schema versions of a source by version. A source
// approved before schema history existed has none recorded: its current spec is its version.
func (s *Service) schemaVersions(ctx context.Context, project string, src domain.Source) map[string]domain.SchemaVersion {
	var all []domain.SchemaVersion
	_ = listAll(ctx, s.Store, storage.KSchemaVersion, project, map[string]any{"source_id": src.ID}, &all)
	out := map[string]domain.SchemaVersion{}
	for _, v := range all {
		if v.Status == "approved" {
			out[v.Version] = v
		}
	}
	if _, ok := out[src.Spec.SchemaVersion]; !ok && src.Approved {
		out[src.Spec.SchemaVersion] = domain.SchemaVersion{SourceID: src.ID, Version: src.Spec.SchemaVersion, Fields: src.Spec.Fields, Keys: src.Spec.Keys, Status: "approved"}
	}
	return out
}

// schemaForVersion is the engine RecordSchema for records of one entity type that carry
// schema version `version`: the current spec for its own version, the approved version's
// fields and keys for an older approved version, and otherwise the current spec, whose single
// known version makes the engine quarantine the records as unknown_schema_version.
func schemaForVersion(spec domain.SourceSpec, versions map[string]domain.SchemaVersion, entityType, version string) map[string]any {
	if version == spec.SchemaVersion {
		return recordSchema(spec, entityType)
	}
	if v, ok := versions[version]; ok {
		old := spec
		old.SchemaVersion, old.Fields, old.Keys = v.Version, v.Fields, v.Keys
		if _, declared := old.Keys[entityType]; declared {
			return recordSchema(old, entityType)
		}
	}
	return recordSchema(spec, entityType)
}

// ListSchemaVersions lists the approved schema versions of a source.
func (s *Service) ListSchemaVersions(ctx context.Context, project, id string) ([]domain.SchemaVersion, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	if !sourceAllowed(ctx, id) {
		return nil, storage.ErrNotFound
	}
	var src domain.Source
	if err := s.Store.Get(ctx, storage.KSource, project, id, &src); err != nil {
		return nil, err
	}
	out := []domain.SchemaVersion{}
	for _, v := range s.schemaVersions(ctx, project, src) {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SpecRevision != out[j].SpecRevision {
			return out[i].SpecRevision < out[j].SpecRevision
		}
		return out[i].Version < out[j].Version
	})
	return out, nil
}

// ---------------------------------------------------------------- source spec revisions

// ProposeRevision is the body of a source spec revision.
type ProposeRevision struct {
	Spec   domain.SourceSpec `json:"spec"`
	Reason string            `json:"reason,omitempty"`
}

// specChanges lists what a revision changes and checks it against the source's schema
// history and the current spec's compatibility rule:
//   - sourceId and adapter are immutable (they identify the ledger history);
//   - without a new schemaVersion, fields, keys, the entity type mapping and the schema
//     version field must not change (an approved version is immutable);
//   - a new schemaVersion must not redefine an existing approved version, and must satisfy
//     the current rule: backward (keys unchanged; no field removed or retyped; fields may be
//     added), full (keys and field names/types unchanged) or none (no restriction).
func specChanges(cur, next domain.SourceSpec, versions map[string]domain.SchemaVersion) ([]string, map[string]string) {
	errs := map[string]string{}
	var changes []string
	if next.SourceID != cur.SourceID {
		errs["spec.sourceId"] = "is immutable (it identifies the source's ledger history)"
	}
	if next.Adapter != cur.Adapter {
		errs["spec.adapter"] = "is immutable; register a new source for another adapter"
	}
	same := func(a, b any) bool { return hashJSON(a) == hashJSON(b) }
	for _, c := range []struct {
		name string
		a, b any
	}{
		{"location", cur.Location, next.Location}, {"secretRef", cur.SecretRef, next.SecretRef}, {"scope", cur.Scope, next.Scope},
		{"keys", cur.Keys, next.Keys}, {"fields", cur.Fields, next.Fields}, {"time", cur.Time, next.Time}, {"eventId", cur.EventID, next.EventID},
		{"completeness", cur.Completeness, next.Completeness}, {"limits", cur.Limits, next.Limits}, {"format", cur.Format, next.Format},
		{"schemaVersion", cur.SchemaVersion, next.SchemaVersion}, {"schemaVersionField", cur.SchemaVersionField, next.SchemaVersionField},
		{"schemaCompatibility", cur.SchemaCompatibility, next.SchemaCompatibility}, {"fieldClassifications", cur.FieldClassifications, next.FieldClassifications},
		{"piiPolicy", cur.PIIPolicy, next.PIIPolicy}, {"checkpointRef", cur.CheckpointRef, next.CheckpointRef},
	} {
		if !same(c.a, c.b) {
			changes = append(changes, c.name)
		}
	}
	if len(changes) == 0 && len(errs) == 0 {
		errs["spec"] = "the revision changes nothing"
	}
	schemaChanged := !same(cur.Fields, next.Fields) || !same(cur.Keys, next.Keys) || !same(cur.Scope.EntityTypeMap, next.Scope.EntityTypeMap) ||
		cur.Scope.EntityType != next.Scope.EntityType || cur.SchemaVersionField != next.SchemaVersionField
	if next.SchemaVersion == cur.SchemaVersion {
		if schemaChanged {
			errs["spec.schemaVersion"] = fmt.Sprintf("fields, keys or the entity type mapping change: approved schema version %q is immutable, declare a new schemaVersion", cur.SchemaVersion)
		}
		return changes, errs
	}
	if v, ok := versions[next.SchemaVersion]; ok && (!same(v.Fields, next.Fields) || !same(v.Keys, next.Keys)) {
		errs["spec.schemaVersion"] = fmt.Sprintf("schema version %q is already approved with other fields or keys (versions are immutable)", next.SchemaVersion)
		return changes, errs
	}
	rule := schemaCompatibility(cur)
	if rule == "none" {
		return changes, errs
	}
	if !same(cur.Keys, next.Keys) {
		errs["spec.keys"] = "keys must not change under " + rule + " compatibility"
	}
	var bad, added []string
	for name, f := range cur.Fields {
		nf, ok := next.Fields[name]
		if !ok || nf.Type != f.Type || nf.Unit != f.Unit || !same(nf.Scale, f.Scale) || nf.Source != f.Source {
			bad = append(bad, name)
		}
	}
	for name := range next.Fields {
		if _, ok := cur.Fields[name]; !ok {
			added = append(added, name)
		}
	}
	sort.Strings(bad)
	sort.Strings(added)
	switch {
	case len(bad) > 0:
		errs["spec.fields"] = fmt.Sprintf("fields removed or retyped (%s) violate %s compatibility", strings.Join(bad, ", "), rule)
	case rule == "full" && len(added) > 0:
		errs["spec.fields"] = fmt.Sprintf("fields added (%s) violate full compatibility", strings.Join(added, ", "))
	}
	return changes, errs
}

// ProposeSourceRevision proposes a new spec for a source (for example a new schema version).
// The source keeps reading with its current spec until another member approves the revision.
func (s *Service) ProposeSourceRevision(ctx context.Context, project, id string, req ProposeRevision) (domain.SourceRevision, error) {
	p, err := s.authorize(ctx, project, auth.SourceWrite)
	if err != nil {
		return domain.SourceRevision{}, err
	}
	var src domain.Source
	if err := s.Store.Get(ctx, storage.KSource, project, id, &src); err != nil {
		return domain.SourceRevision{}, err
	}
	if src.Revoked {
		return domain.SourceRevision{}, Denied("source is revoked")
	}
	spec := req.Spec
	spec.Project = project
	errs := ValidateSpec(spec)
	changes, cerrs := specChanges(src.Spec, spec, s.schemaVersions(ctx, project, src))
	for k, v := range cerrs {
		errs[k] = v
	}
	if len(errs) > 0 {
		return domain.SourceRevision{}, &Error{Code: CodeInvalidInput, Status: 400, Message: "invalid source revision", Fields: errs}
	}
	rev := domain.SourceRevision{ID: domain.NewID("srev"), ProjectID: project, SourceID: id, Revision: src.SpecRevision + 1, BaseSpecHash: src.SpecHash, Spec: spec,
		SpecHash: hashJSON(spec), Changes: changes, Status: "proposed", Reason: req.Reason, CreatedBy: p.Subject, CreatedAt: s.Now()}
	if err := s.Store.Create(ctx, storage.KSourceRevision, project, rev.ID, rev); err != nil {
		return domain.SourceRevision{}, err
	}
	s.audit(ctx, project, "source.revision.propose", id, map[string]any{"revision": rev.ID, "changes": changes, "schema_version": spec.SchemaVersion, "spec_hash": rev.SpecHash})
	return rev, nil
}

// ListSourceRevisions lists the proposed and approved revisions of a source.
func (s *Service) ListSourceRevisions(ctx context.Context, project, id string) ([]domain.SourceRevision, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	if err := s.visibleSource(ctx, project, id); err != nil {
		return nil, err
	}
	out := []domain.SourceRevision{}
	if err := listAll(ctx, s.Store, storage.KSourceRevision, project, map[string]any{"source_id": id}, &out); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// ApproveSourceRevision applies a proposed revision (four-eyes: not by its author unless the
// deployment allows self-approval). It applies only to the spec it was proposed against, keeps
// the source id, approval, checkpoints and ledger history, and records a new schema version.
// Records quarantined under an unknown version can then be reprocessed.
func (s *Service) ApproveSourceRevision(ctx context.Context, project, id, revID string) (domain.Source, error) {
	p, err := s.authorize(ctx, project, auth.SourceApprove)
	if err != nil {
		return domain.Source{}, err
	}
	var rev domain.SourceRevision
	if err := s.Store.Get(ctx, storage.KSourceRevision, project, revID, &rev); err != nil || rev.SourceID != id {
		return domain.Source{}, NotFound()
	}
	if rev.Status != "proposed" {
		return domain.Source{}, Conflict("revision is %s", rev.Status)
	}
	self := rev.CreatedBy == p.Subject
	selfOK, _, err := s.selfApproval(ctx, project)
	if err != nil {
		return domain.Source{}, err
	}
	if self && !selfOK {
		return domain.Source{}, Denied("a source revision must be approved by a member other than its author")
	}
	var src domain.Source
	err = s.Store.Update(ctx, storage.KSource, project, id, &src, func() error {
		if src.Revoked {
			return Denied("source is revoked")
		}
		if src.SpecHash != rev.BaseSpecHash {
			return Conflict("the source spec changed since the revision was proposed; propose it again")
		}
		src.Spec, src.SpecHash, src.SpecRevision, src.AdapterVersion, src.UpdatedAt = rev.Spec, rev.SpecHash, rev.Revision, AdapterVersion(rev.Spec.Adapter), s.Now()
		return nil
	})
	if err != nil {
		return domain.Source{}, err
	}
	now := s.Now()
	_ = s.Store.Update(ctx, storage.KSourceRevision, project, revID, &rev, func() error {
		rev.Status, rev.ApprovedBy, rev.ApprovedAt = "approved", p.Subject, &now
		return nil
	})
	var others []domain.SourceRevision
	_ = listAll(ctx, s.Store, storage.KSourceRevision, project, map[string]any{"source_id": id, "status": "proposed"}, &others)
	for _, o := range others {
		var x domain.SourceRevision
		_ = s.Store.Update(ctx, storage.KSourceRevision, project, o.ID, &x, func() error { x.Status = "superseded"; return nil })
	}
	if err := s.recordSchemaVersion(ctx, project, src, src.Spec, src.SpecRevision, rev.CreatedBy, p.Subject); err != nil {
		return src, err
	}
	s.audit(ctx, project, "source.revision.approve", id, map[string]any{"revision": revID, "spec_revision": src.SpecRevision, "spec_hash": src.SpecHash,
		"schema_version": src.Spec.SchemaVersion, "changes": rev.Changes, "self_approved": self})
	return src, nil
}
