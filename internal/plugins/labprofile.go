package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/lab/sdk"
)

// LabProfileName is the lab profile served by approved lab-adapter plugins.
const LabProfileName = "plugin-lab@1"

// UpstreamSource is the lab-only source the profile writes when it simulates a newer
// upstream version of an entity (POST /upstream) without an authority source configured.
const UpstreamSource = "lab_upstream"

// LabResolver returns the approved, unrevoked lab-adapter manifest that declares the action
// adapter and is enabled for the project (the service checks approval, revocation,
// conformance and project restrictions).
type LabResolver func(ctx context.Context, project, adapter string) (domain.PluginManifest, error)

// LabLister lists the approved, unrevoked lab-adapter manifests (the handshake describes
// their actions as the profile's adapters).
type LabLister func(ctx context.Context) ([]domain.PluginManifest, error)

// LabProfile is an isolated lab profile speaking the same HTTP protocol as the built-in
// fixture profiles (compose-demo@1), whose actions are executed by sandboxed lab-adapter
// plugins. It enforces the same guards as the fixture service, in the host and not in the
// plugin: per-trial HMAC authentication and per-project run scoping, synthetic lab ids only,
// no direct-mutation or manual-correction adapters, ordering (After) and stale-precondition
// (PreconditionDigest) refusals, handler restart and newer-upstream-version runs. Run state
// lives only in this process; every outbound effect a plugin reports must target the mock
// sink, so a rehearsal never sends a real message.
type LabProfile struct {
	Host    *Host
	Resolve LabResolver
	List    LabLister
	// Secret verifies the runner's per-trial signatures (the runner's SF_LAB_SECRET); an
	// empty secret refuses every call except the handshake.
	Secret []byte
	// AuthoritySource is the source whose record version actions are pinned to; "" pins
	// the whole entity (every source).
	AuthoritySource string
	MaxRuns         int

	mu   sync.Mutex
	runs map[string]*labRun
}

type labRun struct {
	project  string
	entities map[string]json.RawMessage
	order    []string
	ledger   map[string]int
	acked    map[string]bool
	outbound []LabOutbound
	log      []string
	restarts int
	upstream int
}

// labEntityID is the shape of a synthetic lab logical id (as the fixture service requires).
var labEntityID = regexp.MustCompile(`^[a-z][a-z0-9_]*:lab-[0-9a-f]{16,64}$`)

// adapters describes every action of the approved lab-adapter plugins. Kind and idempotency
// are what the approved catalog declares; the plugin profile does not restate them.
func (p *LabProfile) adapters(ctx context.Context) (map[string]sdk.Spec, string, error) {
	out := map[string]sdk.Spec{}
	var ms []domain.PluginManifest
	if p.List != nil {
		var err error
		if ms, err = p.List(ctx); err != nil {
			return nil, "", err
		}
	}
	sort.Slice(ms, func(i, j int) bool { return ID(ms[i]) < ID(ms[j]) })
	h := sha256.New()
	for _, m := range ms {
		h.Write([]byte(ID(m) + "=" + m.Digest + "\n"))
		for _, a := range m.Actions {
			if refusedLabAdapter(a) {
				continue
			}
			if _, dup := out[a]; !dup {
				out[a] = sdk.Spec{ID: a, Idempotency: "declared-by-catalog", Description: "lab-adapter plugin " + ID(m)}
			}
		}
	}
	return out, "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// refusedLabAdapter reports adapters that are never executable in a lab: direct state
// mutation and manual correction.
func refusedLabAdapter(adapter string) bool {
	return strings.Contains(adapter, "direct") || strings.Contains(adapter, "manual")
}

func (p *LabProfile) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v1/lab")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if r.Method == http.MethodGet && path == "/profile" {
		p.describe(w, r)
		return
	}
	if !validLabRun(parts[0]) {
		labJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	project, ok := sdk.Authenticate(p.Secret, r, parts[0])
	if !ok {
		labJSON(w, 401, map[string]string{"code": "UNAUTHENTICATED", "message": "lab calls need a valid per-trial signature"})
		return
	}
	switch {
	case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "reset":
		p.reset(w, r, project, parts[0])
	case r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "actions":
		p.action(w, r, project, parts[0], parts[2])
	case r.Method == http.MethodGet && len(parts) == 2 && parts[1] == "state":
		p.withRun(w, project, parts[0], func(st *labRun) (int, any) { return 200, st.snapshot() })
	case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "restart":
		// Plugins keep no handler memory between calls: only the durable run state remains.
		p.withRun(w, project, parts[0], func(st *labRun) (int, any) {
			st.restarts++
			st.log = append(st.log, "restart")
			return 200, map[string]any{"restarts": st.restarts}
		})
	case r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "upstream":
		p.withRun(w, project, parts[0], func(st *labRun) (int, any) { return p.bump(st, parts[2]) })
	case r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "deliver":
		labJSON(w, 404, map[string]string{"code": "UNSUPPORTED", "message": LabProfileName + " implements no fault actions"})
	case r.Method == http.MethodDelete && len(parts) == 1:
		p.mu.Lock()
		if st, ok := p.runs[parts[0]]; ok && st.project == project {
			delete(p.runs, parts[0])
		}
		p.mu.Unlock()
		w.WriteHeader(204)
	default:
		labJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
	}
}

func (p *LabProfile) describe(w http.ResponseWriter, r *http.Request) {
	ads, fp, err := p.adapters(r.Context())
	if err != nil {
		labJSON(w, 503, map[string]string{"code": "UNAVAILABLE", "message": "approved lab-adapter plugins could not be listed"})
		return
	}
	labJSON(w, 200, map[string]any{"profile": LabProfileName, "outbound": "mock://outbox", "network": "isolated", "auth": sdk.AuthScheme,
		"fixture_version": LabProfileName + "+" + strings.TrimPrefix(fp, "sha256:")[:12], "authority_source": p.AuthoritySource, "fingerprint": fp,
		"adapters": ads, "faults": map[string]sdk.FaultSpec{}})
}

func labJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func validLabRun(id string) bool {
	if id == "" || len(id) > 120 {
		return false
	}
	for _, c := range id {
		if !(c == '-' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// withRun runs fn on the project's run under the lock; a run of another project is not
// found.
func (p *LabProfile) withRun(w http.ResponseWriter, project, id string, fn func(*labRun) (int, any)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.runs[id]
	if !ok || st.project != project {
		labJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	code, body := fn(st)
	labJSON(w, code, body)
}

func (st *labRun) snapshot() map[string]any {
	ents := make([]json.RawMessage, 0, len(st.order))
	for _, id := range st.order {
		ents = append(ents, st.entities[id])
	}
	return map[string]any{"entities": ents, "ledger": st.ledger, "outbound": st.outbound, "log": st.log, "restarts": st.restarts}
}

func (p *LabProfile) reset(w http.ResponseWriter, r *http.Request, project, run string) {
	var body struct {
		Entities []json.RawMessage `json:"entities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20)).Decode(&body); err != nil {
		labJSON(w, 400, map[string]string{"code": "INVALID_INPUT"})
		return
	}
	st := &labRun{project: project, entities: map[string]json.RawMessage{}, ledger: map[string]int{}, acked: map[string]bool{}, outbound: []LabOutbound{}, log: []string{}}
	for _, e := range body.Entities {
		var head struct {
			LogicalID string                     `json:"logical_id"`
			Parent    *string                    `json:"parent"`
			Sources   map[string]sdk.SourceState `json:"sources"`
		}
		if json.Unmarshal(e, &head) != nil || !labEntityID.MatchString(head.LogicalID) || (head.Parent != nil && !labEntityID.MatchString(*head.Parent)) {
			labJSON(w, 400, map[string]string{"code": "INVALID_INPUT", "message": "lab state must use synthetic lab ids (<type>:lab-<hex>)"})
			return
		}
		for _, s := range head.Sources {
			if len(s.Evidence) > 0 {
				labJSON(w, 400, map[string]string{"code": "INVALID_INPUT", "message": "lab state must not carry source evidence"})
				return
			}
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
	if old, ok := p.runs[run]; ok && old.project != project {
		labJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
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

// version is the authority version digest of a lab entity (the runner pins actions to it).
func (p *LabProfile) version(raw json.RawMessage) string {
	var e sdk.EntityView
	_ = json.Unmarshal(raw, &e)
	return sdk.VersionDigest(e, p.AuthoritySource)
}

// bump moves the entity to a newer upstream version: a lab-only version field in the
// authority source (or in the lab_upstream source when the whole entity is pinned). Fields
// the rules read are untouched; only the version digest moves.
func (p *LabProfile) bump(st *labRun, id string) (int, any) {
	raw, ok := st.entities[id]
	if !ok {
		return 409, map[string]string{"code": "CONFLICT", "message": "entity not present in lab state"}
	}
	var ent map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ent); err != nil {
		return 409, map[string]string{"code": "CONFLICT", "message": "entity is not a JSON object"}
	}
	srcs := map[string]map[string]json.RawMessage{}
	if b := ent["sources"]; len(b) > 0 && string(b) != "null" {
		if err := json.Unmarshal(b, &srcs); err != nil {
			return 409, map[string]string{"code": "CONFLICT", "message": "entity sources are malformed"}
		}
	}
	name := p.AuthoritySource
	if name == "" {
		name = UpstreamSource
	}
	src := srcs[name]
	if src == nil {
		src = map[string]json.RawMessage{"present": json.RawMessage("true")}
	}
	fields := map[string]json.RawMessage{}
	if b := src["fields"]; len(b) > 0 && string(b) != "null" {
		_ = json.Unmarshal(b, &fields)
	}
	st.upstream++
	fields["lab_upstream_version"], _ = json.Marshal(sdk.Str(strconv.Itoa(st.upstream)))
	src["fields"], _ = json.Marshal(fields)
	srcs[name] = src
	ent["sources"], _ = json.Marshal(srcs)
	st.entities[id], _ = json.Marshal(ent)
	st.log = append(st.log, "newer upstream version "+id)
	return 200, map[string]any{"version": p.version(st.entities[id])}
}

func (p *LabProfile) action(w http.ResponseWriter, r *http.Request, project, run, adapter string) {
	var req sdk.Action
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		labJSON(w, 400, map[string]string{"code": "INVALID_INPUT"})
		return
	}
	if refusedLabAdapter(adapter) {
		labJSON(w, 403, map[string]string{"code": "POLICY_DENIED", "message": "direct state mutation / manual correction is not an approved lab action"})
		return
	}
	m, err := p.Resolve(r.Context(), project, adapter)
	if err != nil {
		labJSON(w, 404, map[string]string{"code": "UNSUPPORTED", "message": "no approved lab-adapter plugin implements " + adapter + " for this project"})
		return
	}
	// One action at a time per profile: lab state transitions are sequential per run.
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.runs[run]
	if !ok || st.project != project {
		labJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	ent, ok := st.entities[req.LogicalID]
	if !ok {
		labJSON(w, 409, map[string]string{"code": "CONFLICT", "message": "entity not present in lab state"})
		return
	}
	// Host-enforced guards, before the plugin sees the action.
	for _, k := range req.After {
		if !st.acked[k] {
			labJSON(w, 409, map[string]string{"code": "CONFLICT", "message": "dependency " + k + " has not been applied; out-of-order delivery refused"})
			return
		}
	}
	if req.PreconditionDigest != "" && req.PreconditionDigest != p.version(ent) {
		labJSON(w, 409, map[string]string{"code": "CONFLICT", "message": "stale precondition: the entity moved to a newer version since the plan was made"})
		return
	}
	applied := []string{}
	for k, n := range st.ledger {
		if n > 0 {
			applied = append(applied, k)
		}
	}
	sort.Strings(applied)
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
			labJSON(w, 409, map[string]string{"code": "CONFLICT", "message": "the plugin refused " + adapter})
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
	if req.IdempotencyKey != "" {
		st.acked[req.IdempotencyKey] = true
		if out.Applied {
			st.ledger[req.IdempotencyKey]++
		}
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
