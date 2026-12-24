package lab

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/lab/sdk"
	"github.com/stateforensics/stateforensics/internal/service"
)

// Runner rehearses plans and runs cause-injection experiments against lab profiles reachable
// over HTTP. Each profile is an isolated fixture deployment; the runner refuses hosts that are
// neither loopback nor on the explicit lab allowlist, never follows redirects, requires the
// endpoint to declare an isolated network before any action is sent, and signs every call
// for its project and trial (Secret, SF_LAB_SECRET). Lab traffic never goes through an
// HTTP(S) proxy, and every connection is made to an address that was resolved and checked
// against the allowlist in the same step (no DNS rebinding).
type Runner struct {
	Profiles_ map[string]string // profile → base URL
	// HTTP supplies the client timeout only: the runner always uses its own transport.
	HTTP *http.Client
	// AllowHosts lists lab hosts (SF_LAB_ALLOW_HOSTS) accepted besides loopback: hostnames
	// (exact, case-insensitive), IP addresses or CIDR ranges. An allowlisted hostname must
	// resolve to loopback or private addresses, or to an address an IP/CIDR entry allows.
	AllowHosts []string
	// Secret signs runner → lab calls per trial (HMAC); the lab refuses unsigned calls.
	Secret []byte
	// Wrap optionally wraps the guarded transport (tracing); it must not replace it.
	Wrap func(http.RoundTripper) http.RoundTripper
	// LookupIP resolves a lab hostname (default: the system resolver).
	LookupIP func(ctx context.Context, host string) ([]net.IP, error)
}

// allowEntry reports whether entry (a hostname, IP or CIDR of AllowHosts) names host.
func allowEntry(entry, host string) bool {
	entry = strings.ToLower(strings.TrimSpace(entry))
	if entry == "" {
		return false
	}
	if entry == host {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if e := net.ParseIP(entry); e != nil {
		return e.Equal(ip)
	}
	if _, n, err := net.ParseCIDR(entry); err == nil {
		return n.Contains(ip)
	}
	return false
}

// allowedName reports whether the hostname (lower case) is loopback or on the allowlist.
func (r *Runner) allowedName(h string) bool {
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	for _, a := range r.AllowHosts {
		if allowEntry(a, h) {
			return true
		}
	}
	return false
}

// isolatedHost reports whether base targets loopback or an allowlisted lab host. It parses
// the URL and matches the hostname exactly: a substring such as "lab" is not isolation.
func (r *Runner) isolatedHost(base string) bool {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Host == "" {
		return false
	}
	return r.allowedName(strings.ToLower(u.Hostname()))
}

// allowedIP reports whether a connection to ip may be made for the lab host h: loopback
// names must resolve to loopback; an allowlisted hostname to loopback, private addresses or
// an address an IP/CIDR entry of the allowlist covers; an IP literal must itself be allowed.
func (r *Runner) allowedIP(h string, ip net.IP) bool {
	if !r.allowedName(h) {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	if h == "localhost" {
		return false
	}
	for _, a := range r.AllowHosts {
		if allowEntry(a, ip.String()) {
			return true
		}
	}
	return net.ParseIP(h) == nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// dial resolves the lab host once, checks every address and connects to a checked address,
// so a DNS answer that changes between the check and the connection cannot redirect lab
// traffic (DNS rebinding).
func (r *Runner) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	h := strings.ToLower(host)
	if !r.allowedName(h) {
		return nil, fmt.Errorf("lab host %s is neither loopback nor allowlisted", host)
	}
	var ips []net.IP
	if ip := net.ParseIP(h); ip != nil {
		ips = []net.IP{ip}
	} else {
		lookup := r.LookupIP
		if lookup == nil {
			lookup = func(ctx context.Context, host string) ([]net.IP, error) {
				return net.DefaultResolver.LookupIP(ctx, "ip", host)
			}
		}
		if ips, err = lookup(ctx, host); err != nil {
			return nil, err
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("lab host %s did not resolve", host)
	}
	for _, ip := range ips {
		if !r.allowedIP(h, ip) {
			return nil, fmt.Errorf("lab host %s resolved to %s, which is neither loopback, private nor allowlisted", host, ip)
		}
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	return d.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
}

// transport is the runner's own transport: no proxy (HTTP_PROXY / HTTPS_PROXY are ignored,
// so a proxy never sees trial tokens or answers the handshake) and the checked dialer. Each
// call gets a fresh connection (no keep-alive), so every connection passes the address check.
func (r *Runner) transport() *http.Transport {
	return &http.Transport{Proxy: nil, DialContext: r.dial, TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true}
}

// client returns the lab HTTP client with redirects disabled, so an allowlisted endpoint
// cannot forward typed actions to another host.
func (r *Runner) client() *http.Client {
	c := http.Client{}
	if r.HTTP != nil {
		c.Timeout = r.HTTP.Timeout
	}
	var rt http.RoundTripper = r.transport()
	if r.Wrap != nil {
		rt = r.Wrap(rt)
	}
	c.Transport = rt
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// StartInProcess serves every built-in fixture profile (compose-demo@1, shipping-demo@1) on
// its own loopback port with a fresh random secret (local mode) and returns a runner bound to
// them.
func StartInProcess() (*Runner, func(), error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, nil, err
	}
	r := &Runner{Profiles_: map[string]string{}, HTTP: &http.Client{}, Secret: secret}
	var stops []func()
	stop := func() {
		for _, s := range stops {
			s()
		}
	}
	for name, mk := range Fixtures() {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			stop()
			return nil, nil, err
		}
		srv := &http.Server{Handler: NewFixture(mk(), secret)}
		go srv.Serve(ln) //nolint:errcheck // closed via stop
		stops = append(stops, func() { _ = srv.Close() })
		r.Profiles_[name] = "http://" + ln.Addr().String()
	}
	return r, stop, nil
}

func (r *Runner) Profiles() []string {
	out := []string{}
	for p := range r.Profiles_ {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// conn is one authenticated session with a lab profile for one project and trial.
type conn struct {
	r       *Runner
	ctx     context.Context
	base    string
	project string
	trial   string
}

func (c *conn) call(method, path string, body any, out any) (int, string, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(c.ctx, method, c.base+path, rd)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.trial != "" {
		req.Header.Set(HeaderProject, c.project)
		req.Header.Set(HeaderTrial, c.trial)
		req.Header.Set("Authorization", "Bearer "+Sign(c.r.Secret, c.project, c.trial))
	}
	resp, err := c.r.client().Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, "", err
		}
	}
	var e struct {
		Message string `json:"message"`
	}
	if resp.StatusCode >= 300 {
		_ = json.Unmarshal(b, &e)
	}
	return resp.StatusCode, e.Message, nil
}

type handshake struct {
	Profile         string                   `json:"profile"`
	Network         string                   `json:"network"`
	FixtureVersion  string                   `json:"fixture_version"`
	EntityType      string                   `json:"entity_type"`
	AuthoritySource string                   `json:"authority_source"`
	Fingerprint     string                   `json:"fingerprint"`
	Auth            string                   `json:"auth"`
	Adapters        map[string]sdk.Spec      `json:"adapters"`
	Faults          map[string]sdk.FaultSpec `json:"faults"`
}

// open validates the endpoint (loopback or allowlisted, isolated handshake) and returns an
// authenticated session plus the profile description.
func (r *Runner) open(ctx context.Context, profile, project, trial string) (*conn, handshake, error) {
	var hs handshake
	base, ok := r.Profiles_[profile]
	if !ok {
		return nil, hs, service.Invalid("unknown lab profile %q", profile)
	}
	if !r.isolatedHost(base) {
		return nil, hs, service.Denied("lab profile endpoint %q is neither loopback nor an allowlisted lab host (SF_LAB_ALLOW_HOSTS)", base)
	}
	c := &conn{r: r, ctx: ctx, base: base}
	code, _, err := c.call(http.MethodGet, "/v1/lab/profile", nil, &hs)
	if err != nil {
		return nil, hs, service.Denied("lab endpoint for %q did not confirm an isolated lab profile: %v", profile, err)
	}
	if code != 200 || hs.Network != "isolated" || hs.Profile != profile {
		return nil, hs, service.Denied("lab endpoint for %q did not confirm an isolated lab profile (HTTP %d, profile %q, network %q)", profile, code, hs.Profile, hs.Network)
	}
	if len(r.Secret) == 0 {
		return nil, hs, service.Denied("no lab secret configured (SF_LAB_SECRET): lab calls must be authenticated")
	}
	if project == "" {
		project = "-"
	}
	c.project, c.trial = project, trial
	return c, hs, nil
}

func (h handshake) info() service.LabProfileInfo {
	out := service.LabProfileInfo{Profile: h.Profile, FixtureVersion: h.FixtureVersion, EntityType: h.EntityType, AuthoritySource: h.AuthoritySource, Fingerprint: h.Fingerprint,
		Adapters: map[string]service.LabAdapterInfo{}, Faults: map[string]service.LabFaultInfo{}}
	for id, a := range h.Adapters {
		out.Adapters[id] = service.LabAdapterInfo{Kind: a.Kind, Idempotency: a.Idempotency, Description: a.Description, NegativeControl: a.NegativeControl}
	}
	for id, f := range h.Faults {
		out.Faults[id] = service.LabFaultInfo{Description: f.Description, Hypotheses: f.Hypotheses}
	}
	return out
}

func (h handshake) env(base string) service.LabEnvironment {
	u, _ := url.Parse(base)
	host := ""
	if u != nil {
		host = u.Hostname()
	}
	return service.LabEnvironment{Profile: h.Profile, FixtureVersion: h.FixtureVersion, Fingerprint: h.Fingerprint, Network: h.Network, Auth: h.Auth, Host: host}
}

// Describe returns the profile's handshake description (adapters, faults, fixture version).
func (r *Runner) Describe(ctx context.Context, profile string) (service.LabProfileInfo, error) {
	_, hs, err := r.open(ctx, profile, "", "")
	if err != nil {
		return service.LabProfileInfo{}, err
	}
	return hs.info(), nil
}

type labState struct {
	Entities []json.RawMessage `json:"entities"`
	Ledger   map[string]int    `json:"ledger"`
	Outbound []Outbound        `json:"outbound"`
	Log      []string          `json:"log"`
	Faults   []string          `json:"faults"`
}

type proposed struct {
	Kind           string            `json:"kind"`
	Adapter        string            `json:"adapter"`
	LogicalID      string            `json:"logical_id"`
	Params         map[string]string `json:"params"`
	IdempotencyKey string            `json:"idempotency_key"`
	DependsOn      []int             `json:"depends_on"`
}

func (c *conn) reset(run string, entities []json.RawMessage, preFault []string) error {
	body := map[string]any{"entities": entities}
	if len(preFault) > 0 {
		body["pre_fault"] = preFault
	}
	code, msg, err := c.call(http.MethodPost, "/v1/lab/"+run+"/reset", body, nil)
	if err == nil && code != 200 {
		err = fmt.Errorf("lab reset returned %d %s", code, msg)
	}
	return err
}

func (c *conn) get(run string) (labState, error) {
	var st labState
	code, msg, err := c.call(http.MethodGet, "/v1/lab/"+run+"/state", nil, &st)
	if err == nil && code != 200 {
		err = fmt.Errorf("lab state returned %d %s", code, msg)
	}
	return st, err
}

func (c *conn) post(run, path string, body any, out any) (int, string, error) {
	return c.call(http.MethodPost, "/v1/lab/"+run+path, body, out)
}

func (c *conn) cleanup(run string) {
	cc := *c
	cc.ctx = context.WithoutCancel(c.ctx)
	_, _, _ = cc.call(http.MethodDelete, "/v1/lab/"+run, nil, nil)
}

// applied is the outcome of delivering a plan to one run.
type applied struct {
	denied    []string // 403: lab policy refused
	conflicts []string // 409: stale, out of order or state conflict (refused, nothing applied)
	acked     int      // actions the lab acknowledged (2xx)
}

// apply delivers actions (in the given order) pinned to the authority versions in digests.
func (c *conn) apply(run string, actions []proposed, order []int, digests map[string]string, obs *[]string) (applied, error) {
	var out applied
	for _, i := range order {
		a := actions[i]
		after := []string{}
		for _, j := range a.DependsOn {
			if j >= 0 && j < len(actions) {
				after = append(after, actions[j].IdempotencyKey)
			}
		}
		body := sdk.Action{LogicalID: a.LogicalID, Params: a.Params, IdempotencyKey: a.IdempotencyKey, PreconditionDigest: digests[a.LogicalID], After: after}
		code, msg, err := c.post(run, "/actions/"+url.PathEscape(a.Adapter), body, nil)
		if err != nil {
			return out, err
		}
		*obs = append(*obs, fmt.Sprintf("%s action %d %s → HTTP %d", run, i, a.Adapter, code))
		switch {
		case code == 403:
			out.denied = append(out.denied, fmt.Sprintf("action %d: lab policy denied %s", i, a.Adapter))
		case code == 409:
			out.conflicts = append(out.conflicts, fmt.Sprintf("action %d: %s refused: %s", i, a.Adapter, msg))
		case code >= 300:
			return out, fmt.Errorf("lab adapter %s returned %d %s", a.Adapter, code, msg)
		default:
			out.acked++
		}
	}
	return out, nil
}

func parse(raw []json.RawMessage) ([]proposed, error) {
	out := make([]proposed, 0, len(raw))
	for _, r := range raw {
		var a proposed
		if err := json.Unmarshal(r, &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

func seq(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func outbound(st labState) []service.LabOutbound {
	out := []service.LabOutbound{}
	for _, o := range st.Outbound {
		out = append(out, service.LabOutbound{Channel: o.Channel, Target: o.Target, Mocked: o.Mocked})
	}
	return out
}

// digests returns the authority version digest of every entity in a lab state.
func digests(st labState, source string) map[string]string {
	out := map[string]string{}
	for _, raw := range st.Entities {
		var e sdk.EntityView
		if json.Unmarshal(raw, &e) == nil {
			out[e.LogicalID] = sdk.VersionDigest(e, source)
		}
	}
	return out
}

// Rehearse performs, each in its own isolated namespace:
//   - main: reset → read the baseline back → apply → read → apply again (idempotence) → read;
//   - fresh: reset → apply → read (reproducibility);
//   - negative: reset → apply the known-bad plan → read (its ledger and refusals are kept);
//   - restart: reset → apply the first half → handler restart → apply the whole plan → read;
//   - reorder: reset → apply in reverse order → read (refusals kept);
//   - conflict: reset → newer upstream version of every target → read → apply pinned to the
//     baseline versions → read (refusals kept).
func (r *Runner) Rehearse(ctx context.Context, req service.LabRequest) (service.LabResult, error) {
	c, hs, err := r.open(ctx, req.Profile, req.Project, req.RunID)
	if err != nil {
		return service.LabResult{}, err
	}
	res := service.LabResult{Profile: req.Profile, Environment: hs.env(c.base)}
	actions, err := parse(req.Actions)
	if err != nil {
		return res, service.Invalid("actions: %v", err)
	}
	for _, a := range actions {
		if _, ok := hs.Adapters[a.Adapter]; !ok && !strings.Contains(a.Adapter, "direct") && a.Kind != "manual_correction" {
			return res, errfUnsupported("adapter %s is not implemented by lab profile %s (fixture %s)", a.Adapter, req.Profile, hs.FixtureVersion)
		}
	}
	negative, err := parse(req.Negative)
	if err != nil {
		return res, service.Invalid("negative: %v", err)
	}
	for _, a := range negative {
		if _, ok := hs.Adapters[a.Adapter]; !ok {
			res.Observations = append(res.Observations, fmt.Sprintf("negative control skipped: adapter %s is not implemented by %s", a.Adapter, req.Profile))
			negative = nil
			break
		}
	}
	runs := map[string]string{}
	for _, k := range []string{"main", "fresh", "neg", "restart", "reorder", "conflict"} {
		runs[k] = req.RunID + "-" + k
		defer c.cleanup(runs[k])
	}
	n := len(actions)

	// main
	if err := c.reset(runs["main"], req.Before, nil); err != nil {
		return res, err
	}
	st, err := c.get(runs["main"])
	if err != nil {
		return res, err
	}
	res.LabBefore = st.Entities
	pins := digests(st, hs.AuthoritySource)
	ap, err := c.apply(runs["main"], actions, seq(n), pins, &res.Observations)
	if err != nil {
		return res, err
	}
	res.PolicyRejections, res.Conflicts, res.Acknowledged = ap.denied, ap.conflicts, ap.acked
	if st, err = c.get(runs["main"]); err != nil {
		return res, err
	}
	res.After = st.Entities
	if _, err := c.apply(runs["main"], actions, seq(n), pins, &res.Observations); err != nil {
		return res, err
	}
	if st, err = c.get(runs["main"]); err != nil {
		return res, err
	}
	res.IdempotentAfter, res.Ledger, res.Outbound = st.Entities, st.Ledger, outbound(st)
	res.Effects = append(res.Effects, st.Log...)

	// fresh
	if err := c.reset(runs["fresh"], req.Before, nil); err != nil {
		return res, err
	}
	if _, err := c.apply(runs["fresh"], actions, seq(n), pins, &res.Observations); err != nil {
		return res, err
	}
	if st, err = c.get(runs["fresh"]); err != nil {
		return res, err
	}
	res.FreshAfter = st.Entities

	// negative control
	if len(negative) > 0 {
		if err := c.reset(runs["neg"], req.Before, nil); err != nil {
			return res, err
		}
		nap, err := c.apply(runs["neg"], negative, seq(len(negative)), nil, &res.Observations)
		if err != nil {
			return res, err
		}
		if st, err = c.get(runs["neg"]); err != nil {
			return res, err
		}
		res.NegativeAfter, res.NegativeLedger = st.Entities, st.Ledger
		res.NegativeRejections = append(nap.denied, nap.conflicts...)
		res.Outbound = append(res.Outbound, outbound(st)...)
	}

	// restart mid-plan, then re-delivery of the whole plan
	if err := c.reset(runs["restart"], req.Before, nil); err != nil {
		return res, err
	}
	if _, err := c.apply(runs["restart"], actions, seq((n+1)/2), pins, &res.Observations); err != nil {
		return res, err
	}
	if code, msg, err := c.post(runs["restart"], "/restart", map[string]any{}, nil); err != nil || code != 200 {
		return res, fmt.Errorf("lab restart failed: HTTP %d %s %v", code, msg, err)
	}
	if _, err := c.apply(runs["restart"], actions, seq(n), pins, &res.Observations); err != nil {
		return res, err
	}
	if st, err = c.get(runs["restart"]); err != nil {
		return res, err
	}
	res.RestartAfter, res.RestartLedger = st.Entities, st.Ledger

	// out of order
	if err := c.reset(runs["reorder"], req.Before, nil); err != nil {
		return res, err
	}
	rev := seq(n)
	sort.Sort(sort.Reverse(sort.IntSlice(rev)))
	rap, err := c.apply(runs["reorder"], actions, rev, pins, &res.Observations)
	if err != nil {
		return res, err
	}
	if st, err = c.get(runs["reorder"]); err != nil {
		return res, err
	}
	res.ReorderAfter, res.ReorderRejections = st.Entities, append(rap.denied, rap.conflicts...)

	// newer upstream version, then the plan made against the baseline version
	if err := c.reset(runs["conflict"], req.Before, nil); err != nil {
		return res, err
	}
	seen := map[string]bool{}
	for _, a := range actions {
		if seen[a.LogicalID] {
			continue
		}
		seen[a.LogicalID] = true
		if code, msg, err := c.post(runs["conflict"], "/upstream/"+url.PathEscape(a.LogicalID), map[string]any{}, nil); err != nil || code != 200 {
			return res, fmt.Errorf("lab upstream version bump failed: HTTP %d %s %v", code, msg, err)
		}
	}
	if st, err = c.get(runs["conflict"]); err != nil {
		return res, err
	}
	res.ConflictBase = st.Entities
	cfp, err := c.apply(runs["conflict"], actions, seq(n), pins, &res.Observations)
	if err != nil {
		return res, err
	}
	if st, err = c.get(runs["conflict"]); err != nil {
		return res, err
	}
	res.ConflictAfter, res.ConflictRejections = st.Entities, append(cfp.denied, cfp.conflicts...)
	return res, nil
}

// Experiment runs a controlled cause-injection trial: two runs provisioned with the same
// synthetic state, the target in its pre-fault (undelivered) state; the upstream event is
// delivered once with the typed fault injected and once without it (control).
func (r *Runner) Experiment(ctx context.Context, req service.LabExperimentRequest) (service.LabExperimentResult, error) {
	c, hs, err := r.open(ctx, req.Profile, req.Project, req.RunID)
	if err != nil {
		return service.LabExperimentResult{}, err
	}
	res := service.LabExperimentResult{Environment: hs.env(c.base)}
	if _, ok := hs.Faults[req.Fault]; !ok {
		return res, errfUnsupported("fault %s is not implemented by lab profile %s", req.Fault, req.Profile)
	}
	inj, ctl := req.RunID+"-injected", req.RunID+"-control"
	defer c.cleanup(inj)
	defer c.cleanup(ctl)
	type delivered struct {
		FaultAcknowledged bool `json:"fault_acknowledged"`
	}
	run := func(id, fault string) (pre, after []json.RawMessage, ack bool, out []service.LabOutbound, err error) {
		if err = c.reset(id, req.Entities, []string{req.Target}); err != nil {
			return
		}
		st, err := c.get(id)
		if err != nil {
			return
		}
		pre = st.Entities
		var d delivered
		code, msg, err := c.post(id, "/deliver/"+url.PathEscape(req.Target), map[string]any{"fault": fault, "params": req.Params}, &d)
		if err == nil && code != 200 {
			err = fmt.Errorf("lab delivery returned %d %s", code, msg)
		}
		if err != nil {
			return
		}
		res.Observations = append(res.Observations, fmt.Sprintf("%s deliver fault=%q → acknowledged %v", id, fault, d.FaultAcknowledged))
		if st, err = c.get(id); err != nil {
			return
		}
		return pre, st.Entities, d.FaultAcknowledged, outbound(st), nil
	}
	var ack, ctlAck bool
	var o1, o2 []service.LabOutbound
	if res.InjectedPre, res.InjectedAfter, ack, o1, err = run(inj, req.Fault); err != nil {
		return res, err
	}
	if res.ControlPre, res.ControlAfter, ctlAck, o2, err = run(ctl, ""); err != nil {
		return res, err
	}
	res.FaultAcknowledged, res.ControlFaultFree = ack, !ctlAck
	res.Outbound = append(o1, o2...)
	return res, nil
}

func errfUnsupported(format string, a ...any) error {
	return &service.Error{Code: service.CodeUnsupported, Status: 400, Message: fmt.Sprintf(format, a...)}
}
