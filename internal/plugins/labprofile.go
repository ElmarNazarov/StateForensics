package plugins

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// LabProfileName is the lab profile served by approved lab-adapter plugins.
const LabProfileName = "plugin-lab@1"

// LabResolver returns the approved, unrevoked lab-adapter manifest that declares the action
// adapter (the service checks approval, revocation and conformance).
type LabResolver func(ctx context.Context, adapter string) (domain.PluginManifest, error)

// LabProfile is an isolated lab profile (same HTTP protocol as compose-demo@1) whose actions
// are executed by sandboxed lab-adapter plugins. Run state lives only in this process; every
// outbound effect a plugin reports must target the mock sink, so a rehearsal never sends a
// real message.
type LabProfile struct {
	Host    *Host
	Resolve LabResolver
	MaxRuns int

	mu   sync.Mutex
	runs map[string]*labRun
}

type labRun struct {
	entities map[string]json.RawMessage
	order    []string
	ledger   map[string]int
	outbound []LabOutbound
	log      []string
}

func (p *LabProfile) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v1/lab")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && path == "/profile":
		labJSON(w, 200, map[string]any{"profile": LabProfileName, "outbound": "mock://outbox", "network": "isolated", "adapters": "approved lab-adapter plugins"})
	case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "reset" && validLabRun(parts[0]):
		p.reset(w, r, parts[0])
	case r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "actions" && validLabRun(parts[0]):
		p.action(w, r, parts[0], parts[2])
	case r.Method == http.MethodGet && len(parts) == 2 && parts[1] == "state" && validLabRun(parts[0]):
		p.state(w, parts[0])
	case r.Method == http.MethodDelete && len(parts) == 1 && validLabRun(parts[0]):
		p.mu.Lock()
		delete(p.runs, parts[0])
		p.mu.Unlock()
		w.WriteHeader(204)
	default:
		labJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
	}
}

func labJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func validLabRun(id string) bool {
	if id == "" || len(id) > 80 {
		return false
	}
	for _, c := range id {
		if !(c == '-' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func (p *LabProfile) reset(w http.ResponseWriter, r *http.Request, run string) {
	var body struct {
		Entities []json.RawMessage `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20)).Decode(&body); err != nil {
		labJSON(w, 400, map[string]string{"code": "INVALID_INPUT"})
		return
	}
	st := &labRun{entities: map[string]json.RawMessage{}, ledger: map[string]int{}, outbound: []LabOutbound{}, log: []string{}}
	for _, e := range body.Entities {
		var head struct {
			LogicalID string `json:"logical_id"`
		}
		if json.Unmarshal(e, &head) != nil || head.LogicalID == "" {
			labJSON(w, 400, map[string]string{"code": "INVALID_INPUT", "message": "entity without logical_id"})
			return
		}
		if _, dup := st.entities[head.LogicalID]; !dup {
			st.order = append(st.order, head.LogicalID)
		}
		st.entities[head.LogicalID] = e
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runs == nil {
		p.runs = map[string]*labRun{}
	}
	maxRuns := p.MaxRuns
	if maxRuns <= 0 {
		maxRuns = 256
	}
	if _, ok := p.runs[run]; !ok && len(p.runs) >= maxRuns {
		labJSON(w, 429, map[string]string{"code": "RESOURCE_LIMIT"})
		return
	}
	p.runs[run] = st
	labJSON(w, 200, map[string]any{"run": run, "entities": len(body.Entities)})
}

func (p *LabProfile) state(w http.ResponseWriter, run string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.runs[run]
	if !ok {
		labJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	ents := make([]json.RawMessage, 0, len(st.order))
	for _, id := range st.order {
		ents = append(ents, st.entities[id])
	}
	labJSON(w, 200, map[string]any{"entities": ents, "ledger": st.ledger, "outbound": st.outbound, "log": st.log})
}

func (p *LabProfile) action(w http.ResponseWriter, r *http.Request, run, adapter string) {
	var req struct {
		LogicalID      string            `json:"logical_id"`
		Params         map[string]string `json:"params"`
		IdempotencyKey string            `json:"idempotency_key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		labJSON(w, 400, map[string]string{"code": "INVALID_INPUT"})
		return
	}
	if strings.Contains(adapter, "direct") {
		labJSON(w, 403, map[string]string{"code": "POLICY_DENIED", "message": "direct state mutation is not an approved lab action"})
		return
	}
	m, err := p.Resolve(r.Context(), adapter)
	if err != nil {
		labJSON(w, 404, map[string]string{"code": "UNSUPPORTED", "message": "no approved lab-adapter plugin implements " + adapter})
		return
	}
	// One action at a time per profile: lab state transitions are sequential per run.
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.runs[run]
	if !ok {
		labJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	ent, ok := st.entities[req.LogicalID]
	if !ok {
		labJSON(w, 409, map[string]string{"code": "CONFLICT", "message": "entity not present in lab state"})
		return
	}
	applied := []string{}
	for k, n := range st.ledger {
		if n > 0 {
			applied = append(applied, k)
		}
	}
	in := LabActionInput{Adapter: adapter, LogicalID: req.LogicalID, Params: req.Params, IdempotencyKey: req.IdempotencyKey, Entity: ent, AppliedKeys: applied}
	if in.Params == nil {
		in.Params = map[string]string{}
	}
	out, err := p.Host.ApplyLabAction(r.Context(), m, in)
	if err != nil {
		pe, _ := AsError(err)
		switch {
		case pe != nil && pe.Code == CodeRefused && pe.PluginCode == "POLICY_DENIED":
			labJSON(w, 403, map[string]string{"code": "POLICY_DENIED", "message": "the plugin's lab policy denied " + adapter})
		case pe != nil && pe.Code == CodeRefused && pe.PluginCode == "CONFLICT":
			labJSON(w, 409, map[string]string{"code": "CONFLICT"})
		case pe != nil && pe.Code == CodeRefused:
			labJSON(w, 400, map[string]string{"code": pe.PluginCode})
		default:
			code := "PLUGIN_ERROR"
			if pe != nil {
				code = pe.Code
			}
			labJSON(w, 502, map[string]string{"code": code})
		}
		return
	}
	st.entities[req.LogicalID] = out.Entity
	if out.Applied && req.IdempotencyKey != "" {
		st.ledger[req.IdempotencyKey]++
	}
	st.outbound = append(st.outbound, out.Outbound...)
	st.log = append(st.log, out.Log...)
	labJSON(w, 200, map[string]any{"applied": out.Applied, "deduplicated": out.Deduplicated})
}

// StartLabProfile serves the profile on a loopback port and returns its base URL.
func StartLabProfile(p *LabProfile) (string, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: p}
	go srv.Serve(ln) //nolint:errcheck // closed via stop
	return "http://" + ln.Addr().String(), func() { _ = srv.Close() }, nil
}
