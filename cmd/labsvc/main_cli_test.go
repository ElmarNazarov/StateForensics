package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The lab service refuses an unknown fixture and a short (or missing) per-trial secret, and
// otherwise serves the selected fixture on SF_LAB_LISTEN; unsigned calls are refused.
func TestCLILabsvcServerConfig(t *testing.T) {
	t.Setenv("SF_LAB_LISTEN", "")
	t.Setenv("SF_LAB_FIXTURE", "no-such-fixture@9")
	t.Setenv("SF_LAB_SECRET", "0123456789abcdef")
	if _, err := newServer(); err == nil || !strings.Contains(err.Error(), "unknown lab fixture") {
		t.Fatalf("unknown fixture: %v", err)
	}
	t.Setenv("SF_LAB_FIXTURE", "")
	t.Setenv("SF_LAB_SECRET", "short")
	if _, err := newServer(); err == nil || !strings.Contains(err.Error(), "SF_LAB_SECRET") {
		t.Fatalf("short secret: %v", err)
	}
	t.Setenv("SF_LAB_SECRET", "0123456789abcdef")
	srv, err := newServer()
	if err != nil {
		t.Fatal(err)
	}
	if srv.Addr != "127.0.0.1:8099" || srv.ReadHeaderTimeout == 0 {
		t.Fatalf("default server: addr %q timeout %v", srv.Addr, srv.ReadHeaderTimeout)
	}
	ts := httptest.NewServer(srv.Handler)
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/v1/lab/profile")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "compose-demo@1") || !strings.Contains(string(b), "isolated") {
		t.Fatalf("profile: %d %s", resp.StatusCode, b)
	}
	resp, err = http.Post(ts.URL+"/v1/lab/run1/reset", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unsigned lab call: %d, want 401", resp.StatusCode)
	}
	t.Setenv("SF_LAB_LISTEN", "127.0.0.1:18099")
	t.Setenv("SF_LAB_FIXTURE", "shipping-demo@1")
	if srv, err := newServer(); err != nil || srv.Addr != "127.0.0.1:18099" {
		t.Fatalf("configured server: %v %v", srv, err)
	}
}
