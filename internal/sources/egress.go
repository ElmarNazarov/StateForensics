package sources

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

// Egress control (SF-NFR-13): every remote connection a connector opens, not only the first
// one, must target a host in SF_ALLOW_HOSTS. An entry matches either "host" or "host:port";
// "*" allows any host.

// addrAllowed checks a host and optional port against the allowlist.
func addrAllowed(host, port string, allow []string) bool {
	host = strings.Trim(host, "[]")
	if host == "" {
		return false
	}
	if hostAllowed(host, allow) {
		return true
	}
	return port != "" && hostAllowed(net.JoinHostPort(host, port), allow)
}

// hostPortAllowed checks an address in "host", "host:port" or "[v6]:port" form.
func hostPortAllowed(addr string, allow []string) bool {
	if hostAllowed(addr, allow) {
		return true
	}
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		return addrAllowed(addr, "", allow)
	}
	return addrAllowed(h, p, allow)
}

var errRedirectNotAllowed = errors.New("redirect refused by the egress policy")

// egressClient returns a copy of c (or a default client) whose redirects are re-checked
// against the allowlist on every hop and may never downgrade https to http.
func egressClient(c *http.Client, allow []string) *http.Client {
	var cp http.Client
	if c != nil {
		cp = *c
	} else {
		cp = http.Client{Timeout: 30 * time.Second}
	}
	inner := cp.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
			return errRedirectNotAllowed
		}
		if len(via) > 0 && via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return fmt.Errorf("%w: https to %s downgrade", errRedirectNotAllowed, req.URL.Scheme)
		}
		if !hostAllowed(req.URL.Host, allow) {
			return fmt.Errorf("%w: host %q is not in the approved egress allowlist", errRedirectNotAllowed, req.URL.Host)
		}
		if inner != nil {
			return inner(req, via)
		}
		return nil
	}
	return &cp
}

// egressDialer is used for every Kafka broker connection, so brokers advertised by cluster
// metadata are held to the same allowlist as the seed brokers.
func egressDialer(allow []string) func(ctx context.Context, network, host string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 10 * time.Second}
	return func(ctx context.Context, network, host string) (net.Conn, error) {
		if !hostPortAllowed(host, allow) {
			return nil, fmt.Errorf("broker %q is not in the approved egress allowlist", host)
		}
		return d.DialContext(ctx, network, host)
	}
}

// checkDSNHosts parses a database DSN and requires every host it names (including pgx
// fallback hosts) to be allowlisted. Unix sockets are refused unless "*" is allowed.
func checkDSNHosts(driver, dsn string, allow []string) error {
	type hp struct{ host, port string }
	var hosts []hp
	switch driver {
	case "mysql":
		cfg, err := mysql.ParseDSN(dsn)
		if err != nil {
			return errors.New("secretRef does not hold a valid MySQL DSN")
		}
		if cfg.Net != "tcp" && cfg.Net != "tcp4" && cfg.Net != "tcp6" {
			if hostAllowed("*", allow) {
				return nil
			}
			return fmt.Errorf("mysql network %q is not permitted by the egress allowlist", cfg.Net)
		}
		h, p, err := net.SplitHostPort(cfg.Addr)
		if err != nil {
			h, p = cfg.Addr, ""
		}
		hosts = append(hosts, hp{h, p})
	default:
		cfg, err := pgconn.ParseConfig(dsn)
		if err != nil {
			return errors.New("secretRef does not hold a valid PostgreSQL DSN")
		}
		hosts = append(hosts, hp{cfg.Host, fmt.Sprint(cfg.Port)})
		for _, f := range cfg.Fallbacks {
			hosts = append(hosts, hp{f.Host, fmt.Sprint(f.Port)})
		}
	}
	for _, h := range hosts {
		if strings.HasPrefix(h.host, "/") {
			if hostAllowed("*", allow) {
				continue
			}
			return errors.New("unix-socket database connections are not permitted by the egress allowlist")
		}
		if !addrAllowed(h.host, h.port, allow) {
			return fmt.Errorf("database host %q is not in the approved egress allowlist", net.JoinHostPort(h.host, h.port))
		}
	}
	return nil
}

// checkURLHost requires the host of an amqp(s):// URL to be allowlisted.
func checkURLHost(raw string, allow []string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("location must be an amqp(s):// URL of an approved broker")
	}
	if !addrAllowed(u.Hostname(), u.Port(), allow) {
		return fmt.Errorf("broker host %q is not in the approved egress allowlist", u.Host)
	}
	return nil
}
