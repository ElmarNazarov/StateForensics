package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestHTTPRefusesNonLoopbackWithoutTLS(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.10:0", "example.test:0"} {
		err := serveHTTP(context.Background(), addr, "", "", http.NotFoundHandler())
		if err == nil || !strings.Contains(err.Error(), "requires -tls-cert") {
			t.Errorf("%s: err = %v, want TLS refusal", addr, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // loopback is allowed; a cancelled context shuts it down immediately
	done := make(chan error, 1)
	go func() { done <- serveHTTP(ctx, "127.0.0.1:0", "", "", http.NotFoundHandler()) }()
	if err := <-done; err != nil {
		t.Fatalf("loopback: %v", err)
	}
}
