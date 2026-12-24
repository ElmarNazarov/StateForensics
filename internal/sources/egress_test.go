package sources

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// hostOf returns host:port of a test server URL.
func hostOf(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

// A redirect from an allowlisted host to a host outside SF_ALLOW_HOSTS must not be followed
// (SSRF through 3xx).
func TestHTTPRedirectToDisallowedHostRefused(t *testing.T) {
	var hits atomic.Int32
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"value":[{"secret":"metadata"}]}`))
	}))
	defer internal.Close()
	allowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL+"/latest/meta-data", http.StatusFound)
	}))
	defer allowed.Close()
	spec := domain.SourceSpec{SourceID: "r", Adapter: "rest-v1", Location: allowed.URL}
	c, err := Open(spec, Env{AllowHosts: []string{hostOf(t, allowed.URL)}, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Discover(context.Background()); err == nil {
		t.Fatal("redirect to a non-allowlisted host must fail")
	}
	if hits.Load() != 0 {
		t.Fatalf("non-allowlisted host was contacted %d times", hits.Load())
	}
}

// A caller-supplied client is wrapped too, and an https→http redirect is refused even when
// both hosts are allowlisted.
func TestHTTPRedirectSchemeDowngradeRefused(t *testing.T) {
	var hits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"value":[]}`))
	}))
	defer plain.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/x", http.StatusFound)
	}))
	defer tls.Close()
	spec := domain.SourceSpec{SourceID: "r", Adapter: "rest-v1", Location: tls.URL}
	c, err := Open(spec, Env{HTTP: tls.Client(), AllowHosts: []string{hostOf(t, tls.URL), hostOf(t, plain.URL)}, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Discover(context.Background()); err == nil {
		t.Fatal("https→http redirect must fail")
	}
	if hits.Load() != 0 {
		t.Fatal("downgraded redirect target was contacted")
	}
	// Redirects within the allowlist on the same scheme still work.
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			_, _ = w.Write([]byte(`{"items":[{"id":"1"}]}`))
			return
		}
		http.Redirect(w, r, "/moved", http.StatusFound)
	}))
	defer ok.Close()
	c2, err := Open(domain.SourceSpec{SourceID: "r", Adapter: "rest-v1", Location: ok.URL}, Env{AllowHosts: []string{hostOf(t, ok.URL)}, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if d, err := c2.Discover(context.Background()); err != nil || d.Sample != 1 {
		t.Fatalf("same-host redirect: %v %+v", err, d)
	}
}

// A pagination next link may not downgrade https to http (bearer token in clear).
func TestHTTPNextLinkSchemeDowngradeRefused(t *testing.T) {
	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		plainHits.Add(1)
		_, _ = w.Write([]byte(`{"value":[]}`))
	}))
	defer plain.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"value":[{"Ref_Key":"a"}],"@odata.nextLink":"` + plain.URL + `/Orders?page=2"}`))
	}))
	defer tls.Close()
	t.Setenv("SF_SECRET_TEST_NEXT_TOKEN", "tok-next")
	spec := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: tls.URL, SecretRef: "env://SF_SECRET_TEST_NEXT_TOKEN", Scope: domain.SourceScope{EntitySets: []string{"Orders"}}}
	c, err := Open(spec, Env{HTTP: tls.Client(), AllowHosts: []string{hostOf(t, tls.URL), hostOf(t, plain.URL)}, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	cur := map[string]string{}
	for i := 0; i < 3; i++ {
		pg, err := c.ReadPage(context.Background(), cur, 10)
		if err != nil {
			t.Fatal(err)
		}
		cur = pg.Next
		if pg.Done {
			break
		}
	}
	if plainHits.Load() != 0 {
		t.Fatal("http next link was fetched from an https source")
	}
}

// Every Kafka broker connection, including brokers advertised by cluster metadata, goes
// through the allowlist dialer.
func TestKafkaDialerEnforcesAllowlist(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	dial := egressDialer([]string{ln.Addr().String()})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dial(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("allowlisted broker refused: %v", err)
	}
	conn.Close()
	if _, err := dial(ctx, "tcp", "advertised.internal:9092"); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("advertised non-allowlisted broker must be refused: %v", err)
	}
	if _, err := Open(domain.SourceSpec{Adapter: "kafka-v1", Location: "kafka://evil:9092", Scope: domain.SourceScope{Topics: []string{"t"}}}, Env{}); err == nil {
		t.Fatal("seed broker outside allowlist must be refused")
	}
}

// SQL and RabbitMQ sources respect SF_ALLOW_HOSTS.
func TestSQLAndRabbitHostsMustBeAllowlisted(t *testing.T) {
	t.Setenv("SF_SECRET_TEST_PG", "postgres://ro:pw@db.internal:5432/app")
	t.Setenv("SF_SECRET_TEST_MY", "ro:pw@tcp(my.internal:3306)/app")
	pg := domain.SourceSpec{Adapter: "postgres-snapshot-v1", SecretRef: "env://SF_SECRET_TEST_PG", Scope: domain.SourceScope{Tables: []string{"orders"}}}
	if _, err := Open(pg, Env{}); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("postgres host outside allowlist must be refused: %v", err)
	}
	c, err := Open(pg, Env{AllowHosts: []string{"db.internal:5432"}})
	if err != nil {
		t.Fatalf("allowlisted postgres host refused: %v", err)
	}
	c.Close()
	my := domain.SourceSpec{Adapter: "mysql-snapshot-v1", SecretRef: "env://SF_SECRET_TEST_MY", Scope: domain.SourceScope{Tables: []string{"orders"}}}
	if _, err := Open(my, Env{}); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("mysql host outside allowlist must be refused: %v", err)
	}
	c, err = Open(my, Env{AllowHosts: []string{"my.internal"}})
	if err != nil {
		t.Fatalf("allowlisted mysql host refused: %v", err)
	}
	c.Close()
	rb := domain.SourceSpec{Adapter: "rabbitmq-mirror-v1", Location: "amqp://mq.internal:5672/", Scope: domain.SourceScope{Queue: "orders-mirror", MirrorOf: "orders"}}
	if _, err := Open(rb, Env{}); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("rabbitmq host outside allowlist must be refused: %v", err)
	}
}
