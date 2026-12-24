// Package sdk is the approved-action SDK of the isolated recovery lab. A lab fixture profile
// implements typed action adapters (one per approved catalog adapter id) and typed fault
// actions (for controlled cause-injection experiments) against an in-memory, synthetic
// system model. Adapters only ever see synthetic, tokenized lab state; they have no route to
// any production system and every outbound effect is a mock record (§8.5, §11).
//
// The fixture service (internal/lab) owns runs, authentication and HTTP; a profile only
// supplies adapters, faults and the delivery/version semantics of its system.
package sdk

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strings"
)

// Value mirrors the engine's tagged canonical value.
type Value struct {
	T    string  `json:"t"`
	V    any     `json:"v,omitempty"`
	Unit *string `json:"unit,omitempty"`
}

// MarshalJSON omits v only when it is absent (nil), so a false boolean or an empty string
// keeps its value on the way back to the engine.
func (v Value) MarshalJSON() ([]byte, error) {
	m := map[string]any{"t": v.T}
	if v.V != nil {
		m["v"] = v.V
	}
	if v.Unit != nil {
		m["unit"] = *v.Unit
	}
	return json.Marshal(m)
}

// Dec builds a decimal value.
func Dec(s string) Value { return Value{T: "dec", V: s} }

// Str builds a string value.
func Str(s string) Value { return Value{T: "str", V: s} }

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

// Field returns source.field of the entity, if present.
func (e *EntityView) Field(source, field string) (Value, bool) {
	st, ok := e.Sources[source]
	if !ok || st.Fields == nil {
		return Value{}, false
	}
	v, ok := st.Fields[field]
	return v, ok && v.T != "absent" && v.T != "null"
}

// Text returns source.field as text ("" when absent).
func (e *EntityView) Text(source, field string) string {
	v, ok := e.Field(source, field)
	if !ok || v.V == nil {
		return ""
	}
	return fmt.Sprint(v.V)
}

// Set writes source.field (creating the source state) and appends a history entry.
func (e *EntityView) Set(source, field string, v Value) {
	if e.Sources == nil {
		e.Sources = map[string]SourceState{}
	}
	st := e.Sources[source]
	if st.Fields == nil {
		st.Fields = map[string]Value{}
	}
	st.Present = true
	st.Fields[field] = v
	h := make(map[string]Value, len(st.Fields))
	for k, x := range st.Fields {
		h[k] = x
	}
	st.History = append(st.History, h)
	if st.Evidence == nil {
		st.Evidence = []json.RawMessage{}
	}
	if st.OrderBasis == "" {
		st.OrderBasis = "offset"
	}
	e.Sources[source] = st
}

// Clone deep-copies the entity (fields and history).
func (e EntityView) Clone() EntityView {
	b, _ := json.Marshal(e)
	var out EntityView
	_ = json.Unmarshal(b, &out)
	return out
}

// VersionDigest identifies the version of an entity's record in one source (its fields).
// Plans carry the authority digest they were made against; a keyed adapter refuses a stale
// action after a newer upstream version (409) instead of applying old values.
// With source "" (a profile that does not know which source is authoritative, such as
// plugin-lab@1) it covers the fields of every source.
func VersionDigest(e EntityView, source string) string {
	srcs := []string{source}
	if source == "" {
		srcs = srcs[:0]
		for s := range e.Sources {
			srcs = append(srcs, s)
		}
		sort.Strings(srcs)
	}
	h := sha256.New()
	for _, s := range srcs {
		st := e.Sources[s]
		keys := make([]string, 0, len(st.Fields))
		for k := range st.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if source == "" {
			fmt.Fprintf(h, "[%s]\n", s)
		}
		for _, k := range keys {
			b, _ := json.Marshal(st.Fields[k])
			fmt.Fprintf(h, "%s=%s\n", k, b)
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// AddDec adds two decimal strings exactly ("" counts as 0 for a).
func AddDec(a, b string) (string, error) {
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
	return z.FloatString(max(fracDigits(a), fracDigits(b))), nil
}

// CmpDec compares two decimal strings (invalid strings count as 0).
func CmpDec(a, b string) int {
	x, ok := new(big.Rat).SetString(strings.TrimSpace(a))
	if !ok {
		x = new(big.Rat)
	}
	y, ok := new(big.Rat).SetString(strings.TrimSpace(b))
	if !ok {
		y = new(big.Rat)
	}
	return x.Cmp(y)
}

func fracDigits(s string) int {
	if i := strings.IndexByte(s, '.'); i >= 0 {
		return len(s) - i - 1
	}
	return 0
}

// Run is one isolated lab namespace. Entities, Order, Ledger, Acked, Outbound and Log are
// durable (they survive a handler restart); Processed is the handlers' in-memory state and is
// lost on restart.
type Run struct {
	Project  string
	Entities map[string]*EntityView
	Order    []string
	// Ledger counts accepted effects per idempotency key (must stay ≤ 1 for a safe plan).
	Ledger map[string]int
	// Acked holds the keys of every accepted action (applied or a no-op), durable.
	Acked     map[string]bool
	Processed map[string]bool
	Outbound  []Outbound
	Log       []string
	Faults    []string
	Restarts  int
}

func NewRun(project string) *Run {
	return &Run{Project: project, Entities: map[string]*EntityView{}, Ledger: map[string]int{}, Acked: map[string]bool{}, Processed: map[string]bool{}, Outbound: []Outbound{}, Log: []string{}}
}

// Restart simulates a handler crash/restart: in-memory state is lost, durable state stays.
func (r *Run) Restart() {
	r.Processed = map[string]bool{}
	r.Restarts++
	r.Log = append(r.Log, "restart")
}

// Effect records one accepted state-changing effect under key.
func (r *Run) Effect(key, log string) {
	r.Ledger[key]++
	r.Acked[key] = true
	r.Log = append(r.Log, log)
}

// Noop records an accepted action that changed nothing (natural idempotence, deduplication).
func (r *Run) Noop(key, log string) {
	r.Acked[key] = true
	r.Log = append(r.Log, log)
}

// Notify records a mocked outbound notification.
func (r *Run) Notify(channel string) {
	r.Outbound = append(r.Outbound, Outbound{Channel: channel, Target: "mock://outbox", Mocked: true})
}

// Action is one typed action delivered to an adapter.
type Action struct {
	LogicalID      string            `json:"logical_id"`
	Params         map[string]string `json:"params"`
	IdempotencyKey string            `json:"idempotency_key"`
	// PreconditionDigest is the VersionDigest of the profile's authority source the plan was
	// made against ("" when the caller does not pin a version).
	PreconditionDigest string `json:"precondition_digest,omitempty"`
	// After lists idempotency keys of actions this one depends on; an adapter refuses the
	// action (409) until every one of them was accepted.
	After []string `json:"after,omitempty"`
}

// Result of an accepted action.
type Result struct {
	Applied      bool   `json:"applied"`
	Deduplicated bool   `json:"deduplicated,omitempty"`
	Note         string `json:"note,omitempty"`
}

// Error is a typed refusal: Denied (403, policy), Conflict (409, stale/ordering/state) or
// Invalid (400).
type Error struct {
	Status int
	Code   string
	Msg    string
}

func (e *Error) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Msg) }

func Denied(format string, a ...any) error {
	return &Error{Status: 403, Code: "POLICY_DENIED", Msg: fmt.Sprintf(format, a...)}
}
func Conflict(format string, a ...any) error {
	return &Error{Status: 409, Code: "CONFLICT", Msg: fmt.Sprintf(format, a...)}
}
func Invalid(format string, a ...any) error {
	return &Error{Status: 400, Code: "INVALID_INPUT", Msg: fmt.Sprintf(format, a...)}
}

// Spec describes an adapter to the runner and the catalog.
type Spec struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Idempotency string `json:"idempotency"` // keyed | natural | unknown
	Description string `json:"description"`
	// NegativeControl marks a known-unsafe adapter kept for negative controls and contract
	// tests; it is never a valid plan action.
	NegativeControl bool `json:"negative_control,omitempty"`
}

// Adapter is a typed lab action adapter. Apply runs against the run's synthetic state only.
type Adapter interface {
	Spec() Spec
	Apply(run *Run, ent *EntityView, a Action) (Result, error)
}

// FaultSpec is a typed lab fault action for cause-injection experiments.
type FaultSpec struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	// Hypotheses lists the hypothesis kinds the fault tests (graph hypothesis kinds).
	Hypotheses []string `json:"hypotheses"`
}

// Profile is a lab fixture profile.
type Profile struct {
	Name           string
	FixtureVersion string
	EntityType     string
	// AuthoritySource is the source whose record version actions are pinned to.
	AuthoritySource string
	Adapters        []Adapter
	Faults          []FaultSpec
	// PreFault returns the entity before the upstream event was delivered (the invariant
	// holds); it is the provisioned state of an experiment.
	PreFault func(e EntityView) EntityView
	// Deliver delivers the upstream event for the entity (expected values from params) with
	// the named fault injected ("" = no fault). It returns whether the fault was injected.
	Deliver func(run *Run, ent *EntityView, params map[string]string, fault string) (bool, error)
	// Bump moves the authority record to a newer upstream version.
	Bump func(run *Run, ent *EntityView) error
}

// Adapter returns the adapter with the given id.
func (p *Profile) Adapter(id string) (Adapter, bool) {
	for _, a := range p.Adapters {
		if a.Spec().ID == id {
			return a, true
		}
	}
	return nil, false
}

// Fault returns the fault with the given id.
func (p *Profile) Fault(id string) (FaultSpec, bool) {
	for _, f := range p.Faults {
		if f.ID == id {
			return f, true
		}
	}
	return FaultSpec{}, false
}

// Fingerprint identifies the lab environment: profile, fixture version, adapter and fault
// specs. It is recorded with every trial and experiment.
func (p *Profile) Fingerprint() string {
	specs := []Spec{}
	for _, a := range p.Adapters {
		specs = append(specs, a.Spec())
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].ID < specs[j].ID })
	b, _ := json.Marshal(map[string]any{"profile": p.Name, "fixture_version": p.FixtureVersion, "entity_type": p.EntityType, "authority_source": p.AuthoritySource, "adapters": specs, "faults": p.Faults})
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// Describe is the profile's handshake description.
func (p *Profile) Describe() map[string]any {
	ads := map[string]Spec{}
	for _, a := range p.Adapters {
		ads[a.Spec().ID] = a.Spec()
	}
	faults := map[string]FaultSpec{}
	for _, f := range p.Faults {
		faults[f.ID] = f
	}
	return map[string]any{"profile": p.Name, "fixture_version": p.FixtureVersion, "entity_type": p.EntityType, "authority_source": p.AuthoritySource,
		"adapters": ads, "faults": faults, "fingerprint": p.Fingerprint()}
}

// CheckPinned refuses an action pinned to an authority version that is no longer current.
func CheckPinned(p *Profile, ent *EntityView, a Action) error {
	if a.PreconditionDigest != "" && a.PreconditionDigest != VersionDigest(*ent, p.AuthoritySource) {
		return Conflict("stale precondition: %s moved to a newer version since the plan was made", p.AuthoritySource)
	}
	return nil
}

// CheckAfter refuses an action whose prerequisites were not accepted yet (ordering).
func CheckAfter(run *Run, a Action) error {
	for _, k := range a.After {
		if !run.Acked[k] {
			return Conflict("dependency %s has not been applied; out-of-order delivery refused", k)
		}
	}
	return nil
}
