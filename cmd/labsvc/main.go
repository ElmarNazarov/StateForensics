// Command stateforensics-labsvc runs the isolated fixture lab service for one lab profile
// (SF_LAB_FIXTURE: compose-demo@1 by default, or shipping-demo@1). It holds only synthetic
// tokenized lab state, records outbound effects as mocks, has no route to any production
// system, and accepts only calls signed per trial with SF_LAB_SECRET (shared with the
// control plane's runner).
package main

import (
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/stateforensics/stateforensics/internal/lab"
)

func main() {
	addr := os.Getenv("SF_LAB_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:8099"
	}
	name := os.Getenv("SF_LAB_FIXTURE")
	if name == "" {
		name = lab.Profile
	}
	mk, ok := lab.Fixtures()[name]
	if !ok {
		slog.Error("unknown lab fixture", "fixture", name)
		os.Exit(2)
	}
	secret := os.Getenv("SF_LAB_SECRET")
	if len(secret) < 16 {
		slog.Error("SF_LAB_SECRET (at least 16 bytes) is required: lab calls are authenticated per trial")
		os.Exit(2)
	}
	p := mk()
	slog.Info("lab fixture listening", "addr", addr, "profile", p.Name, "fixture_version", p.FixtureVersion)
	srv := &http.Server{Addr: addr, Handler: lab.NewFixture(p, []byte(secret)), ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}
