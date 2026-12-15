package sources

import (
	"strings"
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

// After the secretRef hardening, refs stored or documented before the upgrade must fail with
// an error that names the form that works now, not a bare "not allowed". Env secrets
// are scoped per project, so the advice names this project's SF_SECRET_<PROJECT>__ variable
//: following it must make the reference resolve.
func TestLegacySecretRefsNameTheNewForm(t *testing.T) {
	t.Setenv("ERP_DSN", "postgres://ro@db/erp")
	t.Setenv("SF_SECRET_ERP_DSN", "postgres://ro@db/erp")
	const prj = "prj_01abc"
	cases := map[string][]string{
		"env://ERP_DSN":              {"env://SF_SECRET_PRJ_01ABC__ERP_DSN", "SF_SECRET_PRJ_01ABC__ERP_DSN="},
		"env://onec-token":           {"env://SF_SECRET_PRJ_01ABC__ONEC_TOKEN"},
		"env://SF_DATABASE_URL":      {"platform configuration", "SF_SECRET_PRJ_01ABC__<NAME>"},
		"env://SF_SECRET_ERP_DSN":    {"env://SF_SECRET_PRJ_01ABC__ERP_DSN", "SF_SECRET_PRJ_01ABC__ERP_DSN="},
		"env://SF_SECRET_PRJ_B__DSN": {"env://SF_SECRET_PRJ_01ABC__DSN", "another project"},
		"file:///run/erp.dsn":        {"secrets/<project-id>/", "file://erp.dsn"},
		"file://../erp.dsn":          {"secrets/<project-id>/", "file://erp.dsn"},
	}
	for ref, want := range cases {
		msg := SecretRefProblemFor(prj, ref)
		_, err := (EnvSecrets{FileRoot: t.TempDir(), Project: prj, Scoped: true}).Resolve(ref)
		if err == nil {
			t.Fatalf("%s must not resolve", ref)
		}
		for _, w := range want {
			if !strings.Contains(msg, w) || !strings.Contains(err.Error(), w) {
				t.Errorf("%s: problem %q / error %q must mention %q", ref, msg, err, w)
			}
		}
		if strings.Contains(msg, "secretRef env://SF_SECRET_ERP_DSN") || strings.Contains(msg, "set SF_SECRET_ERP_DSN=") {
			t.Errorf("%s: advice %q names the unscoped form", ref, msg)
		}
	}
	// Following the advice works.
	t.Setenv("SF_SECRET_PRJ_01ABC__ERP_DSN", "postgres://ro@db/erp")
	if v, err := (EnvSecrets{Project: prj, Scoped: true}).Resolve("env://SF_SECRET_PRJ_01ABC__ERP_DSN"); err != nil || v == "" {
		t.Fatalf("advised name must resolve: %q %v", v, err)
	}
	// Without a project the advice keeps the generic per-project placeholder, never the
	// unscoped SF_SECRET_<NAME>.
	for ref, w := range map[string]string{"env://ERP_DSN": "SF_SECRET_<PROJECT>__ERP_DSN", "env://SF_DATABASE_URL": "SF_SECRET_<PROJECT>__<NAME>"} {
		if msg := SecretRefProblem(ref); !strings.Contains(msg, w) {
			t.Errorf("%s: %q must mention %q", ref, msg, w)
		}
	}
	for _, ok := range []string{"", "env://SF_SECRET_PRJ_01ABC__ERP_DSN", "file://erp.dsn", "file://onec/token", "vault://kv/erp"} {
		if p := SecretRefProblemFor(prj, ok); p != "" {
			t.Errorf("%s is the current form, got %q", ok, p)
		}
	}
	// A file:// secret that is missing (for example still in the old import root) says where
	// file secrets live now.
	_, err := (EnvSecrets{FileRoot: t.TempDir()}).Resolve("file://erp.dsn")
	if err == nil || !strings.Contains(err.Error(), "secrets/<project-id>/") {
		t.Fatalf("missing file secret must name the secrets directory, got %v", err)
	}
}
