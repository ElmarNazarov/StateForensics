// Command stateforensics-labsvc runs the isolated fixture lab service for profile
// compose-demo@1. It holds only synthetic lab state, records outbound effects as mocks and
// has no route to any production system.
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
	slog.Info("lab fixture listening", "addr", addr, "profile", lab.Profile)
	srv := &http.Server{Addr: addr, Handler: lab.NewFixture(), ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}
