package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/stateforensics/stateforensics/internal/service"
)

// Runner rehearses plans against lab profiles reachable over HTTP. Each profile is an
// isolated fixture deployment; the runner refuses non-loopback/non-lab hosts unless listed.
type Runner struct {
	Profiles_ map[string]string // profile → base URL
	HTTP      *http.Client
}

// StartInProcess serves the compose-demo@1 fixture on a loopback port (local mode) and
// returns a runner bound to it.
func StartInProcess() (*Runner, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	srv := &http.Server{Handler: http.StripPrefix("", NewFixture())}
	go srv.Serve(ln) //nolint:errcheck // closed via stop
	r := &Runner{Profiles_: map[string]string{Profile: "http://" + ln.Addr().String()}, HTTP: &http.Client{}}
	return r, func() { _ = srv.Close() }, nil
}

func (r *Runner) Profiles() []string {
	out := []string{}
	for p := range r.Profiles_ {
		out = append(out, p)
	}
	return out
}

func (r *Runner) call(ctx context.Context, method, base, path string, body any, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

type labState struct {
	Entities []json.RawMessage `json:"entities"`
	Ledger   map[string]int    `json:"ledger"`
	Outbound []Outbound        `json:"outbound"`
	Log      []string          `json:"log"`
}

type proposed struct {
	Kind           string            `json:"kind"`
	Adapter        string            `json:"adapter"`
	LogicalID      string            `json:"logical_id"`
	Params         map[string]string `json:"params"`
	IdempotencyKey string            `json:"idempotency_key"`
}

func (r *Runner) apply(ctx context.Context, base, run string, actions []json.RawMessage, obs *[]string, rejections *[]string) error {
	for i, raw := range actions {
		var a proposed
		if err := json.Unmarshal(raw, &a); err != nil {
			return err
		}
		code, err := r.call(ctx, http.MethodPost, base, "/v1/lab/"+run+"/actions/"+url.PathEscape(a.Adapter), map[string]any{"logical_id": a.LogicalID, "params": a.Params, "idempotency_key": a.IdempotencyKey}, nil)
		if err != nil {
			return err
		}
		*obs = append(*obs, fmt.Sprintf("%s action %d %s → HTTP %d", run, i, a.Adapter, code))
		if code == 403 && rejections != nil {
			*rejections = append(*rejections, fmt.Sprintf("action %d: lab policy denied %s", i, a.Adapter))
		} else if code >= 300 && code != 403 {
			return fmt.Errorf("lab adapter %s returned %d", a.Adapter, code)
		}
	}
	return nil
}

// Rehearse performs: baseline reset → apply → repeat (idempotence) ; fresh reset → apply ;
// negative control reset → apply. Every run uses its own isolated namespace.
func (r *Runner) Rehearse(ctx context.Context, req service.LabRequest) (service.LabResult, error) {
	base, ok := r.Profiles_[req.Profile]
	if !ok {
		return service.LabResult{}, service.Invalid("unknown lab profile %q", req.Profile)
	}
	if !strings.HasPrefix(base, "http://127.0.0.1") && !strings.HasPrefix(base, "http://localhost") && !strings.Contains(base, "lab") {
		return service.LabResult{}, service.Denied("lab profile endpoint is not an isolated lab host")
	}
	res := service.LabResult{Profile: req.Profile}
	reset := func(run string) error {
		code, err := r.call(ctx, http.MethodPost, base, "/v1/lab/"+run+"/reset", map[string]any{"entities": req.Before}, nil)
		if err == nil && code != 200 {
			err = fmt.Errorf("lab reset returned %d", code)
		}
		return err
	}
	get := func(run string) (labState, error) {
		var st labState
		code, err := r.call(ctx, http.MethodGet, base, "/v1/lab/"+run+"/state", nil, &st)
		if err == nil && code != 200 {
			err = fmt.Errorf("lab state returned %d", code)
		}
		return st, err
	}
	cleanup := func(run string) {
		_, _ = r.call(context.WithoutCancel(ctx), http.MethodDelete, base, "/v1/lab/"+run, nil, nil)
	}
	main, fresh, neg := req.RunID+"-main", req.RunID+"-fresh", req.RunID+"-neg"
	defer cleanup(main)
	defer cleanup(fresh)
	defer cleanup(neg)

	if err := reset(main); err != nil {
		return res, err
	}
	if err := r.apply(ctx, base, main, req.Actions, &res.Observations, &res.PolicyRejections); err != nil {
		return res, err
	}
	st, err := get(main)
	if err != nil {
		return res, err
	}
	res.After = st.Entities
	if err := r.apply(ctx, base, main, req.Actions, &res.Observations, nil); err != nil {
		return res, err
	}
	st, err = get(main)
	if err != nil {
		return res, err
	}
	res.IdempotentAfter, res.Ledger = st.Entities, st.Ledger
	for _, o := range st.Outbound {
		res.Outbound = append(res.Outbound, service.LabOutbound{Channel: o.Channel, Target: o.Target, Mocked: o.Mocked})
	}
	res.Effects = append(res.Effects, st.Log...)

	if err := reset(fresh); err != nil {
		return res, err
	}
	if err := r.apply(ctx, base, fresh, req.Actions, &res.Observations, nil); err != nil {
		return res, err
	}
	if st, err = get(fresh); err != nil {
		return res, err
	}
	res.FreshAfter = st.Entities

	if len(req.Negative) > 0 {
		if err := reset(neg); err != nil {
			return res, err
		}
		if err := r.apply(ctx, base, neg, req.Negative, &res.Observations, nil); err != nil {
			return res, err
		}
		if st, err = get(neg); err != nil {
			return res, err
		}
		res.NegativeAfter = st.Entities
	}
	return res, nil
}
