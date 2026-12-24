// Command stateforensics-labsvc runs the isolated fixture lab service for one lab profile
// (SF_LAB_FIXTURE: compose-demo@1 by default, or shipping-demo@1). It holds only synthetic
// tokenized lab state, records outbound effects as mocks, has no route to any production
// system, and accepts only calls signed per trial with SF_LAB_SECRET (shared with the
// control plane's runner).
package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/stateforensics/stateforensics/internal/lab"
)

func main() {
	srv, err := newServer()
	if err != nil {
		slog.Error(err.Error())
		os.Exit(2)
	}
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// newServer configures the fixture lab server from the environment.
func newServer() (*http.Server, error) {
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
		return nil, fmt.Errorf("unknown lab fixture %q", name)
	}
	secret := os.Getenv("SF_LAB_SECRET")
	if len(secret) < 16 {
		return nil, errors.New("SF_LAB_SECRET (at least 16 bytes) is required: lab calls are authenticated per trial")
	}
	p := mk()
	slog.Info("lab fixture listening", "addr", addr, "profile", p.Name, "fixture_version", p.FixtureVersion)
	return &http.Server{Addr: addr, Handler: lab.NewFixture(p, []byte(secret)), ReadHeaderTimeout: 5 * time.Second}, nil
}
