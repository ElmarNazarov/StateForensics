package api_test

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// webServer serves files as the exported web UI (SF_WEB_DIR) next to the API.
func webServer(t *testing.T, files map[string]string) (base, web string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	// Close the store before TempDir's cleanup: Windows cannot delete its open LOCK file.
	t.Cleanup(func() { _ = st.Close() })
	web = filepath.Join(dir, "web")
	for name, body := range files {
		p := filepath.Join(web, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir})
	srv := api.New(svc)
	srv.WebDir = web
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs.URL, web
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return "'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'"
}

// directive returns the source list of one CSP directive (nil when absent).
func directive(csp, name string) []string {
	for _, d := range strings.Split(csp, ";") {
		f := strings.Fields(d)
		if len(f) > 0 && f[0] == name {
			return f[1:]
		}
	}
	return nil
}

func get(t *testing.T, url string) *http.Response {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp
}

// SF-NFR-20 / SF-FR-33 (§17.1): the web UI runs without 'unsafe-inline' scripts. Each HTML
// page of the static export allows exactly its own inline scripts by SHA-256 hash; API and
// other non-HTML responses get a policy that allows no script or inline content at all.
func TestWebCSPAllowsOnlyThePagesOwnInlineScripts(t *testing.T) {
	indexA := "self.__next_f=self.__next_f||[];"
	indexB := "self.__next_f.push([1,\"a > b\"])\n"
	pageA := "self.__next_f.push([0])"
	base, _ := webServer(t, map[string]string{
		"index.html": `<!DOCTYPE html><html><head><script src="/_next/static/chunks/main.js" async=""></script>` +
			"<SCRIPT>" + indexA + `</SCRIPT></head><body><div title="a > b">x</div><script id="x">` + indexB + "</script ></body></html>",
		"sources.html":  "<!DOCTYPE html><html><body><script>" + pageA + `</script><script type="module" src="/a.js"></script></body></html>`,
		"plain.html":    "<!DOCTYPE html><html><body><p>no scripts</p></body></html>",
		"_next/app.js":  "console.log(1)",
		"_next/app.css": "body{}",
	})

	check := func(path string, want []string) {
		t.Helper()
		resp := get(t, base+path)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
		csp := resp.Header.Get("Content-Security-Policy")
		script := directive(csp, "script-src")
		if len(script) == 0 || script[0] != "'self'" {
			t.Fatalf("%s: script-src must start with 'self': %q", path, csp)
		}
		if slices.Contains(script, "'unsafe-inline'") || slices.Contains(script, "'unsafe-eval'") || slices.Contains(directive(csp, "default-src"), "'unsafe-inline'") {
			t.Fatalf("%s: unsafe script source in %q", path, csp)
		}
		if style := directive(csp, "style-src"); !slices.Equal(style, []string{"'self'"}) {
			t.Fatalf("%s: style-src must be 'self' only: %q", path, csp)
		}
		got := slices.Clone(script[1:])
		slices.Sort(got)
		w := slices.Clone(want)
		slices.Sort(w)
		if !slices.Equal(got, w) {
			t.Fatalf("%s: script-src hashes %v, want exactly %v (csp %q)", path, got, w, csp)
		}
		for _, d := range []string{"frame-ancestors 'none'", "object-src 'none'", "base-uri 'none'"} {
			if !strings.Contains(csp, d) {
				t.Fatalf("%s: missing %s: %q", path, d, csp)
			}
		}
	}
	check("/", []string{sha(indexA), sha(indexB)})
	check("/sources", []string{sha(pageA)})
	check("/sources.html", []string{sha(pageA)})
	check("/plain", nil)
	// The SPA fallback serves index.html, so it carries index.html's hashes.
	check("/no/such/page", []string{sha(indexA), sha(indexB)})

	strict := func(path string, status int) {
		t.Helper()
		resp := get(t, base+path)
		if resp.StatusCode != status {
			t.Fatalf("%s: status %d, want %d", path, resp.StatusCode, status)
		}
		csp := resp.Header.Get("Content-Security-Policy")
		def := directive(csp, "default-src")
		if len(def) != 1 || def[0] != "'none'" || strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "sha256-") || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Fatalf("%s: non-HTML responses need a strict policy, got %q", path, csp)
		}
	}
	strict("/_next/app.js", 200)
	strict("/_next/app.css", 200)
	strict("/healthz", 200)
	strict("/v1/projects", 401)
	strict("/v1/no-such-route", 401)
}

// A rebuilt page is re-hashed: the cache is keyed by the file's size and modification time.
func TestWebCSPFollowsARebuiltPage(t *testing.T) {
	base, web := webServer(t, map[string]string{"index.html": "<script>one()</script>"})
	if got := directive(get(t, base+"/").Header.Get("Content-Security-Policy"), "script-src"); !slices.Equal(got, []string{"'self'", sha("one()")}) {
		t.Fatalf("first build: %v", got)
	}
	if err := os.WriteFile(filepath.Join(web, "index.html"), []byte("<script>second()</script>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := directive(get(t, base+"/").Header.Get("Content-Security-Policy"), "script-src"); !slices.Equal(got, []string{"'self'", sha("second()")}) {
		t.Fatalf("rebuilt page must be re-hashed: %v", got)
	}
}
