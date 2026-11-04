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
