package service_test

import (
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

// a source spec in a project may only name that project's env secrets.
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

// Validation names the new form for a pre-upgrade secretRef.
func TestValidateSpecNamesNewSecretRefForm(t *testing.T) {
	for ref, want := range map[string]string{"env://ONEC_TOKEN": "env://SF_SECRET_ONEC_TOKEN", "file:///etc/sf/erp.dsn": "file://erp.dsn"} {
		if msg := service.ValidateSpec(webhookSpec(ref))["secretRef"]; !strings.Contains(msg, want) {
			t.Errorf("%s: %q must name %s", ref, msg, want)
		}
	}
}

// Sources approved before the upgrade keep their stored secretRef; doctor lists the ones that
// no longer resolve, with the form to migrate to.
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
	c := check()
	if c.OK || !strings.Contains(c.Detail, "shop") || !strings.Contains(c.Detail, "env://SF_SECRET_WEBHOOK_SECRET") {
		t.Fatalf("legacy ref must fail doctor and name the new form: %+v", c)
	}
	if strings.Contains(c.Detail, "whsec") {
		t.Fatal("doctor must never print secret values")
	}
}
