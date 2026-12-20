package service_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func webhookSpec(ref string) domain.SourceSpec {
	return domain.SourceSpec{SourceID: "shop", Adapter: "webhook-v1", SchemaVersion: "v1", SecretRef: ref, Scope: domain.SourceScope{EntityType: "order"},
		Keys: map[string][]string{"order": {"order_id"}}, Fields: map[string]domain.FieldDef{"order_id": {Type: "id"}}, EventID: domain.EventIDSpec{Field: "event_id"}}
}

// Source specs may only reference SF_SECRET_* environment variables.
func TestValidateSpecRejectsPlatformEnvSecret(t *testing.T) {
	for _, ref := range []string{"env://SF_DATABASE_URL", "env://SF_S3_SECRET_KEY", "env://OPENAI_API_KEY"} {
		if errs := service.ValidateSpec(webhookSpec(ref)); errs["secretRef"] == "" {
			t.Errorf("%s must be rejected", ref)
		}
	}
	if errs := service.ValidateSpec(webhookSpec("env://SF_SECRET_SHOP_WH")); errs["secretRef"] != "" {
		t.Fatalf("SF_SECRET_* must be accepted: %v", errs)
	}
}

// A source spec in a project may only name that project's env secrets.
func TestValidateSpecScopesEnvSecretToProject(t *testing.T) {
	spec := webhookSpec("env://SF_SECRET_TEAM_A_DSN")
	spec.Project = "prj_b"
	if errs := service.ValidateSpec(spec); errs["secretRef"] == "" {
		t.Fatal("another project's env secret must be rejected")
	}
	spec.SecretRef = "env://SF_SECRET_PRJ_B__WH"
	if errs := service.ValidateSpec(spec); errs["secretRef"] != "" {
		t.Fatalf("own project env secret must be accepted: %v", errs)
	}
}

// Validation names the project-scoped form for a secretRef in an unsupported form.
func TestValidateSpecNamesNewSecretRefForm(t *testing.T) {
	for ref, want := range map[string]string{
		"env://ONEC_TOKEN":           "env://SF_SECRET_PRJ_01ABC__ONEC_TOKEN",
		"env://SF_SECRET_ONEC_TOKEN": "env://SF_SECRET_PRJ_01ABC__ONEC_TOKEN",
		"file:///etc/sf/erp.dsn":     "file://erp.dsn",
	} {
		spec := webhookSpec(ref)
		spec.Project = "prj_01abc"
		if msg := service.ValidateSpec(spec)["secretRef"]; !strings.Contains(msg, want) {
			t.Errorf("%s: %q must name %s", ref, msg, want)
		}
	}
}

// Following the CreateSource advice for an unsupported env:// ref must be accepted, not refused a
// second time by the project scope.
func TestCreateSourceLegacyEnvAdviceIsAccepted(t *testing.T) {
	svc := newSvc(t)
	ctx := as("alice")
	p := m(svc.CreateProject(ctx, service.CreateProject{Name: "advice"}))
	scoped := "env://" + sources.ProjectSecretEnvPrefix(p.ID) + "ONEC_TOKEN"
	for _, legacy := range []string{"env://ONEC_TOKEN", "env://SF_SECRET_ONEC_TOKEN"} {
		_, err := svc.CreateSource(ctx, p.ID, webhookSpec(legacy))
		var se *service.Error
		if !errors.As(err, &se) || !strings.Contains(se.Fields["secretRef"], scoped) {
			t.Fatalf("%s: error %v must name %s", legacy, err, scoped)
		}
	}
	m(svc.CreateSource(ctx, p.ID, webhookSpec(scoped)))
}

// A stored source keeps its secretRef even when that form is no longer accepted; doctor lists
// the ones that do not resolve, with the form to use.
func TestDoctorListsSourcesWithLegacySecretRefs(t *testing.T) {
	svc := newSvc(t)
	ctx := as("alice")
	p := m(svc.CreateProject(ctx, service.CreateProject{Name: "legacy"}))
	src := m(svc.CreateSource(ctx, p.ID, webhookSpec("env://"+sources.ProjectSecretEnvPrefix(p.ID)+"SHOP_WH")))
	check := func() service.DoctorCheck {
		for _, c := range svc.Doctor(ctx) {
			if c.Name == "source-secrets" {
				return c
			}
		}
		t.Fatal("doctor has no source-secrets check")
		return service.DoctorCheck{}
	}
	if c := check(); !c.OK {
		t.Fatalf("current-form refs must pass: %+v", c)
	}
	var s domain.Source
	if err := svc.Store.Update(ctx, storage.KSource, p.ID, src.ID, &s, func() error { s.Spec.SecretRef = "env://WEBHOOK_SECRET"; return nil }); err != nil {
		t.Fatal(err)
	}
	scoped := "env://" + sources.ProjectSecretEnvPrefix(p.ID) + "WEBHOOK_SECRET"
	c := check()
	if c.OK || !strings.Contains(c.Detail, "shop") || !strings.Contains(c.Detail, scoped) {
		t.Fatalf("legacy ref must fail doctor and name the new form %s: %+v", scoped, c)
	}
	// An unscoped SF_SECRET_* name does not resolve inside a project: doctor must list it
	// too.
	if err := svc.Store.Update(ctx, storage.KSource, p.ID, src.ID, &s, func() error { s.Spec.SecretRef = "env://SF_SECRET_SHOP_WH"; return nil }); err != nil {
		t.Fatal(err)
	}
	c = check()
	if want := "env://" + sources.ProjectSecretEnvPrefix(p.ID) + "SHOP_WH"; c.OK || !strings.Contains(c.Detail, "shop") || !strings.Contains(c.Detail, want) {
		t.Fatalf("unscoped SF_SECRET_* ref must fail doctor and name %s: %+v", want, c)
	}
	if strings.Contains(c.Detail, "whsec") {
		t.Fatal("doctor must never print secret values")
	}
}
