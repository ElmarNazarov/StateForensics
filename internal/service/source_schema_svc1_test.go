package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func svc1ERPSpec() domain.SourceSpec {
	return domain.SourceSpec{SourceID: "erp", Adapter: "csv-v1", Location: "erp_order_lines.csv", SchemaVersion: "erp-v1",
		Scope: domain.SourceScope{EntityType: "order_line"}, Keys: map[string][]string{"order_line": {"order_no", "line"}},
		Fields: map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}, "qty": {Type: "integer"}, "status": {Type: "string"}},
		Time:   domain.TimeSpec{ObservedZone: "UTC", EventTimeField: "updated_at"}, Completeness: "declared-complete"}
}

// svc1SchemaEnv is a project (owner alice, developer dev, admin adm) with an approved csv
// source "erp" at schema version erp-v1.
func svc1SchemaEnv(t *testing.T) (*Service, string, domain.Source) {
	t.Helper()
	s := newBareSvc(t)
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	prj, err := s.CreateProject(svc1As("alice"), CreateProject{Name: "svc1-schema"})
	if err != nil {
		t.Fatal(err)
	}
	for sub, role := range map[string]domain.Role{"dev": domain.RoleDeveloper, "adm": domain.RoleAdmin} {
		if err := s.AddMember(svc1As("alice"), prj.ID, sub, role); err != nil {
			t.Fatal(err)
		}
	}
	spec := svc1ERPSpec()
	spec.Project = prj.ID
	src := domain.Source{ID: "src_svc1", ProjectID: prj.ID, Spec: spec, SpecHash: hashJSON(spec), SpecRevision: 1, Approved: true, CreatedAt: now}
	if err := s.Store.Put(context.Background(), storage.KSource, prj.ID, src.ID, src); err != nil {
		t.Fatal(err)
	}
	return s, prj.ID, src
}

// Static spec checks for encoding, schema compatibility, the schema version field and limits
// (SF-FR-02, SF-FR-10).
func TestSvc1ValidateSpecFormatAndSchemaOptions(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*domain.SourceSpec)
		key  string
	}{
		{"unknown encoding", func(s *domain.SourceSpec) { s.Format.Encoding = "ebcdic" }, "format.encoding"},
		{"encoding on json", func(s *domain.SourceSpec) {
			s.Adapter, s.Location, s.Format.Encoding = "jsonl-v1", "x.jsonl", "latin1"
		}, "format.encoding"},
		{"bad compatibility", func(s *domain.SourceSpec) { s.SchemaCompatibility = "forward" }, "schemaCompatibility"},
		{"version field declared", func(s *domain.SourceSpec) { s.SchemaVersionField = "status" }, "schemaVersionField"},
		{"negative limits", func(s *domain.SourceSpec) { s.Limits.MaxRows = -1 }, "limits"},
	}
	for _, c := range cases {
		spec := svc1ERPSpec()
		c.mut(&spec)
		if errs := ValidateSpec(spec); errs[c.key] == "" {
			t.Errorf("%s: no error on %s (%v)", c.name, c.key, errs)
		}
	}
	ok := svc1ERPSpec()
	ok.Format.Encoding, ok.SchemaCompatibility, ok.SchemaVersionField = "windows-1251", "full", "schema_v"
	if errs := ValidateSpec(ok); len(errs) != 0 {
		t.Fatalf("valid spec rejected: %v", errs)
	}
}

// Revision checks: identity is immutable, an approved version is immutable, and a new version
// must satisfy the current compatibility rule.
func TestSvc1SpecChangesCompatibility(t *testing.T) {
	cur := svc1ERPSpec()
	versions := map[string]domain.SchemaVersion{"erp-v0": {Version: "erp-v0", Fields: map[string]domain.FieldDef{"x": {Type: "id"}}, Keys: cur.Keys}}
	cases := []struct {
		name string
		mut  func(*domain.SourceSpec)
		key  string
		msg  string
	}{
		{"source id", func(s *domain.SourceSpec) { s.SourceID = "erp2" }, "spec.sourceId", "immutable"},
		{"adapter", func(s *domain.SourceSpec) { s.Adapter = "jsonl-v1" }, "spec.adapter", "immutable"},
		{"nothing", func(*domain.SourceSpec) {}, "spec", "changes nothing"},
		{"fields without new version", func(s *domain.SourceSpec) {
			s.Fields = map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}}
		}, "spec.schemaVersion", "immutable"},
		{"redefine approved version", func(s *domain.SourceSpec) { s.SchemaVersion = "erp-v0" }, "spec.schemaVersion", "already approved"},
		{"keys change", func(s *domain.SourceSpec) {
			s.SchemaVersion, s.Keys = "erp-v2", map[string][]string{"order_line": {"order_no"}}
		}, "spec.keys", "backward"},
		{"field retyped", func(s *domain.SourceSpec) {
			s.SchemaVersion = "erp-v2"
			s.Fields = map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}, "qty": {Type: "decimal"}, "status": {Type: "string"}}
		}, "spec.fields", "qty"},
	}
	for _, c := range cases {
		next := cur
		c.mut(&next)
		_, errs := specChanges(cur, next, versions)
		if !strings.Contains(errs[c.key], c.msg) {
			t.Errorf("%s: %s = %q (%v)", c.name, c.key, errs[c.key], errs)
		}
	}
	// Added fields are fine under backward compatibility, not under full.
	next := cur
	next.SchemaVersion = "erp-v2"
	next.Fields = map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}, "qty": {Type: "integer"}, "status": {Type: "string"}, "note": {Type: "string"}}
	changes, errs := specChanges(cur, next, versions)
	if len(errs) != 0 || strings.Join(changes, ",") != "fields,schemaVersion" {
		t.Fatalf("backward add: %v %v", changes, errs)
	}
	full := cur
	full.SchemaCompatibility = "full"
	next.SchemaCompatibility = "full"
	if _, errs := specChanges(full, next, versions); !strings.Contains(errs["spec.fields"], "full compatibility") {
		t.Fatalf("full add: %v", errs)
	}
	none := cur
	none.SchemaCompatibility = "none"
	drop := cur
	drop.SchemaVersion, drop.SchemaCompatibility, drop.Fields = "erp-v3", "none", map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}}
	if _, errs := specChanges(none, drop, versions); len(errs) != 0 {
		t.Fatalf("none compatibility allows anything: %v", errs)
	}
}

// Schema versions: recorded once, legacy approved sources expose their current spec, older
// versions decode records of their own entity types only.
func TestSvc1SchemaVersionHistory(t *testing.T) {
	s, prj, src := svc1SchemaEnv(t)
	ctx := context.Background()
	if _, err := s.ListSchemaVersions(svc1As("mallory"), prj, src.ID); svc1Code(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	if _, err := s.ListSchemaVersions(svc1As("dev"), prj, "src_missing"); svc1Code(err) != CodeNotFound {
		t.Fatalf("missing source: %v", err)
	}
	vs, err := s.ListSchemaVersions(svc1As("dev"), prj, src.ID)
	if err != nil || len(vs) != 1 || vs[0].Version != "erp-v1" {
		t.Fatalf("legacy source exposes its current spec: %+v %v", vs, err)
	}
	if err := s.recordSchemaVersion(ctx, prj, src, src.Spec, 1, "dev", "adm"); err != nil {
		t.Fatal(err)
	}
	v0 := src.Spec
	v0.SchemaVersion = "erp-v0"
	if err := s.recordSchemaVersion(ctx, prj, src, v0, 0, "dev", "adm"); err != nil {
		t.Fatal(err)
	}
	// A rejected version is not listed.
	if err := s.Store.Put(ctx, storage.KSchemaVersion, prj, "src_svc1|erp-x", domain.SchemaVersion{ID: "src_svc1|erp-x", SourceID: src.ID, Version: "erp-x", Status: "rejected"}); err != nil {
		t.Fatal(err)
	}
	// Recording an existing version again keeps the first record.
	again := src.Spec
	again.Location = "changed.csv"
	if err := s.recordSchemaVersion(ctx, prj, src, again, 9, "x", "y"); err != nil {
		t.Fatal(err)
	}
	vs, err = s.ListSchemaVersions(svc1As("dev"), prj, src.ID)
	if err != nil || len(vs) != 2 || vs[0].Version != "erp-v0" || vs[1].Version != "erp-v1" || vs[1].SpecRevision != 1 {
		t.Fatalf("versions: %+v %v", vs, err)
	}
	f := svc1Faults(s)
	f.set("get:"+storage.KSchemaVersion, errSvc1Store)
	if err := s.recordSchemaVersion(ctx, prj, src, again, 9, "x", "y"); !errors.Is(err, errSvc1Store) {
		t.Fatalf("read failure: %v", err)
	}
	f.set("get:"+storage.KSchemaVersion, nil)
	f.set("create:"+storage.KSchemaVersion, errSvc1Store)
	v5 := src.Spec
	v5.SchemaVersion = "erp-v5"
	if err := s.recordSchemaVersion(ctx, prj, src, v5, 5, "x", "y"); !errors.Is(err, errSvc1Store) {
		t.Fatalf("write failure: %v", err)
	}

	versions := map[string]domain.SchemaVersion{"erp-v0": {Version: "erp-v0", Fields: map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}}, Keys: src.Spec.Keys},
		"inv-v0": {Version: "inv-v0", Keys: map[string][]string{"invoice": {"no"}}}}
	cur := schemaForVersion(src.Spec, versions, "order_line", "erp-v1")
	old := schemaForVersion(src.Spec, versions, "order_line", "erp-v0")
	other := schemaForVersion(src.Spec, versions, "order_line", "inv-v0")
	unknown := schemaForVersion(src.Spec, versions, "order_line", "erp-v9")
	if hashJSON(cur) == hashJSON(old) {
		t.Fatal("an older approved version must decode with its own fields")
	}
	if hashJSON(other) != hashJSON(cur) || hashJSON(unknown) != hashJSON(cur) {
		t.Fatal("a version without this entity type, or an unknown version, uses the current spec")
	}
}

// Source revisions are proposed by a writer, approved by another member against the spec
// they were proposed for, and supersede competing proposals.
func TestSvc1SourceRevisionWorkflow(t *testing.T) {
	s, prj, src := svc1SchemaEnv(t)
	ctx := context.Background()
	dev, adm := svc1As("dev"), svc1As("adm")
	next := src.Spec
	next.SchemaVersion = "erp-v2"
	next.Fields = map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}, "qty": {Type: "integer"}, "status": {Type: "string"}, "note": {Type: "string"}}

	if _, err := s.ProposeSourceRevision(svc1As("mallory"), prj, src.ID, ProposeRevision{Spec: next}); svc1Code(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	if _, err := s.ProposeSourceRevision(dev, prj, "src_missing", ProposeRevision{Spec: next}); svc1Code(err) != CodeNotFound {
		t.Fatalf("missing source: %v", err)
	}
	if _, err := s.ProposeSourceRevision(dev, prj, src.ID, ProposeRevision{Spec: src.Spec}); svc1Code(err) != CodeInvalidInput {
		t.Fatalf("no-op revision: %v", err)
	}
	f := svc1Faults(s)
	f.set("create:"+storage.KSourceRevision, errSvc1Store)
	if _, err := s.ProposeSourceRevision(dev, prj, src.ID, ProposeRevision{Spec: next}); !errors.Is(err, errSvc1Store) {
		t.Fatalf("write failure: %v", err)
	}
	f.set("create:"+storage.KSourceRevision, nil)
	r1, err := s.ProposeSourceRevision(dev, prj, src.ID, ProposeRevision{Spec: next, Reason: "add note"})
	if err != nil || r1.Revision != 2 || r1.Status != "proposed" || r1.BaseSpecHash != src.SpecHash {
		t.Fatalf("propose: %+v %v", r1, err)
	}
	alt := next
	alt.SchemaVersion = "erp-v3"
	r2, err := s.ProposeSourceRevision(adm, prj, src.ID, ProposeRevision{Spec: alt})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListSourceRevisions(svc1As("mallory"), prj, src.ID); svc1Code(err) != CodeNotFound {
		t.Fatalf("non-member list: %v", err)
	}
	revs, err := s.ListSourceRevisions(dev, prj, src.ID)
	if err != nil || len(revs) != 2 || revs[0].ID > revs[1].ID {
		t.Fatalf("list: %+v %v", revs, err)
	}
	f.set("list:"+storage.KSourceRevision, errSvc1Store)
	if _, err := s.ListSourceRevisions(dev, prj, src.ID); !errors.Is(err, errSvc1Store) {
		t.Fatalf("list failure: %v", err)
	}
	f.set("list:"+storage.KSourceRevision, nil)

	// Approval refusals.
	if _, err := s.ApproveSourceRevision(dev, prj, src.ID, r1.ID); svc1Code(err) != CodePolicyDenied {
		t.Fatalf("developer approving: %v", err)
	}
	if _, err := s.ApproveSourceRevision(adm, prj, "src_other", r1.ID); svc1Code(err) != CodeNotFound {
		t.Fatalf("revision of another source: %v", err)
	}
	if _, err := s.ApproveSourceRevision(adm, prj, src.ID, r2.ID); svc1Code(err) != CodePolicyDenied {
		t.Fatalf("author approving: %v", err)
	}
	f.set("get:"+auth.KPolicy, errSvc1Store)
	if _, err := s.ApproveSourceRevision(adm, prj, src.ID, r1.ID); !errors.Is(err, errSvc1Store) {
		t.Fatalf("policy failure: %v", err)
	}
	f.set("get:"+auth.KPolicy, nil)
	f.set("create:"+storage.KSchemaVersion, errSvc1Store)
	if _, err := s.ApproveSourceRevision(adm, prj, src.ID, r1.ID); !errors.Is(err, errSvc1Store) {
		t.Fatalf("schema version failure: %v", err)
	}
	f.set("create:"+storage.KSchemaVersion, nil)
	var got domain.Source
	_ = s.Store.Get(ctx, storage.KSource, prj, src.ID, &got)
	if got.Spec.SchemaVersion != "erp-v2" || got.SpecRevision != 2 {
		t.Fatalf("revision applied: %+v", got.Spec)
	}
	var sup domain.SourceRevision
	_ = s.Store.Get(ctx, storage.KSourceRevision, prj, r2.ID, &sup)
	if sup.Status != "superseded" {
		t.Fatalf("competing proposal: %s", sup.Status)
	}
	if _, err := s.ApproveSourceRevision(adm, prj, src.ID, r1.ID); svc1Code(err) != CodeConflict {
		t.Fatalf("approving twice: %v", err)
	}
	// A proposal made against an older spec, or on a revoked source, is refused.
	stale := domain.SourceRevision{ID: "srev_stale", ProjectID: prj, SourceID: src.ID, Revision: 3, BaseSpecHash: src.SpecHash, Spec: alt, Status: "proposed", CreatedBy: "dev"}
	if err := s.Store.Put(ctx, storage.KSourceRevision, prj, stale.ID, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApproveSourceRevision(adm, prj, src.ID, stale.ID); svc1Code(err) != CodeConflict {
		t.Fatalf("stale base: %v", err)
	}
	got.Revoked = true
	if err := s.Store.Put(ctx, storage.KSource, prj, src.ID, got); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApproveSourceRevision(adm, prj, src.ID, stale.ID); svc1Code(err) != CodePolicyDenied {
		t.Fatalf("revoked source: %v", err)
	}
	if _, err := s.ProposeSourceRevision(dev, prj, src.ID, ProposeRevision{Spec: alt}); svc1Code(err) != CodePolicyDenied {
		t.Fatalf("proposing on a revoked source: %v", err)
	}
}
