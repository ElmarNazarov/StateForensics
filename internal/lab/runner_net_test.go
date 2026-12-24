package lab

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stateforensics/stateforensics/internal/lab/sdk"
	"github.com/stateforensics/stateforensics/internal/service"
)

// serveFixture serves profile p on loopback and returns its port.
func serveFixture(t *testing.T, p *sdk.Profile) string {
	t.Helper()
	srv := httptest.NewServer(NewFixture(p, testSecret))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return u.Port()
}

// SF-FR-28 / SF-T-27: lab traffic never follows HTTP(S)_PROXY. With a proxy configured in
// the environment, a rehearsal against an allowlisted (non-loopback) lab host reaches the
// lab directly; the proxy sees nothing, so it can neither read trial tokens nor answer
// the isolation handshake.
func TestRunnerIgnoresProxyEnvironment(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		// A proxy that answers the handshake itself must never be consulted.
		_, _ = w.Write([]byte(`{"profile":"compose-demo@1","network":"isolated"}`))
	}))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	port := serveFixture(t, ComposeDemo())
	r := &Runner{Profiles_: map[string]string{Profile: "http://lab.internal:" + port}, HTTP: &http.Client{}, AllowHosts: []string{"lab.internal"}, Secret: testSecret,
		LookupIP: func(_ context.Context, host string) ([]net.IP, error) {
			if host != "lab.internal" {
				t.Errorf("unexpected lookup %s", host)
			}
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		}}
	info, err := r.Describe(context.Background(), Profile)
	if err != nil || info.Profile != Profile || len(info.Adapters) == 0 {
		t.Fatalf("describe through the allowlisted host: %+v %v", info, err)
	}
	if _, err := r.Rehearse(context.Background(), service.LabRequest{Project: "p1", Profile: Profile, RunID: "t1"}); err != nil {
		t.Fatalf("rehearse: %v", err)
	}
	if n := proxied.Load(); n != 0 {
		t.Fatalf("%d lab calls went through the environment proxy", n)
	}
}

// SF-FR-28 / SF-T-27: an allowlisted hostname that resolves to a public address (DNS
// rebinding) is refused before any connection; so is a mixed answer.
func TestRunnerRefusesRebindingToPublicAddress(t *testing.T) {
	for _, answer := range [][]string{{"203.0.113.10"}, {"10.0.0.5", "203.0.113.10"}} {
		var dialled atomic.Int32
		r := &Runner{Profiles_: map[string]string{Profile: "http://lab.internal:8099"}, HTTP: &http.Client{}, AllowHosts: []string{"lab.internal"}, Secret: testSecret,
			LookupIP: func(context.Context, string) ([]net.IP, error) {
				dialled.Add(1)
				out := []net.IP{}
				for _, a := range answer {
					out = append(out, net.ParseIP(a))
				}
				return out, nil
			}}
		_, err := r.Describe(context.Background(), Profile)
		if service.AsError(err).Code != service.CodePolicyDenied || !strings.Contains(err.Error(), "203.0.113.10") {
			t.Fatalf("answer %v: want POLICY_DENIED naming the public address, got %v", answer, err)
		}
		if dialled.Load() == 0 {
			t.Fatalf("answer %v: the address was never resolved and checked", answer)
		}
	}
}

// The address check: loopback names only to loopback, allowlisted names to loopback or
// private addresses, IP/CIDR entries to the addresses they cover.
func TestRunnerAddressPolicy(t *testing.T) {
	r := &Runner{AllowHosts: []string{"lab.internal", "198.51.100.0/24", "192.0.2.7"}}
	cases := []struct {
		host, ip string
		ok       bool
	}{
		{"localhost", "127.0.0.1", true},
		{"localhost", "10.0.0.1", false},
		{"lab.internal", "127.0.0.1", true},
		{"lab.internal", "10.1.2.3", true},
		{"lab.internal", "172.18.0.4", true},
		{"lab.internal", "203.0.113.10", false},
		{"lab.internal", "198.51.100.20", true},
		{"198.51.100.20", "198.51.100.20", true},
		{"192.0.2.7", "192.0.2.7", true},
		{"192.0.2.8", "192.0.2.8", false},
		{"10.0.0.9", "10.0.0.9", false}, // a private literal that is not allowlisted
		{"other.internal", "10.0.0.1", false},
	}
	for _, c := range cases {
		if got := r.allowedIP(c.host, net.ParseIP(c.ip)); got != c.ok {
			t.Errorf("%s → %s: allowed %v, want %v", c.host, c.ip, got, c.ok)
		}
	}
	if !r.isolatedHost("http://198.51.100.20:8099") || r.isolatedHost("http://203.0.113.1:8099") {
		t.Error("CIDR entries must admit covered literals only")
	}
}

// refusingProfile is compose-demo@1 whose compensation adapter is selected by the plan but
// refuses (409): nothing is above the approved quantity.
func refusingPlan() []byte {
	return []byte(`[{"kind":"replay_event","adapter":"warehouse.replay-reservation@1","logical_id":"order_line:lab-00000000000000b1","params":{},"idempotency_key":"k1"},
{"kind":"compensating_event","adapter":"warehouse.compensate-overallocation@1","logical_id":"order_line:lab-00000000000000b1","params":{},"idempotency_key":"k2","depends_on":[0]}]`)
}

func rawList(b []byte) []json.RawMessage {
	var out []json.RawMessage
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
}

// SF-FR-29 / SF-T-28: the runner records the main run's refusals and how many plan actions
// the lab acknowledged, so the oracle can refuse LAB_VERIFIED for a partly refused plan.
func TestRunnerRecordsRefusalsAndAcknowledgements(t *testing.T) {
	port := serveFixture(t, ComposeDemo())
	r := &Runner{Profiles_: map[string]string{Profile: "http://127.0.0.1:" + port}, HTTP: &http.Client{}, Secret: testSecret}
	ent := `{"logical_id":"order_line:lab-00000000000000b1","entity_type":"order_line","identity":"resolved","parent":null,"sources":{"erp":{"present":true,"fields":{"quantity":{"t":"dec","v":"10"}},"last_change":null,"history":[],"evidence":[],"order_basis":"offset"},"warehouse":{"present":true,"fields":{"reserved":{"t":"dec","v":"8"}},"last_change":null,"history":[],"evidence":[],"order_basis":"offset"}}}`
	actions, err := parse(rawList(refusingPlan()))
	if err != nil || len(actions) != 2 {
		t.Fatal(err)
	}
	res, err := r.Rehearse(context.Background(), service.LabRequest{Project: "p1", Profile: Profile, RunID: "t1", Before: rawList([]byte("[" + ent + "]")), Actions: rawList(refusingPlan())})
	if err != nil {
		t.Fatal(err)
	}
	if res.Acknowledged != 1 || len(res.Conflicts) != 1 || !strings.Contains(res.Conflicts[0], "nothing to compensate") {
		t.Fatalf("acknowledged %d, conflicts %v", res.Acknowledged, res.Conflicts)
	}
}
