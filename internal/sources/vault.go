package sources

// HashiCorp Vault KV v2 resolution for vault:// secret references (SF-NFR-13). The server
// reads secrets with a Vault token kept in a file (written by a Vault agent, a Kubernetes
// projected secret or an operator), re-read on every resolution so rotation needs no
// restart. A reference names a path relative to the project's own prefix:
//
//	vault://<path>[#<field>]  ->  GET <addr>/v1/<mount>/data/<prefix>/<project-id>/<path>
//
// and returns data.data[<field>] (field default "value"). One project can never name
// another's secret: the path is relative, has no "..", and the project id is added by the
// server. Neither the token nor a secret value is ever logged or put into an error.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// VaultConfig configures the Vault KV v2 resolver (from SF_VAULT_* settings).
type VaultConfig struct {
	Addr      string // https://vault.example:8200 (http only for loopback or with AllowPlaintext)
	TokenFile string // file holding the Vault token
	Mount     string // KV v2 mount (default "secret")
	Prefix    string // path prefix inside the mount (default "stateforensics")
	Namespace string // optional Vault Enterprise namespace (X-Vault-Namespace)
	CAFile    string // optional PEM bundle to trust for the Vault TLS certificate
	// AllowPlaintext permits http:// to a non-loopback address (a trusted sidecar network
	// only; the token would otherwise travel in clear).
	AllowPlaintext bool
	Timeout        time.Duration // per request (default 10s)
}

// VaultKV reads secrets from Vault's KV v2 engine.
type VaultKV struct {
	base      *url.URL
	tokenFile string
	mount     string
	prefix    string
	namespace string
	client    *http.Client
}

var (
	vaultSegRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	vaultFieldRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
)

func validVaultPath(p string, maxSegs int) bool {
	if p == "" {
		return false
	}
	segs := strings.Split(p, "/")
	if len(segs) > maxSegs {
		return false
	}
	for _, s := range segs {
		if !vaultSegRe.MatchString(s) || s == "." || s == ".." || strings.Contains(s, "..") {
			return false
		}
	}
	return true
}

// ParseVaultRef splits vault://<path>[#<field>] into its relative path and field, or
// reports why the reference is not usable.
func ParseVaultRef(ref string) (path, field string, problem string) {
	rest, ok := strings.CutPrefix(ref, "vault://")
	if !ok {
		return "", "", "not a vault:// reference"
	}
	path, field, hasField := strings.Cut(rest, "#")
	if hasField && !vaultFieldRe.MatchString(field) {
		return "", "", fmt.Sprintf("%s has an invalid field after '#': use vault://<path>#<field> with letters, digits, '_', '.' or '-'", ref)
	}
	if !validVaultPath(path, 16) {
		return "", "", fmt.Sprintf("%s is not a valid vault reference: use vault://<path>[#<field>] with a relative path (segments of letters, digits, '.', '_' or '-'; no '..'); it is read under the project's own prefix", ref)
	}
	if field == "" {
		field = "value"
	}
	return path, field, ""
}

// NewVaultKV validates the configuration and builds a resolver.
func NewVaultKV(c VaultConfig) (*VaultKV, error) {
	u, err := url.Parse(strings.TrimRight(c.Addr, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("SF_VAULT_ADDR must be an http(s) URL such as https://vault.internal:8200")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("SF_VAULT_ADDR must be scheme://host[:port] only (no credentials, path or query)")
	}
	if u.Scheme == "http" && !c.AllowPlaintext && !loopbackHost(u.Hostname()) {
		return nil, errors.New("SF_VAULT_ADDR uses plaintext http to a non-loopback host: use https (set SF_VAULT_ALLOW_PLAINTEXT=true only for a trusted sidecar network)")
	}
	if c.TokenFile == "" {
		return nil, errors.New("SF_VAULT_TOKEN_FILE is required with SF_VAULT_ADDR (the token is read from a file, never from the environment)")
	}
	if c.Mount == "" {
		c.Mount = "secret"
	}
	if c.Prefix == "" {
		c.Prefix = "stateforensics"
	}
	if !validVaultPath(c.Mount, 4) {
		return nil, fmt.Errorf("SF_VAULT_KV_MOUNT %q is not a valid mount path", c.Mount)
	}
	if !validVaultPath(c.Prefix, 8) {
		return nil, fmt.Errorf("SF_VAULT_PREFIX %q is not a valid path", c.Prefix)
	}
	if c.Timeout <= 0 {
		c.Timeout = 10 * time.Second
	}
	tr := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, ResponseHeaderTimeout: c.Timeout}
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("SF_VAULT_CACERT cannot be read: %w", errors.Unwrap(err))
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("SF_VAULT_CACERT holds no PEM certificate")
		}
		tr.TLSClientConfig.RootCAs = pool
	}
	u.Path = ""
	return &VaultKV{base: u, tokenFile: c.TokenFile, mount: c.Mount, prefix: c.Prefix, namespace: c.Namespace,
		client: &http.Client{Transport: tr, Timeout: c.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func loopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (v *VaultKV) token() (string, error) {
	b, err := os.ReadFile(v.tokenFile)
	if err != nil {
		return "", fmt.Errorf("the Vault token file cannot be read: %w", errors.Unwrap(err))
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", errors.New("the Vault token file is empty")
	}
	if strings.ContainsAny(t, "\r\n\t ") {
		return "", errors.New("the Vault token file must hold a single token")
	}
	return t, nil
}

// Read returns field of the secret at path under the project's prefix.
func (v *VaultKV) Read(ctx context.Context, project, path, field string) (string, error) {
	if !vaultSegRe.MatchString(project) {
		return "", errors.New("vault:// references need a project scope")
	}
	if !validVaultPath(path, 16) || !vaultFieldRe.MatchString(field) {
		return "", errors.New("invalid vault reference")
	}
	tok, err := v.token()
	if err != nil {
		return "", err
	}
	where := v.mount + "/" + v.prefix + "/" + project + "/" + path
	u := *v.base
	u.Path = "/v1/" + v.mount + "/data/" + v.prefix + "/" + project + "/" + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-Vault-Token", tok)
	req.Header.Set("X-Vault-Request", "true")
	if v.namespace != "" {
		req.Header.Set("X-Vault-Namespace", v.namespace)
	}
	resp, err := v.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", fmt.Errorf("Vault is unreachable at %s: %v", v.base.Host, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("reading the Vault response failed: %v", err)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return "", fmt.Errorf("not found in Vault at %s (KV v2)", where)
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		return "", fmt.Errorf("Vault denied reading %s: permission denied (check the token and its policy)", where)
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("Vault answered HTTP %d for %s", resp.StatusCode, where)
	}
	var out struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Data.Data == nil {
		return "", fmt.Errorf("Vault returned no KV v2 data for %s (is %q a KV version 2 mount?)", where, v.mount)
	}
	val, ok := out.Data.Data[field]
	if !ok {
		return "", fmt.Errorf("the Vault secret %s has no field %q", where, field)
	}
	s, ok := val.(string)
	if !ok {
		return "", fmt.Errorf("the Vault secret %s field %q is not a string", where, field)
	}
	return s, nil
}
