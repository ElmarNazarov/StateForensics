package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
)

// listenConfig says how the API listener is protected (SF-NFR-13, §17.2). Tokens, session
// cookies and evidence must never cross a network in clear, so a plaintext listener is
// accepted only on a loopback address, unless the operator explicitly states that a
// trusted proxy terminates TLS in front of it, or that the port is published on the host's
// loopback only (the Compose demo).
type listenConfig struct {
	Addr     string
	CertFile string // SF_TLS_CERT
	KeyFile  string // SF_TLS_KEY
	// TerminatedUpstream (SF_TLS_TERMINATED_UPSTREAM=true): a trusted ingress or proxy
	// terminates TLS and forwards to this listener on a private network.
	TerminatedUpstream bool
	// PublishedLoopbackOnly (SF_LISTEN_PUBLISHED_LOOPBACK_ONLY=true): the listener binds all
	// interfaces inside a container whose port is published only on the host's loopback.
	PublishedLoopbackOnly bool
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// tlsMode validates the configuration: "tls" (served here), "upstream" (trusted proxy),
// "loopback" (plaintext on loopback) or "published-loopback" (container demo).
func (c listenConfig) tlsMode() (string, error) {
	host, _, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return "", fmt.Errorf("SF_LISTEN=%q: %w", c.Addr, err)
	}
	if (c.CertFile == "") != (c.KeyFile == "") {
		return "", errors.New("SF_TLS_CERT and SF_TLS_KEY must be set together")
	}
	switch {
	case c.CertFile != "":
		if _, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile); err != nil {
			return "", fmt.Errorf("SF_TLS_CERT/SF_TLS_KEY cannot be loaded: %w", err)
		}
		return "tls", nil
	case isLoopback(host):
		return "loopback", nil
	case c.TerminatedUpstream:
		return "upstream", nil
	case c.PublishedLoopbackOnly:
		return "published-loopback", nil
	}
	return "", fmt.Errorf("SF_LISTEN=%s is not a loopback address and no TLS is configured: set SF_TLS_CERT and SF_TLS_KEY, or set SF_TLS_TERMINATED_UPSTREAM=true when a trusted proxy terminates TLS in front of the API", c.Addr)
}

// secureCookies reports whether browsers reach the API over HTTPS (Secure session cookies).
func secureCookies(mode string) bool { return mode == "tls" || mode == "upstream" }

// serve runs the API listener until ctx ends. It refuses an unprotected plaintext listener.
func serve(ctx context.Context, c listenConfig, h http.Handler) error {
	mode, err := c.tlsMode()
	if err != nil {
		return err
	}
	hs := &http.Server{Addr: c.Addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	switch mode {
	case "published-loopback":
		slog.Warn("plaintext listener on all interfaces: only safe when the port is published on the host's loopback (Compose demo); use TLS for any other deployment", "addr", c.Addr)
	case "upstream":
		slog.Info("plaintext listener behind a TLS-terminating proxy (SF_TLS_TERMINATED_UPSTREAM)", "addr", c.Addr)
	}
	slog.Info("listening", "addr", c.Addr, "tls", mode)
	if mode == "tls" {
		err = hs.ListenAndServeTLS(c.CertFile, c.KeyFile)
	} else {
		err = hs.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func envBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
