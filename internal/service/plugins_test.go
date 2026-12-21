package service_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/plugins"
	"github.com/stateforensics/stateforensics/internal/plugins/plugintest"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func asAdmin(subject string) context.Context {
	return auth.With(context.Background(), &auth.Principal{Subject: subject, Kind: "user", Admin: true})
}

// installTransform builds the sample transform plugin into a fresh plugin directory wired to
// the service and returns its manifest.
func installTransform(t *testing.T, svc *service.Service) domain.PluginManifest {
	t.Helper()
	dir := t.TempDir()
	svc.Plugins = &plugins.Host{Dir: dir, Runner: plugintest.Runner}
	return plugintest.Install(t, dir, plugintest.TransformID, plugintest.Build(t, plugintest.TransformID), []byte(plugintest.TransformFixtures))
}

// The plugin registry: registration is admin-only and pins the installed artifact; name@version
// is immutable; approval needs the digest of a passing contract-suite run of that artifact,
// by an administrator other than the registrant; revocation stops every later use.
func TestPluginRegistryAndApprovalWorkflow(t *testing.T) {
	svc, _ := newLiteSvc(t)
	m := installTransform(t, svc)
	root, other := asAdmin("admin-a"), asAdmin("admin-b")

	if _, err := svc.RegisterPlugin(as("alice"), m); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin registration: %v", err)
	}
	wrong := m
	wrong.Digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := svc.RegisterPlugin(root, wrong); code(err) != service.CodePolicyDenied {
		t.Fatalf("digest of another artifact: %v", err)
	}
	withCap := m
	withCap.Capabilities = []string{"network:example.test:443"}
	if _, err := svc.RegisterPlugin(root, withCap); code(err) != service.CodePolicyDenied {
		t.Fatalf("capability must not be grantable: %v", err)
	}
	reg := m
	reg.Approved, reg.ApprovedBy, reg.ConformanceDigest = true, "admin-a", "sha256:forged"
	got, err := svc.RegisterPlugin(root, reg)
	if err != nil {
		t.Fatal(err)
	}
	if got.Approved || got.ConformanceDigest != "" || got.RegisteredBy != "admin-a" {
		t.Fatalf("server-set fields must be ignored on input: %+v", got)
	}
	if _, err := svc.RegisterPlugin(root, m); code(err) != service.CodeConflict {
		t.Fatalf("name@version must be immutable: %v", err)
	}
	id := plugins.ID(m)

	if _, err := svc.ApprovePlugin(other, id, "sha256:0000000000000000000000000000000000000000000000000000000000000000"); code(err) != service.CodeApprovalRequired {
		t.Fatalf("approval without a conformance run: %v", err)
	}
	run, err := svc.RunPluginConformance(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if !run.Passed || run.Runner != "wasm" {
		t.Fatalf("conformance: %+v", run)
	}
	if runs := m2(svc.ListPluginConformance(root, id)); len(runs) != 1 || runs[0].Digest != run.Digest {
		t.Fatalf("stored runs: %+v", runs)
	}
	if _, err := svc.ApprovePlugin(root, id, run.Digest); code(err) != service.CodePolicyDenied {
		t.Fatalf("registrant must not approve: %v", err)
	}
	if _, err := svc.ApprovePlugin(as("alice"), id, run.Digest); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin approval: %v", err)
	}
	ap, err := svc.ApprovePlugin(other, id, run.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if !ap.Approved || ap.ApprovedBy != "admin-b" || ap.ConformanceDigest != run.Digest {
		t.Fatalf("approved: %+v", ap)
	}

	// A tampered stored run (passed flipped without the suite) is not accepted.
	bad := run
	bad.ID, bad.Passed = "pcf_forged", true
	bad.Cases = nil
	if err := svc.Store.Put(context.Background(), storage.KPluginConformance, storage.GlobalProject, bad.ID, bad); err != nil {
		t.Fatal(err)
	}
	m3 := m
	m3.Version = "1.0.1"
	_ = os.MkdirAll(filepath.Join(svc.Plugins.Dir, m.Name, "1.0.1"), 0o755)
	b, _ := os.ReadFile(filepath.Join(svc.Plugins.Dir, m.Name, m.Version, "plugin.wasm"))
	_ = os.WriteFile(filepath.Join(svc.Plugins.Dir, m.Name, "1.0.1", "plugin.wasm"), b, 0o644)
	if _, err := svc.RegisterPlugin(root, m3); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApprovePlugin(other, plugins.ID(m3), run.Digest); code(err) != service.CodeApprovalRequired {
		t.Fatalf("a run of another version must not approve this one: %v", err)
	}

	if _, err := svc.RevokePlugin(as("alice"), id); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin revoke: %v", err)
	}
	rv, err := svc.RevokePlugin(other, id)
	if err != nil || !rv.Revoked || rv.Approved {
		t.Fatalf("revoke: %+v %v", rv, err)
	}
	if _, err := svc.ApprovePlugin(other, id, run.Digest); code(err) != service.CodeConflict {
		t.Fatalf("approving a revoked plugin: %v", err)
	}
	if _, err := svc.RunPluginConformance(root, id); code(err) != service.CodeConflict {
		t.Fatalf("conformance of a revoked plugin: %v", err)
	}
	audit := m2(svc.Store.ListAudit(context.Background(), storage.GlobalProject, 0, 0))
	seen := map[string]bool{}
	for _, e := range audit {
		seen[e.Action] = true
	}
	for _, a := range []string{"plugin.register", "plugin.conformance", "plugin.approve", "plugin.revoke"} {
		if !seen[a] {
			t.Errorf("audit misses %s", a)
		}
	}
}

func m2[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// An approved transform plugin maps a source's raw records inside the sandbox during ingest;
// records it rejects are quarantined; once the plugin is revoked, ingest fails closed.
func TestIngestAppliesApprovedTransformPlugin(t *testing.T) {
	erp := "ORDER_NO,Line,QTY,Status,updated_at\n10482,1,10,APPROVED,2026-12-19T10:00:00Z\n,2,3,APPROVED,2026-12-19T10:00:00Z\n"
	w := setup(t, erp, "")
	m := installTransform(t, w.svc)
	root, other := asAdmin("admin-a"), asAdmin("admin-b")
	m2(w.svc.RegisterPlugin(root, m))
	run := m2(w.svc.RunPluginConformance(root, plugins.ID(m)))
	m2(w.svc.ApprovePlugin(other, plugins.ID(m), run.Digest))

	spec := erpSpec()
	spec.SourceID = "erp-mapped"
	spec.Transform = &domain.SourceTransform{Plugin: plugins.ID(m), Digest: m.Digest}
	src := m2(w.svc.CreateSource(w.alice, w.project, spec))
	approveSrc(t, w.svc, w.alice, w.project, src.ID)
	res, err := w.svc.Ingest(w.alice, w.project, src.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Batch.Accepted != 1 || res.Batch.Quarantined != 1 {
		t.Fatalf("batch: %+v", res.Batch)
	}
	var qs []domain.QuarantineRecord
	if _, err := w.svc.Store.List(context.Background(), storage.KQuarantine, w.project, storage.ListQuery{Limit: 100}, &qs); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, q := range qs {
		if q.SourceID == src.ID && q.Reason == "transform_rejected" {
			found = true
		}
	}
	if !found {
		t.Fatalf("rejected record not quarantined: %+v", qs)
	}

	// A pinned digest that differs from the approved artifact is refused.
	spec2 := spec
	spec2.SourceID = "erp-mispinned"
	spec2.Transform = &domain.SourceTransform{Plugin: plugins.ID(m), Digest: "sha256:1111111111111111111111111111111111111111111111111111111111111111"}
	src2 := m2(w.svc.CreateSource(w.alice, w.project, spec2))
	m2(w.svc.ApproveSource(as(sourceApprover), w.project, src2.ID))
	if _, err := w.svc.Ingest(w.alice, w.project, src2.ID, 0); code(err) != service.CodePolicyDenied {
		t.Fatalf("mispinned transform: %v", err)
	}

	m2(w.svc.RevokePlugin(other, plugins.ID(m)))
	put(t, w.dir, "erp_order_lines.csv", erp+"10483,1,5,APPROVED,2026-12-19T11:00:00Z\n")
	if _, err := w.svc.Ingest(w.alice, w.project, src.ID, 0); code(err) != service.CodePolicyDenied {
		t.Fatalf("ingest through a revoked plugin must fail closed: %v", err)
	}
}
