package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SF-NFR-13 / §17.2: the API refuses a plaintext listener on a non-loopback address unless
// TLS is configured or the operator explicitly declares a trusted TLS-terminating proxy.
func TestAPIRefusesNonLoopbackPlaintextListener(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.10:0", "example.test:0", "[::]:0"} {
		err := serve(context.Background(), listenConfig{Addr: addr}, http.NotFoundHandler())
		if err == nil || !strings.Contains(err.Error(), "SF_TLS_TERMINATED_UPSTREAM") {
			t.Errorf("%s: err = %v, want a TLS refusal", addr, err)
		}
	}
	if _, err := (listenConfig{Addr: "0.0.0.0:0", CertFile: "x.pem"}).tlsMode(); err == nil || !strings.Contains(err.Error(), "together") {
		t.Fatalf("cert without key: %v", err)
	}
	if _, err := (listenConfig{Addr: "0.0.0.0:0", CertFile: "missing.pem", KeyFile: "missing.key"}).tlsMode(); err == nil {
		t.Fatal("unloadable certificate accepted")
	}
	for c, want := range map[listenConfig]string{
		{Addr: "127.0.0.1:0"}:                               "loopback",
		{Addr: "localhost:8080"}:                            "loopback",
		{Addr: "[::1]:8080"}:                                "loopback",
		{Addr: "0.0.0.0:8080", TerminatedUpstream: true}:    "upstream",
		{Addr: "0.0.0.0:8080", PublishedLoopbackOnly: true}: "published-loopback",
	} {
		got, err := c.tlsMode()
		if err != nil || got != want {
			t.Errorf("%+v: %q %v, want %q", c, got, err, want)
		}
	}
	if secureCookies("loopback") || secureCookies("published-loopback") || !secureCookies("tls") || !secureCookies("upstream") {
		t.Fatal("Secure cookies follow HTTPS")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := serve(ctx, listenConfig{Addr: "127.0.0.1:0"}, http.NotFoundHandler()); err != nil {
		t.Fatalf("loopback: %v", err)
	}
}

// SF-NFR-13: with SF_TLS_CERT/SF_TLS_KEY the API serves TLS (1.2 or later) on any address.
func TestAPIServesTLSWithConfiguredCertificate(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "sf-test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	_ = os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	_ = os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	c := listenConfig{Addr: addr, CertFile: certFile, KeyFile: keyFile}
	if mode, err := c.tlsMode(); err != nil || mode != "tls" {
		t.Fatalf("mode %q %v", mode, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") }))
	}()
	pool := x509.NewCertPool()
	pool.AddCert(must(x509.ParseCertificate(der)))
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}, Timeout: 5 * time.Second}
	var resp *http.Response
	for i := 0; i < 50; i++ {
		if resp, err = cl.Get("https://" + addr + "/"); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("https request: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "ok" || resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12 {
		t.Fatalf("TLS response: %q %+v", b, resp.TLS)
	}
	// Plain HTTP to the TLS port is not served.
	if r, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://" + addr + "/"); err == nil {
		if r.StatusCode == 200 {
			t.Fatal("plaintext request served")
		}
		r.Body.Close()
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
