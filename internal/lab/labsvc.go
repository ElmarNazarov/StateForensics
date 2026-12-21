// Package lab contains the isolated recovery lab: a fixture service that serves one lab
// profile built on the approved-action SDK (internal/lab/sdk) — compose-demo@1 (an ERP order
// line / warehouse reservation system) or shipping-demo@1 (an order / shipping system) — and
// the runner that rehearses typed actions and cause-injection experiments against it. The
// lab never holds production credentials, accepts only synthetic tokenized state, and every
// outbound effect goes to a mock sink (§8.5, §11).
package lab

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/stateforensics/stateforensics/internal/lab/sdk"
)

// Types shared with the SDK (kept as aliases for existing callers).
type (
	Value       = sdk.Value
	SourceState = sdk.SourceState
	EntityView  = sdk.EntityView
	Outbound    = sdk.Outbound
)

// Authentication of runner → lab calls: every call except the profile handshake carries
// X-SF-Lab-Project, X-SF-Lab-Trial and Authorization: Bearer hex(HMAC-SHA256(secret,
// "sf-lab/v1\n"+project+"\n"+trial)). A run id must start with "<trial>-", and a run is
// visible only to the project that created it.
const (
	HeaderProject = "X-SF-Lab-Project"
	HeaderTrial   = "X-SF-Lab-Trial"
	AuthScheme    = "hmac-sha256/sf-lab/v1"
)

// Sign returns the per-trial bearer token.
func Sign(secret []byte, project, trial string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("sf-lab/v1\n" + project + "\n" + trial))
	return hex.EncodeToString(m.Sum(nil))
}

// labID is the shape of a synthetic lab logical id (<entity type>:lab-<hex>): the lab refuses
// any other id, so a real business key cannot be provisioned by mistake.
var labID = regexp.MustCompile(`^[a-z][a-z0-9_]*:lab-[0-9a-f]{16,64}$`)

// Fixture serves one lab profile. Runs are isolated namespaces created by reset.
type Fixture struct {
	profile *sdk.Profile
	secret  []byte
	mu      sync.Mutex
	runs    map[string]*sdk.Run
	// MaxRuns bounds memory (resource quota); MaxRunsPerProject bounds one project's share.
	MaxRuns           int
	MaxRunsPerProject int
	// MaxEntities bounds one run's provisioned state.
	MaxEntities int
}

// NewFixture serves profile p; calls must be signed with secret (an empty secret refuses
// every call except the handshake).
func NewFixture(p *sdk.Profile, secret []byte) *Fixture {
	return &Fixture{profile: p, secret: secret, runs: map[string]*sdk.Run{}, MaxRuns: 256, MaxRunsPerProject: 64, MaxEntities: 2000}
}

func (f *Fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v1/lab")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if r.Method == http.MethodGet && path == "/profile" {
		d := f.profile.Describe()
		d["outbound"], d["network"], d["auth"] = "mock://outbox", "isolated", AuthScheme
		writeJSON(w, 200, d)
		return
	}
	project, ok := f.authenticate(r, parts[0])
	if !ok {
		writeJSON(w, 401, map[string]string{"code": "UNAUTHENTICATED", "message": "lab calls need a valid per-trial signature"})
		return
	}
	switch {
	case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "reset":
		f.reset(w, r, project, parts[0])
	case r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "actions":
		f.action(w, r, project, parts[0], parts[2])
	case r.Method == http.MethodGet && len(parts) == 2 && parts[1] == "state":
		f.withRun(w, project, parts[0], func(run *sdk.Run) (int, any) { return 200, snapshot(run) })
	case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "restart":
		f.withRun(w, project, parts[0], func(run *sdk.Run) (int, any) { run.Restart(); return 200, map[string]any{"restarts": run.Restarts} })
	case r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "upstream":
		f.withRun(w, project, parts[0], func(run *sdk.Run) (int, any) {
			ent, ok := run.Entities[parts[2]]
			if !ok {
				return 409, map[string]string{"code": "CONFLICT", "message": "entity not present in lab state"}
			}
			if err := f.profile.Bump(run, ent); err != nil {
				return sdk.Status(err), map[string]string{"code": "CONFLICT", "message": err.Error()}
			}
			return 200, map[string]any{"version": sdk.VersionDigest(*ent, f.profile.AuthoritySource)}
		})
	case r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "deliver":
		var body struct {
			Fault  string            `json:"fault"`
			Params map[string]string `json:"params"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT"})
			return
		}
		if body.Fault != "" {
			if _, ok := f.profile.Fault(body.Fault); !ok {
				writeJSON(w, 404, map[string]string{"code": "UNSUPPORTED", "message": "fault not implemented by " + f.profile.Name})
				return
			}
		}
		f.withRun(w, project, parts[0], func(run *sdk.Run) (int, any) {
			ent, ok := run.Entities[parts[2]]
			if !ok {
				return 409, map[string]string{"code": "CONFLICT", "message": "entity not present in lab state"}
			}
			injected, err := f.profile.Deliver(run, ent, body.Params, body.Fault)
			if err != nil {
				return sdk.Status(err), map[string]string{"code": "CONFLICT", "message": err.Error()}
			}
			return 200, map[string]any{"fault_acknowledged": injected, "fault": body.Fault}
		})
	case r.Method == http.MethodDelete && len(parts) == 1:
		f.mu.Lock()
		if run, ok := f.runs[parts[0]]; ok && run.Project == project {
			delete(f.runs, parts[0])
		}
		f.mu.Unlock()
		w.WriteHeader(204)
	default:
		writeJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
	}
}

// authenticate checks the per-trial signature and that the run belongs to the trial.
func (f *Fixture) authenticate(r *http.Request, run string) (string, bool) {
	project, trial := r.Header.Get(HeaderProject), r.Header.Get(HeaderTrial)
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if len(f.secret) == 0 || project == "" || trial == "" || tok == "" || !strings.HasPrefix(run, trial+"-") {
		return "", false
	}
	want := Sign(f.secret, project, trial)
	return project, hmac.Equal([]byte(tok), []byte(want))
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func validRun(id string) bool {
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

// withRun runs fn on the project's run under the lock. A run of another project is
// reported as not found.
func (f *Fixture) withRun(w http.ResponseWriter, project, id string, fn func(*sdk.Run) (int, any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, ok := f.runs[id]
	if !ok || run.Project != project {
		writeJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	code, body := fn(run)
	writeJSON(w, code, body)
}

func snapshot(run *sdk.Run) map[string]any {
	ents := make([]sdk.EntityView, 0, len(run.Order))
	for _, id := range run.Order {
		ents = append(ents, *run.Entities[id])
	}
	return map[string]any{"entities": ents, "ledger": run.Ledger, "outbound": run.Outbound, "log": run.Log, "faults": run.Faults, "restarts": run.Restarts}
}

func (f *Fixture) reset(w http.ResponseWriter, r *http.Request, project, id string) {
	if !validRun(id) {
		writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT"})
		return
	}
	var body struct {
		Entities []sdk.EntityView `json:"entities"`
		// PreFault provisions the entities listed in pre_fault in their undelivered state.
		PreFault []string `json:"pre_fault"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20)).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT", "message": err.Error()})
		return
	}
	if len(body.Entities) > f.MaxEntities {
		writeJSON(w, 429, map[string]string{"code": "RESOURCE_LIMIT", "message": "too many entities for one lab run"})
		return
	}
	pre := map[string]bool{}
	for _, id := range body.PreFault {
		pre[id] = true
	}
	run := sdk.NewRun(project)
	for _, e := range body.Entities {
		// Only synthetic, tokenized state: lab ids, no source evidence.
		if !labID.MatchString(e.LogicalID) || (e.Parent != nil && !labID.MatchString(*e.Parent)) {
			writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT", "message": "lab state must use synthetic lab ids (<type>:lab-<hex>)"})
			return
		}
		for _, st := range e.Sources {
			if len(st.Evidence) > 0 {
				writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT", "message": "lab state must not carry source evidence"})
				return
			}
		}
		c := e.Clone()
		if pre[c.LogicalID] {
			c = f.profile.PreFault(c)
		}
		run.Entities[c.LogicalID] = &c
		run.Order = append(run.Order, c.LogicalID)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if old, ok := f.runs[id]; ok && old.Project != project {
		writeJSON(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	if _, ok := f.runs[id]; !ok {
		mine := 0
		for _, x := range f.runs {
			if x.Project == project {
				mine++
			}
		}
		if len(f.runs) >= f.MaxRuns || mine >= f.MaxRunsPerProject {
			writeJSON(w, 429, map[string]string{"code": "RESOURCE_LIMIT"})
			return
		}
	}
	f.runs[id] = run
	writeJSON(w, 200, map[string]any{"run": id, "entities": len(body.Entities)})
}

func (f *Fixture) action(w http.ResponseWriter, r *http.Request, project, id, adapter string) {
	var a sdk.Action
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&a); err != nil {
		writeJSON(w, 400, map[string]string{"code": "INVALID_INPUT"})
		return
	}
	f.withRun(w, project, id, func(run *sdk.Run) (int, any) {
		res, err := sdk.Apply(f.profile, run, adapter, a)
		if err != nil {
			code := "CONFLICT"
			var e *sdk.Error
			if ok := asErr(err, &e); ok {
				code = e.Code
			}
			return sdk.Status(err), map[string]string{"code": code, "message": err.Error()}
		}
		return 200, res
	})
}

func asErr(err error, target **sdk.Error) bool {
	e, ok := err.(*sdk.Error)
	if ok {
		*target = e
	}
	return ok
}
