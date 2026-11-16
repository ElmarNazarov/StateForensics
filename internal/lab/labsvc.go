// Package lab contains the isolated recovery lab: a fixture service implementing the
// compose-demo@1 profile (an order/reservation system with a warehouse handler) and the
// runner that rehearses typed actions against it. The lab never holds production
// credentials and every outbound effect goes to a mock sink (§8.5, §11).
package lab

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
)

// Value mirrors the engine's tagged canonical value.
type Value struct {
	T    string  `json:"t"`
	V    any     `json:"v,omitempty"`
	Unit *string `json:"unit,omitempty"`
}

type SourceState struct {
	Present    bool               `json:"present"`
	Fields     map[string]Value   `json:"fields"`
	LastChange *string            `json:"last_change"`
	History    []map[string]Value `json:"history"`
	Evidence   []json.RawMessage  `json:"evidence"`
	OrderBasis string             `json:"order_basis"`
}

type EntityView struct {
	LogicalID  string                 `json:"logical_id"`
	EntityType string                 `json:"entity_type"`
	Identity   string                 `json:"identity"`
	Parent     *string                `json:"parent"`
	Sources    map[string]SourceState `json:"sources"`
}

type Outbound struct {
	Channel string `json:"channel"`
	Target  string `json:"target"`
	Mocked  bool   `json:"mocked"`
}

type runState struct {
	Entities map[string]EntityView `json:"-"`
	Order    []string              `json:"-"`
	Ledger   map[string]int        `json:"ledger"`
	Outbound []Outbound            `json:"outbound"`
	Log      []string              `json:"log"`
}

// Fixture is the compose-demo@1 lab service. Runs are isolated namespaces created by reset.
type Fixture struct {
	mu   sync.Mutex
	runs map[string]*runState
	// MaxRuns bounds memory (resource quota).
	MaxRuns int
}

func NewFixture() *Fixture { return &Fixture{runs: map[string]*runState{}, MaxRuns: 256} }

const Profile = "compose-demo@1"

// Adapters implemented by this fixture. Direct field writes are refused by the lab policy.
var fixtureAdapters = map[string]string{
	"warehouse.replay-reservation@1": "replay the authoritative order event into the warehouse reservation handler (idempotent by key)",
	"warehouse.naive-redelivery@1":   "re-deliver the order event without idempotency (negative control)",
	"warehouse.recompute-view@1":     "recompute the warehouse projection from its own ledger",
}

func (f *Fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v1/lab")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && path == "/profile":
		writeJSON(w, 200, map[string]any{"profile": Profile, "adapters": fixtureAdapters, "outbound": "mock://outbox", "network": "isolated"})
	case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "reset":
		f.reset(w, r, parts[0])
	case r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "actions":
		f.action(w, r, parts[0], parts[2])
	case r.Method == http.MethodGet && len(parts) == 2 && parts[1] == "state":
		f.state(w, parts[0])
	case r.Method == http.MethodDelete && len(parts) == 1:
		f.mu.Lock()
		delete(f.runs, parts[0])
		f.mu.Unlock()
		w.WriteHeader(204)
	default:
		writeJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func validRun(id string) bool {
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

func (f *Fixture) reset(w http.ResponseWriter, r *http.Request, run string) {
	if !validRun(run) {
		writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT"})
		return
	}
	var body struct {
		Entities []EntityView `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20)).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT", "message": err.Error()})
		return
	}
	st := &runState{Entities: map[string]EntityView{}, Ledger: map[string]int{}, Outbound: []Outbound{}}
	for _, e := range body.Entities {
		st.Entities[e.LogicalID] = e
		st.Order = append(st.Order, e.LogicalID)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.runs[run]; !ok && len(f.runs) >= f.MaxRuns {
		writeJSON(w, 429, map[string]string{"code": "RESOURCE_LIMIT"})
		return
	}
	f.runs[run] = st
	writeJSON(w, 200, map[string]any{"run": run, "entities": len(body.Entities)})
}

func (f *Fixture) state(w http.ResponseWriter, run string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.runs[run]
	if !ok {
		writeJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	ents := make([]EntityView, 0, len(st.Order))
	for _, id := range st.Order {
		ents = append(ents, st.Entities[id])
	}
	writeJSON(w, 200, map[string]any{"entities": ents, "ledger": st.Ledger, "outbound": st.Outbound, "log": st.Log})
}

type actionReq struct {
	LogicalID      string            `json:"logical_id"`
	Params         map[string]string `json:"params"`
	IdempotencyKey string            `json:"idempotency_key"`
}

func (f *Fixture) action(w http.ResponseWriter, r *http.Request, run, adapter string) {
	var req actionReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT"})
		return
	}
	if strings.HasSuffix(adapter, "direct-set@1") || strings.Contains(adapter, "direct") {
		writeJSON(w, 403, map[string]string{"code": "POLICY_DENIED", "message": "direct state mutation is not an approved lab action"})
		return
	}
	if _, ok := fixtureAdapters[adapter]; !ok {
		writeJSON(w, 404, map[string]string{"code": "UNSUPPORTED", "message": "adapter not implemented by " + Profile})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.runs[run]
	if !ok {
		writeJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	ent, ok := st.Entities[req.LogicalID]
	if !ok {
		writeJSON(w, 409, map[string]string{"code": "CONFLICT", "message": "entity not present in lab state"})
		return
	}
	switch adapter {
	case "warehouse.replay-reservation@1":
		if req.IdempotencyKey == "" {
			writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT", "message": "idempotency_key required"})
			return
		}
		if st.Ledger[req.IdempotencyKey] > 0 {
			st.Log = append(st.Log, "dedup "+req.IdempotencyKey)
			writeJSON(w, 200, map[string]any{"applied": false, "deduplicated": true})
			return
		}
		erp, ok1 := ent.Sources["erp"]
		qty, ok2 := erp.Fields["quantity"]
		if !ok1 || !ok2 {
			writeJSON(w, 409, map[string]string{"code": "CONFLICT", "message": "authoritative order event not available"})
			return
		}
		wh := ent.Sources["warehouse"]
		if wh.Fields == nil {
			wh.Fields = map[string]Value{}
		}
		wh.Present = true
		wh.Fields["reserved"] = qty
		wh.History = append(wh.History, copyFields(wh.Fields))
		ent.Sources["warehouse"] = wh
		st.Ledger[req.IdempotencyKey]++
		st.Outbound = append(st.Outbound, Outbound{Channel: "reservation.updated", Target: "mock://outbox", Mocked: true})
		st.Log = append(st.Log, "replay "+req.LogicalID)
	case "warehouse.naive-redelivery@1":
		// The entity may have no warehouse state yet (missing reservation): start empty.
		if ent.Sources == nil {
			ent.Sources = map[string]SourceState{}
		}
		wh := ent.Sources["warehouse"]
		if wh.Fields == nil {
			wh.Fields = map[string]Value{}
		}
		wh.Present = true
		cur := wh.Fields["reserved"]
		add := req.Params["qty"]
		if add == "" {
			if q, ok := ent.Sources["erp"].Fields["quantity"]; ok {
				add = fmt.Sprint(q.V)
			}
		}
		sum, err := addDec(fmt.Sprint(cur.V), add)
		if err != nil {
			writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT", "message": err.Error()})
			return
		}
		wh.Fields["reserved"] = Value{T: "dec", V: sum, Unit: cur.Unit}
		wh.History = append(wh.History, copyFields(wh.Fields))
		ent.Sources["warehouse"] = wh
		st.Ledger[req.IdempotencyKey]++ // no dedup: duplicates show up in the ledger
		st.Log = append(st.Log, "naive redelivery "+req.LogicalID)
	case "warehouse.recompute-view@1":
		st.Log = append(st.Log, "recompute "+req.LogicalID)
	}
	st.Entities[req.LogicalID] = ent
	writeJSON(w, 200, map[string]any{"applied": true})
}

func copyFields(m map[string]Value) map[string]Value {
	out := make(map[string]Value, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func addDec(a, b string) (string, error) {
	x, ok := new(big.Rat).SetString(strings.TrimSpace(a))
	if !ok {
		x = new(big.Rat)
	}
	y, ok := new(big.Rat).SetString(strings.TrimSpace(b))
	if !ok {
		return "", fmt.Errorf("invalid decimal %q", b)
	}
	z := new(big.Rat).Add(x, y)
	if z.IsInt() {
		return z.Num().String(), nil
	}
	scale := max(fracDigits(a), fracDigits(b))
	return z.FloatString(scale), nil
}

func fracDigits(s string) int {
	if i := strings.IndexByte(s, '.'); i >= 0 {
		return len(s) - i - 1
	}
	return 0
}
