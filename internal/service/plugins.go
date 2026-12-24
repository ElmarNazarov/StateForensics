package service

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/plugins"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Plugins (SF-FR-37, §17.2). A trusted administrator installs a plugin artifact under
// SF_PLUGIN_DIR and registers its manifest (static compatibility preflight, digest checked
// against the installed file). name@version is immutable: a new artifact needs a new
// version, which starts unapproved, so an update can never silently change what runs. The
// contract suite runs the plugin in the sandbox; approval accepts only the digest of a
// passing suite run stored for that exact artifact, by an administrator other than the one
// who registered it (unless self-approval is enabled). Every run re-verifies the digest.

// pluginError maps plugin-host errors to the stable service codes.
func pluginError(err error) error {
	pe, ok := plugins.AsError(err)
	if !ok {
		return err
	}
	switch pe.Code {
	case plugins.CodeInvalidManifest, plugins.CodeArtifact:
		return Invalid("%s", pe.Message)
	case plugins.CodeNotGrantable, plugins.CodeDigest, plugins.CodePolicy:
		return Denied("%s", pe.Message)
	case plugins.CodeSandbox:
		return errf(CodeUnsupported, 400, "%s", pe.Message)
	case plugins.CodeTimeout, plugins.CodeQuota:
		return errf(CodeResourceLimit, 413, "%s", pe.Message)
	case plugins.CodeCancelled:
		return errf(CodeInconclusive, 499, "%s", pe.Message)
	case plugins.CodeRefused:
		switch pe.PluginCode {
		case "POLICY_DENIED":
			return Denied("plugin refused the request (%s)", pe.PluginCode)
		case "CONFLICT":
			return Conflict("plugin refused the request (%s)", pe.PluginCode)
		case "UNSUPPORTED", "CONTRACT_MISMATCH":
			return errf(CodeUnsupported, 400, "plugin refused the request (%s)", pe.PluginCode)
		}
		return Invalid("plugin refused the request (%s)", pe.PluginCode)
	}
	return errf(CodeInconclusive, 409, "plugin run failed: %s", pe.Message)
}

// RegisterPlugin records a pinned plugin manifest after the static preflight. Nothing is
// downloaded or executed by registration; the installed artifact's digest must match.
func (s *Service) RegisterPlugin(ctx context.Context, m domain.PluginManifest) (domain.PluginManifest, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return m, err
	}
	if err := plugins.ValidateManifest(m); err != nil {
		return m, pluginError(err)
	}
	if s.Plugins != nil && s.Plugins.Dir != "" {
		if _, err := s.Plugins.LoadArtifact(m); err != nil {
			return m, pluginError(err)
		}
	}
	now := s.Now()
	m.Approved, m.ApprovedBy, m.ApprovedAt, m.ConformanceDigest = false, "", nil, ""
	m.Revoked, m.RevokedBy, m.RevokedAt = false, "", nil
	m.RegisteredBy, m.RegisteredAt = auth.From(ctx).Subject, &now
	if m.TimeoutMs == 0 {
		m.TimeoutMs = plugins.DefaultLimits.TimeoutMs
	}
	id := plugins.ID(m)
	if err := s.Store.Create(ctx, storage.KPlugin, storage.GlobalProject, id, m); err != nil {
		if errors.Is(err, storage.ErrConflict) {
			return m, Conflict("plugin %s is already registered: name@version is immutable, publish a new version for a new artifact", id)
		}
		return m, err
	}
	s.audit(ctx, storage.GlobalProject, "plugin.register", id, map[string]any{"digest": m.Digest, "kind": m.Kind, "contract": m.Contract, "capabilities": m.Capabilities, "license": m.License})
	return m, nil
}

func (s *Service) getPlugin(ctx context.Context, id string) (domain.PluginManifest, error) {
	var m domain.PluginManifest
	return m, s.Store.Get(ctx, storage.KPlugin, storage.GlobalProject, id, &m)
}

// RunPluginConformance runs the contract suite against the installed plugin in the sandbox
// and stores the result; its digest is the only value ApprovePlugin accepts.
func (s *Service) RunPluginConformance(ctx context.Context, id string) (domain.PluginConformance, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return domain.PluginConformance{}, err
	}
	m, err := s.getPlugin(ctx, id)
	if err != nil {
		return domain.PluginConformance{}, err
	}
	if m.Revoked {
		return domain.PluginConformance{}, Conflict("plugin %s is revoked", id)
	}
	if s.Plugins == nil {
		return domain.PluginConformance{}, errf(CodeUnsupported, 400, "plugin execution is not configured (set SF_PLUGIN_DIR)")
	}
	res, err := plugins.RunSuite(ctx, s.Plugins, m)
	if err != nil {
		return res, pluginError(err)
	}
	res.ID, res.RunBy = domain.NewID("pcf"), auth.From(ctx).Subject
	if err := s.Store.Create(ctx, storage.KPluginConformance, storage.GlobalProject, res.ID, res); err != nil {
		return res, err
	}
	s.audit(ctx, storage.GlobalProject, "plugin.conformance", id, map[string]any{"run": res.ID, "digest": res.Digest, "passed": res.Passed, "runner": res.Runner})
	return res, nil
}

// ListPluginConformance lists stored suite runs of a plugin (admin).
func (s *Service) ListPluginConformance(ctx context.Context, id string) ([]domain.PluginConformance, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	out := []domain.PluginConformance{}
	err := listAll(ctx, s.Store, storage.KPluginConformance, storage.GlobalProject, map[string]any{"plugin_id": id}, &out)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, err
}

// ApprovePlugin approves a registered plugin for the digest of a passing contract-suite run
// that this deployment produced for the plugin's pinned artifact and current suite version.
func (s *Service) ApprovePlugin(ctx context.Context, id, conformanceDigest string) (domain.PluginManifest, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return domain.PluginManifest{}, err
	}
	p := auth.From(ctx)
	m, err := s.getPlugin(ctx, id)
	if err != nil {
		return m, err
	}
	var runs []domain.PluginConformance
	if err := listAll(ctx, s.Store, storage.KPluginConformance, storage.GlobalProject, map[string]any{"plugin_id": id, "digest": conformanceDigest}, &runs); err != nil {
		return m, err
	}
	ok := false
	for _, r := range runs {
		if r.Passed && r.Suite == plugins.Suite && r.ArtifactDigest == m.Digest && plugins.SuiteDigest(r) == r.Digest {
			ok = true
		}
	}
	if !ok {
		return m, &Error{Code: CodeApprovalRequired, Status: 403, Message: "conformance_digest is not the digest of a passing contract-suite run of " + id + " for its pinned artifact: run POST /v1/plugins/" + id + "/conformance and approve its digest"}
	}
	err = s.Store.Update(ctx, storage.KPlugin, storage.GlobalProject, id, &m, func() error {
		if m.Revoked {
			return Conflict("plugin revoked")
		}
		if m.RegisteredBy == p.Subject && !s.Cfg.AllowSelfApproval {
			return Denied("plugin approver must differ from the administrator who registered it")
		}
		now := s.Now()
		m.Approved, m.ApprovedBy, m.ApprovedAt, m.ConformanceDigest = true, p.Subject, &now, conformanceDigest
		return nil
	})
	if err == nil {
		s.audit(ctx, storage.GlobalProject, "plugin.approve", id, map[string]string{"conformance_digest": conformanceDigest, "digest": m.Digest})
	}
	return m, err
}

// RevokePlugin stops every future run of the plugin (sources naming it fail closed).
func (s *Service) RevokePlugin(ctx context.Context, id string) (domain.PluginManifest, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return domain.PluginManifest{}, err
	}
	var m domain.PluginManifest
	err := s.Store.Update(ctx, storage.KPlugin, storage.GlobalProject, id, &m, func() error {
		if !m.Revoked {
			now := s.Now()
			m.Revoked, m.RevokedBy, m.RevokedAt, m.Approved = true, auth.From(ctx).Subject, &now, false
		}
		return nil
	})
	if err == nil {
		s.audit(ctx, storage.GlobalProject, "plugin.revoke", id, nil)
	}
	return m, err
}

func (s *Service) ListPlugins(ctx context.Context) ([]domain.PluginManifest, error) {
	if auth.From(ctx) == nil {
		return nil, auth.ErrUnauthenticated
	}
	out := []domain.PluginManifest{}
	return out, listAll(ctx, s.Store, storage.KPlugin, storage.GlobalProject, nil, &out)
}

// usablePlugin loads a plugin for a run: approved, not revoked, of the expected kind, allowed
// for the project, and (when pin is set) pinned to that artifact digest.
func (s *Service) usablePlugin(ctx context.Context, id, kind, project, pin string) (domain.PluginManifest, error) {
	m, err := s.getPlugin(ctx, id)
	if err != nil {
		return m, &Error{Code: CodeApprovalRequired, Status: 403, Message: "plugin " + id + " is not registered"}
	}
	switch {
	case m.Revoked:
		return m, Denied("plugin %s is revoked", id)
	case !m.Approved || m.ConformanceDigest == "":
		return m, &Error{Code: CodeApprovalRequired, Status: 403, Message: "plugin " + id + " is not approved"}
	case m.Kind != kind:
		return m, Denied("plugin %s is a %s plugin, not %s", id, m.Kind, kind)
	case pin != "" && m.Digest != pin:
		return m, Denied("plugin %s digest %s does not match the pinned digest %s", id, m.Digest, pin)
	case project != "" && len(m.Projects) > 0 && !slices.Contains(m.Projects, project):
		return m, Denied("plugin %s is not enabled for this project", id)
	}
	if s.Plugins == nil {
		return m, errf(CodeUnsupported, 400, "plugin execution is not configured (set SF_PLUGIN_DIR)")
	}
	return m, nil
}

// LabPlugin resolves the approved lab-adapter plugin implementing an action adapter for a
// project (used by the plugin-lab@1 lab profile): approval, revocation, conformance and the
// manifest's project restriction are checked.
func (s *Service) LabPlugin(ctx context.Context, project, adapter string) (domain.PluginManifest, error) {
	all, err := s.LabPlugins(ctx)
	if err != nil {
		return domain.PluginManifest{}, err
	}
	for _, m := range all {
		if slices.Contains(m.Actions, adapter) {
			if project == "" {
				return domain.PluginManifest{}, Denied("lab-adapter plugins run only for a project")
			}
			return s.usablePlugin(ctx, plugins.ID(m), plugins.KindLabAdapter, project, "")
		}
	}
	return domain.PluginManifest{}, storage.ErrNotFound
}

// LabPlugins lists the approved, unrevoked lab-adapter plugins (the plugin-lab@1 handshake
// describes their actions).
func (s *Service) LabPlugins(ctx context.Context) ([]domain.PluginManifest, error) {
	var all []domain.PluginManifest
	if err := listAll(ctx, s.Store, storage.KPlugin, storage.GlobalProject, map[string]any{"kind": plugins.KindLabAdapter, "approved": true}, &all); err != nil {
		return nil, err
	}
	out := all[:0]
	for _, m := range all {
		if !m.Revoked {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return plugins.ID(out[i]) < plugins.ID(out[j]) })
	return out, nil
}

// applyTransform maps a page's raw records through the source's approved transform plugin.
// Records of entity types the plugin declares are replaced by their canonical fields (the
// host keeps provenance: offsets, event ids, times); records the plugin rejects are returned
// as rejects (quarantined by the caller). Any plugin failure fails the page closed.
func (s *Service) applyTransform(ctx context.Context, project string, src domain.Source, recs []sources.RawRecord) ([]sources.RawRecord, []transformReject, error) {
	t := src.Spec.Transform
	m, err := s.usablePlugin(ctx, t.Plugin, plugins.KindTransform, project, t.Digest)
	if err != nil {
		return nil, nil, err
	}
	canonical := transformFields(src.Spec)
	byType := map[string][]int{}
	var order []string
	for i, r := range recs {
		if !slices.Contains(m.EntityTypes, r.EntityType) {
			continue
		}
		if _, ok := byType[r.EntityType]; !ok {
			order = append(order, r.EntityType)
		}
		byType[r.EntityType] = append(byType[r.EntityType], i)
	}
	out := slices.Clone(recs)
	drop := map[int]bool{}
	var rejects []transformReject
	for _, et := range order {
		in := plugins.TransformInput{Source: src.Spec.SourceID, EntityType: et, CanonicalFields: canonical}
		for _, i := range byType[et] {
			in.Records = append(in.Records, plugins.TransformRecord{Index: i, Fields: recs[i].Fields})
		}
		start := time.Now()
		res, err := s.Plugins.Transform(ctx, m, in)
		if err != nil {
			s.audit(ctx, project, "plugin.transform_error", src.ID, map[string]string{"plugin": t.Plugin, "entity_type": et, "code": AsError(pluginError(err)).Code})
			return nil, nil, pluginError(err)
		}
		for _, r := range res.Records {
			fields := map[string]*string{}
			for k, v := range r.Fields {
				fields[engineFieldName(src.Spec, k)] = v
			}
			out[r.Index].Fields = fields
		}
		for _, r := range res.Rejects {
			drop[r.Index] = true
			rejects = append(rejects, transformReject{Index: r.Index, Reason: r.Reason, RawDigest: hashJSON(recs[r.Index])})
		}
		s.audit(ctx, project, "plugin.transform", src.ID, map[string]any{"plugin": t.Plugin, "digest": m.Digest, "entity_type": et, "records": len(in.Records), "rejected": len(res.Rejects), "ms": time.Since(start).Milliseconds()})
	}
	kept := out[:0]
	for i, r := range out {
		if !drop[i] {
			kept = append(kept, r)
		}
	}
	return kept, rejects, nil
}

type transformReject struct {
	Index     int
	Reason    string
	RawDigest string
}

// transformFields lists the canonical field names a transform may output for a source.
func transformFields(spec domain.SourceSpec) []string {
	set := map[string]bool{}
	for n := range spec.Fields {
		set[n] = true
	}
	for _, n := range []string{spec.Time.EventTimeField, spec.EventID.Field, spec.EventID.OffsetField} {
		if n != "" {
			set[n] = true
		}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// engineFieldName is the raw name the normalizer reads a canonical field from.
func engineFieldName(spec domain.SourceSpec, canonical string) string {
	if f, ok := spec.Fields[canonical]; ok && f.Source != "" {
		return f.Source
	}
	return canonical
}
