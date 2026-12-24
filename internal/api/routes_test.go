package api_test

import (
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"sigs.k8s.io/yaml"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func routes(t *testing.T) []string {
	st, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := api.New(service.New(st, cas.FS{Root: t.TempDir()}, engine.New(), service.Config{DataDir: t.TempDir()})).Handler()
	var out []string
	_ = chi.Walk(h.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		route = strings.TrimSuffix(strings.ReplaceAll(route, "/*", ""), "/")
		if route == "" {
			route = "/"
		}
		out = append(out, strings.ToLower(method)+" "+route)
		return nil
	})
	sort.Strings(out)
	return out
}

// TestOpenAPICoversEveryRoute keeps api/openapi.yaml and the router in sync (contract gate).
func TestOpenAPICoversEveryRoute(t *testing.T) {
	if os.Getenv("SF_PRINT_ROUTES") != "" {
		for _, r := range routes(t) {
			t.Log(r)
		}
	}
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	spec := map[string]bool{}
	for p, ops := range doc.Paths {
		for m := range ops {
			spec[m+" "+p] = true
		}
	}
	var missing []string
	for _, r := range routes(t) {
		if strings.HasSuffix(r, " /metrics") || strings.HasPrefix(r, "get /readyz") || strings.HasPrefix(r, "get /healthz") {
			continue
		}
		if !spec[r] {
			missing = append(missing, r)
		}
		delete(spec, r)
	}
	for k := range spec {
		if regexp.MustCompile(`^(get|post|put|delete|patch) `).MatchString(k) && !strings.Contains(k, "/healthz") {
			missing = append(missing, "documented but not routed: "+k)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("openapi drift:\n%s", strings.Join(missing, "\n"))
	}
	if strings.Contains(string(raw), "/execute") {
		t.Fatal("no live-execution endpoint may be documented")
	}
}
