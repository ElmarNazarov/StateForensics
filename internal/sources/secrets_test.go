package sources

import (
	"testing"
)

// env:// resolves only SF_SECRET_* variables; platform configuration is never a source secret
//.
func TestEnvSecretsOnlyAllowlistedPrefix(t *testing.T) {
	t.Setenv("SF_DATABASE_URL", "postgres://platform:pw@db/meta")
	t.Setenv("SF_SECRET_TEST_OK", "ok-value")
	for _, ref := range []string{"env://SF_DATABASE_URL", "env://OPENAI_API_KEY", "env://PATH"} {
		if _, err := (EnvSecrets{}).Resolve(ref); err == nil {
			t.Errorf("%s must not resolve", ref)
		}
	}
	if v, err := (EnvSecrets{}).Resolve("env://SF_SECRET_TEST_OK"); err != nil || v != "ok-value" {
		t.Fatalf("SF_SECRET_* must resolve: %q %v", v, err)
	}
}

// inside the service, env:// is scoped per project. A project can only
// name SF_SECRET_<PROJECT>__* variables, never another project's or a shared one.
func TestEnvSecretsScopedToProject(t *testing.T) {
	t.Setenv("SF_SECRET_PRJ_A__DSN", "postgres://a")
	t.Setenv("SF_SECRET_TEAM_A_DSN", "postgres://shared")
	a := EnvSecrets{Project: "prj_a", Scoped: true}
	b := EnvSecrets{Project: "prj_b", Scoped: true}
	if ProjectSecretEnvPrefix("prj_a") != "SF_SECRET_PRJ_A__" {
		t.Fatalf("prefix %q", ProjectSecretEnvPrefix("prj_a"))
	}
	if v, err := a.Resolve("env://SF_SECRET_PRJ_A__DSN"); err != nil || v != "postgres://a" {
		t.Fatalf("own secret must resolve: %q %v", v, err)
	}
	for _, ref := range []string{"env://SF_SECRET_PRJ_A__DSN", "env://SF_SECRET_TEAM_A_DSN"} {
		if _, err := b.Resolve(ref); err == nil {
			t.Errorf("project b resolved %s", ref)
		}
	}
	if _, err := (EnvSecrets{Scoped: true}).Resolve("env://SF_SECRET_PRJ_A__DSN"); err == nil {
		t.Error("scoped resolver without a project must refuse env://")
	}
}
