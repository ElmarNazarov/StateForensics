package service_test

import (
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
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
