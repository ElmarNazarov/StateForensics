package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// The lab receives only synthetic, class-preserving tokenized state (SF-FR-28, SF-NFR-13):
// logical ids become <entity type>:lab-<hmac>, restricted field values and identifier-class
// values become tokens of the same value class where possible, source evidence is dropped, and event references in action
// parameters are tokenized. The token key is HMAC(project salt, plan or experiment id), kept
// server-side. Before anything is sent, a canary check refuses a payload that still carries a
// real logical id, an evidence reference or a restricted value, and an outcome check refuses
// a tokenization that changes any target's or control's rule outcome (fail closed).

type labTokens struct {
	key        []byte
	restricted map[string]map[string]bool
	ids        map[string]string // real → lab id
	types      map[string]string // real id → entity type
	needles    map[string]bool   // values that must not reach the lab
}

func (s *Service) newLabTokens(ctx context.Context, project, scope string, c *caseContext) (*labTokens, error) {
	salt, err := s.projectSalt(ctx, project)
	if err != nil {
		return nil, err
	}
	restricted, err := s.restrictedFields(ctx, project, c)
	if err != nil {
		return nil, err
	}
	m := hmac.New(sha256.New, []byte(salt))
	m.Write([]byte("sf-lab-tokens/v1\n" + scope))
	return &labTokens{key: m.Sum(nil), restricted: restricted, ids: map[string]string{}, types: map[string]string{}, needles: map[string]bool{}}, nil
}

func (t *labTokens) mac(kind, v string) string {
	m := hmac.New(sha256.New, t.key)
	m.Write([]byte(kind + "\x1f" + v))
	return hex.EncodeToString(m.Sum(nil))
}

func labType(et string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(et) {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	out := b.String()
	if out == "" || !unicode.IsLetter(rune(out[0])) {
		out = "e" + out
	}
	return out
}

func (t *labTokens) id(real string) string {
	if real == "" {
		return ""
	}
	if v, ok := t.ids[real]; ok {
		return v
	}
	et := t.types[real]
	if et == "" {
		et = "entity"
	}
	v := labType(et) + ":lab-" + t.mac("id", real)[:24]
	t.ids[real] = v
	t.needles[real] = true
	return v
}

// value tokenizes a restricted value, keeping its class (str/id) where it can.
func (t *labTokens) value(source, field string, raw json.RawMessage) json.RawMessage {
	var v struct {
		T string          `json:"t"`
		V json.RawMessage `json:"v"`
	}
	if json.Unmarshal(raw, &v) != nil || len(v.V) == 0 || v.T == "absent" || v.T == "null" {
		return raw
	}
	var str string
	if json.Unmarshal(v.V, &str) == nil {
		t.needles[str] = true
	} else {
		t.needles[string(v.V)] = true
	}
	// Keyed on the value alone, so equal values stay equal across sources and fields (an
	// invariant comparing them keeps its outcome; the outcome check verifies that).
	tok := "tok:" + t.mac("value", string(v.V))[:24]
	cls := "str"
	if v.T == "id" {
		cls = "id"
	}
	b, _ := json.Marshal(map[string]string{"t": cls, "v": tok})
	return b
}

// fields tokenizes restricted (pii/secret) fields and every identifier-class value (business
// keys such as order numbers), keeping the value class.
func (t *labTokens) fields(source string, fields map[string]json.RawMessage) {
	for name, raw := range fields {
		var tag struct {
			T string `json:"t"`
		}
		_ = json.Unmarshal(raw, &tag)
		if t.restricted[source][name] || tag.T == "id" {
			fields[name] = t.value(source, name, raw)
		}
	}
}

// views tokenizes entity views (ids, parents, restricted fields; evidence dropped).
func (t *labTokens) views(vs []json.RawMessage) ([]json.RawMessage, error) {
	type head struct {
		LogicalID  string `json:"logical_id"`
		EntityType string `json:"entity_type"`
	}
	for _, raw := range vs {
		var h head
		if err := json.Unmarshal(raw, &h); err != nil {
			return nil, err
		}
		t.types[h.LogicalID] = h.EntityType
	}
	out := make([]json.RawMessage, 0, len(vs))
	for _, raw := range vs {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		var lid string
		_ = json.Unmarshal(m["logical_id"], &lid)
		m["logical_id"], _ = json.Marshal(t.id(lid))
		var parent *string
		if json.Unmarshal(m["parent"], &parent) == nil && parent != nil {
			p := t.id(*parent)
			m["parent"], _ = json.Marshal(p)
		}
		var srcs map[string]map[string]json.RawMessage
		if json.Unmarshal(m["sources"], &srcs) == nil {
			for name, st := range srcs {
				var evs []struct {
					EventID string `json:"event_id"`
					Digest  string `json:"digest"`
				}
				_ = json.Unmarshal(st["evidence"], &evs)
				for _, e := range evs {
					if len(e.EventID) >= 6 {
						t.needles[e.EventID] = true
					}
					if len(e.Digest) >= 16 {
						t.needles[e.Digest] = true
					}
				}
				st["evidence"] = json.RawMessage(`[]`)
				var fields map[string]json.RawMessage
				if json.Unmarshal(st["fields"], &fields) == nil && fields != nil {
					t.fields(name, fields)
					st["fields"], _ = json.Marshal(fields)
				}
				var hist []map[string]json.RawMessage
				if json.Unmarshal(st["history"], &hist) == nil && hist != nil {
					for _, h := range hist {
						t.fields(name, h)
					}
					st["history"], _ = json.Marshal(hist)
				}
			}
			m["sources"], _ = json.Marshal(srcs)
		}
		b, _ := json.Marshal(m)
		out = append(out, b)
	}
	return out, nil
}

// actions tokenizes the entity ids and event references of typed actions.
func (t *labTokens) actions(as []json.RawMessage) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(as))
	for _, raw := range as {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		var lid string
		_ = json.Unmarshal(m["logical_id"], &lid)
		m["logical_id"], _ = json.Marshal(t.id(lid))
		var params map[string]string
		if json.Unmarshal(m["params"], &params) == nil && params != nil {
			if ref := params["event_ref"]; ref != "" {
				t.needles[ref] = true
				params["event_ref"] = "ev:lab-" + t.mac("event", ref)[:24]
			}
			m["params"], _ = json.Marshal(params)
		}
		b, _ := json.Marshal(m)
		out = append(out, b)
	}
	return out, nil
}

// leak returns a value that must not reach the lab and still occurs in payload, if any.
// Short values (< 4 characters) cannot be told apart from ordinary numbers and are skipped.
func (t *labTokens) leak(payload []byte) string {
	text := string(payload)
	keys := make([]string, 0, len(t.needles))
	for k := range t.needles {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len([]rune(k)) < 4 {
			continue
		}
		esc, _ := json.Marshal(k)
		if strings.Contains(text, k) || strings.Contains(text, string(esc[1:len(esc)-1])) {
			return k
		}
	}
	return ""
}

// mismatchClass mirrors the engine's mismatch class of a finding (sf_plan::mismatch_class).
func mismatchClass(expected, actual json.RawMessage) string {
	type val struct {
		T string          `json:"t"`
		V json.RawMessage `json:"v"`
	}
	present := func(r json.RawMessage) (val, bool) {
		var v val
		if len(r) == 0 || string(r) == "null" || json.Unmarshal(r, &v) != nil {
			return v, false
		}
		return v, true
	}
	dec := func(v val) (*big.Rat, bool) {
		if v.T != "dec" {
			return nil, false
		}
		var s string
		if json.Unmarshal(v.V, &s) != nil {
			s = string(v.V)
		}
		return new(big.Rat).SetString(s)
	}
	e, eok := present(expected)
	a, aok := present(actual)
	if eok && aok {
		x, okx := dec(e)
		y, oky := dec(a)
		switch {
		case okx && oky && y.Cmp(x) < 0:
			return "actual_lt_expected"
		case okx && oky && y.Cmp(x) > 0:
			return "actual_gt_expected"
		case okx && oky, e.T == a.T && string(e.V) == string(a.V):
			return "equal"
		}
		return "differs"
	}
	if eok || aok {
		return "one_side_missing"
	}
	return "undetermined"
}

type outcomeFinding struct {
	LogicalID string          `json:"logical_id"`
	RuleID    string          `json:"rule_id"`
	Category  string          `json:"category"`
	Expected  json.RawMessage `json:"expected"`
	Actual    json.RawMessage `json:"actual"`
}

// outcomeSep separates logical id and rule id in outcome keys (logical ids may contain "|").
const outcomeSep = "\x1f"

func outcomeKey(logicalID, ruleID string) string { return logicalID + outcomeSep + ruleID }

// outcomes reconciles views the way the lab oracle does (no case inputs) and returns
// "category|class" per outcomeKey(logical id, rule).
func (s *Service) outcomes(ctx context.Context, in planInputs, views []json.RawMessage) (map[string]string, error) {
	var out struct {
		Findings []outcomeFinding `json:"findings"`
	}
	if err := s.Engine.Call(ctx, "reconcile", reconcileRequest(in.Rules, in.Cutoff, views, in.Completeness, nil), &out); err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, f := range out.Findings {
		m[outcomeKey(f.LogicalID, f.RuleID)] = f.Category + "|" + mismatchClass(f.Expected, f.Actual)
	}
	return m, nil
}

// labPayload is a plan's or experiment's lab input in synthetic lab identifiers.
type labPayload struct {
	Views    []json.RawMessage
	Actions  []json.RawMessage
	Negative []json.RawMessage
	Targets  []map[string]string
	Controls []string
	// Real maps lab ids back to logical ids (server-side only).
	Real map[string]string
}

// labPayloadFor tokenizes the case and control views, actions and targets, then runs the
// canary leak check and the outcome-preservation check. Both fail closed.
func (s *Service) labPayloadFor(ctx context.Context, project, scope string, c *caseContext, in planInputs) (*labPayload, error) {
	tok, err := s.newLabTokens(ctx, project, scope, c)
	if err != nil {
		return nil, err
	}
	all := append(append([]json.RawMessage{}, in.Before...), in.Controls...)
	views, err := tok.views(all)
	if err != nil {
		return nil, err
	}
	p := &labPayload{Views: views, Real: map[string]string{}}
	if p.Actions, err = tok.actions(in.Actions); err != nil {
		return nil, err
	}
	if p.Negative, err = tok.actions(in.Negative); err != nil {
		return nil, err
	}
	for _, t := range in.Targets {
		p.Targets = append(p.Targets, map[string]string{"logical_id": tok.id(t["logical_id"]), "rule_id": t["rule_id"]})
	}
	for _, id := range in.ControlIDs {
		p.Controls = append(p.Controls, tok.id(id))
	}
	for real, lab := range tok.ids {
		p.Real[lab] = real
	}
	payload, _ := json.Marshal([]any{p.Views, p.Actions, p.Negative, p.Targets, p.Controls})
	if k := tok.leak(payload); k != "" {
		return nil, Denied("lab payload refused: a real identifier, evidence reference or restricted value would reach the lab (canary check)")
	}
	real, err := s.outcomes(ctx, in, all)
	if err != nil {
		return nil, err
	}
	lab, err := s.outcomes(ctx, in, p.Views)
	if err != nil {
		return nil, err
	}
	check := func(id, rule string) error {
		if real[outcomeKey(id, rule)] != lab[outcomeKey(tok.id(id), rule)] {
			return Denied("lab payload refused: tokenization changes the outcome of %s for %s (%q vs %q); the lab cannot receive this case", rule, id, real[outcomeKey(id, rule)], lab[outcomeKey(tok.id(id), rule)])
		}
		return nil
	}
	for _, t := range in.Targets {
		if err := check(t["logical_id"], t["rule_id"]); err != nil {
			return nil, err
		}
	}
	for k := range real {
		id, rule, _ := strings.Cut(k, outcomeSep)
		if err := check(id, rule); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// pipelineBase writes the case's source events to dir and returns the pipeline request shared
// by control capture and re-checks (same rules, crosswalk and completeness as the case; c
// must have been loaded for cutoff).
func (s *Service) pipelineBase(ctx context.Context, project string, c *caseContext, cutoff, dir string) (map[string]any, error) {
	evPath := filepath.Join(dir, "events.jsonl")
	_, absent, err := s.writeEvents(ctx, project, c.Rec.Sources, evPath)
	if err != nil {
		return nil, err
	}
	xw, err := s.latestCrosswalk(ctx, project)
	if err != nil {
		return nil, err
	}
	var matching any
	if len(c.Doc.Matching) > 0 {
		matching = c.Doc.Matching
	}
	quarantined, err := s.quarantinedIdentities(ctx, project, c.Rec.Sources, cutoff, s.Now())
	if err != nil {
		return nil, err
	}
	return map[string]any{"rules": c.Doc.engineRules(), "matching": matching, "events_path": evPath, "crosswalk": crosswalkForEngine(xw), "cutoff": cutoff,
		"completeness": c.Completeness, "snapshot_absent": absent, "quarantined": quarantined}, nil
}

type pipelineFinding struct {
	LogicalID  string `json:"logical_id"`
	EntityType string `json:"entity_type"`
	RuleID     string `json:"rule_id"`
	Category   string `json:"category"`
}

// allFindings runs the pipeline over every entity (matched included) with the findings
// written to a file, and returns them.
func (s *Service) allFindings(ctx context.Context, base map[string]any, dir string) ([]pipelineFinding, error) {
	outPath := filepath.Join(dir, "findings.jsonl")
	req := map[string]any{"include_matched": true, "include_views": false, "include_events": false, "output_path": outPath}
	for k, v := range base {
		req[k] = v
	}
	if err := s.Engine.Call(ctx, "pipeline", req, &struct{}{}); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(outPath)
	if err != nil {
		return nil, err
	}
	var out []pipelineFinding
	for _, line := range strings.Split(string(b), "\n") {
		var f pipelineFinding
		if strings.TrimSpace(line) == "" || json.Unmarshal([]byte(line), &f) != nil {
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

// entityOutcomes returns outcomeKey(logical id, rule) → category of the given entities at cutoff, as the
// pipeline computes it (c must have been loaded for cutoff).
func (s *Service) entityOutcomes(ctx context.Context, project string, c *caseContext, cutoff string, ids []string) (map[string]string, error) {
	dir, err := s.tempDir()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	base, err := s.pipelineBase(ctx, project, c, cutoff, dir)
	if err != nil {
		return nil, err
	}
	fs, err := s.allFindings(ctx, base, dir)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	out := map[string]string{}
	for _, f := range fs {
		if want[f.LogicalID] {
			out[outcomeKey(f.LogicalID, f.RuleID)] = f.Category
		}
	}
	return out, nil
}

// controlViews captures up to n unaffected control entities: MATCHED entities of the
// finding's entity type and rule, chosen deterministically (by keyed hash) per scope. It runs
// its own pipeline pass (the case loader keeps its focus on the finding's entity).
func (s *Service) controlViews(ctx context.Context, project, scope string, c *caseContext, n int) ([]json.RawMessage, []string, error) {
	salt, err := s.projectSalt(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	dir, err := s.tempDir()
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	base, err := s.pipelineBase(ctx, project, c, c.Rec.Cutoff, dir)
	if err != nil {
		return nil, nil, err
	}
	fs, err := s.allFindings(ctx, base, dir)
	if err != nil {
		return nil, nil, err
	}
	inCase := map[string]bool{}
	for _, v := range c.Views {
		var h struct {
			LogicalID string `json:"logical_id"`
		}
		_ = json.Unmarshal(v, &h)
		inCase[h.LogicalID] = true
	}
	type cand struct{ id, rank string }
	var cands []cand
	seen := map[string]bool{}
	for _, f := range fs {
		if f.Category != "MATCHED" || f.RuleID != c.Finding.RuleID || f.EntityType != c.Finding.EntityType || inCase[f.LogicalID] || seen[f.LogicalID] {
			continue
		}
		seen[f.LogicalID] = true
		m := hmac.New(sha256.New, []byte(salt))
		m.Write([]byte("control\x1f" + scope + "\x1f" + f.LogicalID))
		cands = append(cands, cand{f.LogicalID, hex.EncodeToString(m.Sum(nil))})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].rank < cands[j].rank })
	if len(cands) > n {
		cands = cands[:n]
	}
	if len(cands) == 0 {
		return nil, nil, nil
	}
	ids := make([]string, 0, len(cands))
	for _, x := range cands {
		ids = append(ids, x.id)
	}
	req := map[string]any{"include_matched": false, "include_views": true, "include_events": false, "focus": ids}
	for k, v := range base {
		req[k] = v
	}
	var out struct {
		Views []json.RawMessage `json:"views"`
	}
	if err := s.Engine.Call(ctx, "pipeline", req, &out); err != nil {
		return nil, nil, err
	}
	views := []json.RawMessage{}
	for _, v := range out.Views {
		var h struct {
			LogicalID string `json:"logical_id"`
		}
		_ = json.Unmarshal(v, &h)
		if !inCase[h.LogicalID] {
			views = append(views, v)
		}
	}
	sort.Strings(ids)
	return views, ids, nil
}
