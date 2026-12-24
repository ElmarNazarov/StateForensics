package lab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stateforensics/stateforensics/internal/service"
)

// storeLabProxy forwards to a lab fixture and fails the failAt-th call, either with an HTTP
// error status or by dropping the connection.
type storeLabProxy struct {
	inner  http.Handler
	failAt int
	drop   bool
	mu     sync.Mutex
	calls  []string
}

func (p *storeLabProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.calls = append(p.calls, r.Method+" "+r.URL.Path)
	n := len(p.calls)
	p.mu.Unlock()
	if n == p.failAt {
		if p.drop {
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					_ = c.Close()
					return
				}
			}
		}
		writeJSON(w, 500, map[string]string{"code": "INTERNAL", "message": "injected lab failure"})
		return
	}
	p.inner.ServeHTTP(w, r)
}

// seen returns a copy of the calls received so far (the handler runs on server goroutines).
func (p *storeLabProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

func storeLabRunner(t *testing.T, p *storeLabProxy) *Runner {
	t.Helper()
	p.inner = NewFixture(Fixtures()[Profile](), testSecret)
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return &Runner{Profiles_: map[string]string{Profile: srv.URL}, HTTP: &http.Client{}, Secret: testSecret}
}

func storeRehearsal(t *testing.T) service.LabRequest {
	target := orderLine("00000000000000a1", "10", "8", map[string]string{"allocated": "10"})
	control := orderLine("00000000000000a2", "7", "7", nil)
	return service.LabRequest{Project: "p1", Profile: Profile, RunID: "trl_1", Before: rawViews(t, target, control),
		Actions: []json.RawMessage{
			rawAction(t, "replay_event", "warehouse.replay-reservation@1", target.LogicalID, "k1", nil),
			rawAction(t, "recompute_view", "warehouse.recompute-view@1", target.LogicalID, "k2", nil, 0),
		},
		Negative: []json.RawMessage{rawAction(t, "compensating_event", "warehouse.naive-redelivery@1", target.LogicalID, "n1", map[string]string{"qty": "10"})}}
}

func storeExperiment(t *testing.T) service.LabExperimentRequest {
	target := orderLine("00000000000000a1", "10", "8", nil)
	control := orderLine("00000000000000a2", "7", "7", nil)
	return service.LabExperimentRequest{Project: "p1", Profile: Profile, RunID: "exp_1", Entities: rawViews(t, target, control),
		Target: target.LogicalID, Fault: "handler_failure", Params: map[string]string{"expected": "10"}}
}

// A rehearsal or experiment whose lab call fails at any step (an error status or a dropped
// connection) is reported as failed, never as a partial result (SF-FR-29); failing run
// cleanup is best effort and does not fail the trial.
func TestStoreLabRunnerFailsOnAnyLabCallFailure(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"rehearse", "experiment"} {
		do := func(r *Runner) error {
			if kind == "rehearse" {
				_, err := r.Rehearse(ctx, storeRehearsal(t))
				return err
			}
			_, err := r.Experiment(ctx, storeExperiment(t))
			return err
		}
		clean := &storeLabProxy{}
		if err := do(storeLabRunner(t, clean)); err != nil {
			t.Fatalf("%s without failures: %v", kind, err)
		}
		cleanCalls := clean.seen()
		if len(cleanCalls) < 5 {
			t.Fatalf("%s made only %d lab calls", kind, len(cleanCalls))
		}
		for i, call := range cleanCalls {
			for _, drop := range []bool{false, true} {
				p := &storeLabProxy{failAt: i + 1, drop: drop}
				err := do(storeLabRunner(t, p))
				if strings.HasPrefix(call, http.MethodDelete) {
					if err != nil {
						t.Errorf("%s: failed cleanup %q (drop=%v) must not fail the trial: %v", kind, call, drop, err)
					}
					continue
				}
				// The HTTP client transparently retries an idempotent GET whose reused connection
				// was dropped; a retried call that then succeeded is a complete answer.
				calls := p.seen()
				retried := drop && strings.HasPrefix(call, http.MethodGet) && len(calls) > i+1 && calls[i+1] == call
				if err == nil && !retried {
					t.Errorf("%s: failure of call %d %q (drop=%v) was not reported", kind, i+1, call, drop)
				}
			}
		}
	}
}

// The lab fixture validates run ids, bodies and targets of every operation.
func TestStoreLabFixtureRejectsInvalidCalls(t *testing.T) {
	f := NewFixture(Fixtures()[Profile](), testSecret)
	f.MaxEntities = 2
	target := orderLine("00000000000000a1", "10", "8", nil)
	if rec := post(t, f, "/v1/lab/t1-a/reset", map[string]any{"entities": rawViews(t, target)}); rec.Code != 200 {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
	raw := func(method, path, body string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(HeaderProject, "p1")
		req.Header.Set(HeaderTrial, "t1")
		req.Header.Set("Authorization", "Bearer "+Sign(testSecret, "p1", "t1"))
		f.ServeHTTP(rec, req)
		return rec.Code
	}
	missing := "order_line:lab-00000000000000ff"
	for _, c := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"bad run id", "POST", "/v1/lab/t1-bad!id/reset", "{}", 400},
		{"long run id", "POST", "/v1/lab/t1-" + strings.Repeat("x", 120) + "/reset", "{}", 400},
		{"reset body", "POST", "/v1/lab/t1-a/reset", "{", 400},
		{"too many entities", "POST", "/v1/lab/t1-b/reset", `{"entities":[{},{},{}]}`, 429},
		{"action body", "POST", "/v1/lab/t1-a/actions/warehouse.replay-reservation@1", "{", 400},
		{"upstream missing entity", "POST", "/v1/lab/t1-a/upstream/" + missing, "{}", 409},
		{"deliver body", "POST", "/v1/lab/t1-a/deliver/" + target.LogicalID, "{", 400},
		{"deliver unknown fault", "POST", "/v1/lab/t1-a/deliver/" + target.LogicalID, `{"fault":"clock_skew"}`, 404},
		{"deliver missing entity", "POST", "/v1/lab/t1-a/deliver/" + missing, `{}`, 409},
		{"deliver without expected", "POST", "/v1/lab/t1-a/deliver/" + target.LogicalID, `{"fault":"handler_failure"}`, 400},
		{"deliver partial of one", "POST", "/v1/lab/t1-a/deliver/" + target.LogicalID, `{"fault":"partial_failure","params":{"expected":"1"}}`, 409},
		{"unknown route", "PUT", "/v1/lab/t1-a/state", "", 404},
	} {
		if got := raw(c.method, c.path, c.body); got != c.want {
			t.Errorf("%s: want %d, got %d", c.name, c.want, got)
		}
	}
}
