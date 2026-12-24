package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"sort"
)

// Scenario is one labelled benchmark case. Data is synthetic and generated from a fixed seed,
// so the suite is reproducible and the locked holdout is pinned by digest.
type Scenario struct {
	ID       string `json:"id"`
	Split    string `json:"split"` // public | holdout
	Category string `json:"category"`
	Variant  string `json:"variant"`
	Seed     uint64 `json:"seed"`

	ERP       []map[string]any `json:"erp"`
	WMS       []map[string]any `json:"wms"`
	ERPSpec   map[string]any   `json:"erp_spec"`
	WMSSpec   map[string]any   `json:"wms_spec"`
	Rules     map[string]any   `json:"rules"`
	Cutoff    string           `json:"cutoff"`
	Truth     Truth            `json:"truth"`
	Recovery  bool             `json:"recovery"`
	FocusLine string           `json:"focus_line,omitempty"`
	// Crosswalk revisions applied, in order, after the rule set is approved (hand-authored
	// cases only; the generator never sets it, so its digest is unchanged).
	Crosswalk []CrosswalkRevisionInput `json:"crosswalk,omitempty"`
}

type Truth struct {
	// Expected category per logical id (order_line:<order>|<line>).
	Categories map[string]string `json:"categories"`
	// Supported root mechanism for the focus entity, or "abstain" when evidence is insufficient.
	Cause string `json:"cause,omitempty"`
	// Expected recovery verdict class: verified | not_verified.
	Recovery string `json:"recovery,omitempty"`
}

const (
	CatExact     = "exact_tolerance_expected"
	CatAmbiguous = "ambiguous_wrong_mapping"
	CatPending   = "pending_late_gap"
	CatConfirmed = "confirmed_with_cause"
	CatRecovery  = "recovery_variants"
)

var base = "2026-12-19T"

func ts(h, m int) string { return fmt.Sprintf("%s%02d:%02d:00Z", base, h, m) }

func lid(order string, line int) string { return fmt.Sprintf("order_line:%s|%d", order, line) }

func erpSpec(completeness string) map[string]any {
	return map[string]any{"sourceId": "erp", "adapter": "jsonl-v1", "location": "erp.jsonl", "schemaVersion": "erp-v1",
		"scope": map[string]any{"entityType": "order_line"}, "keys": map[string]any{"order_line": []string{"order_no", "line"}},
		"fields": map[string]any{"order_no": map[string]any{"type": "id"}, "line": map[string]any{"type": "id"}, "qty": map[string]any{"type": "integer"},
			"status": map[string]any{"type": "string"}},
		"eventId": map[string]any{"field": "event_id"}, "time": map[string]any{"observedZone": "UTC", "eventTimeField": "ts"}, "completeness": completeness}
}

func wmsSpec(completeness string, qtyUnit string) map[string]any {
	qty := map[string]any{"type": "integer"}
	if qtyUnit != "" {
		qty = map[string]any{"type": "decimal", "unit": qtyUnit}
	}
	return map[string]any{"sourceId": "warehouse", "adapter": "jsonl-v1", "location": "wms.jsonl", "schemaVersion": "wms-v1",
		"scope": map[string]any{"entityType": "reservation"}, "keys": map[string]any{"reservation": []string{"external_order_id", "line_no"}},
		"fields": map[string]any{"external_order_id": map[string]any{"type": "id"}, "line_no": map[string]any{"type": "id"}, "reserved_qty": qty,
			"status": map[string]any{"type": "string"}},
		"eventId": map[string]any{"field": "event_id", "causationField": "causation_id"}, "time": map[string]any{"observedZone": "UTC", "eventTimeField": "ts"},
		"completeness": completeness}
}

type ruleOpts struct {
	tolerance  string
	expected   bool
	normalize  bool
	catalog    string // full | naive-only | direct-only | none
	lagSeconds int
}

func rules(o ruleOpts) map[string]any {
	wh := map[string]any{"entityType": "reservation", "fieldMap": map[string]any{"order_no": "external_order_id", "line": "line_no", "reserved": "reserved_qty"}}
	if o.normalize {
		wh["normalize"] = map[string]any{"order_no": "upper"}
	}
	stmt := map[string]any{"op": "eq", "args": []any{map[string]any{"field": "reserved", "source": "warehouse"}, map[string]any{"authority": "quantity"}}}
	inv := map[string]any{"id": "warehouse-reserved-eq-erp-qty", "version": 1, "entityType": "order_line", "status": "approved", "statement": stmt,
		"lagSeconds": o.lagSeconds, "requires": []string{"erp", "warehouse"}, "severity": "high"}
	if o.tolerance != "" {
		args := append(append([]any{}, stmt["args"].([]any)...), map[string]any{"lit": map[string]any{"t": "dec", "v": o.tolerance}})
		inv["statement"] = map[string]any{"op": "within", "args": args}
	}
	if o.expected {
		inv["expectedDifference"] = map[string]any{"op": "eq", "args": []any{map[string]any{"field": "status", "source": "erp"}, map[string]any{"lit": map[string]any{"t": "str", "v": "BACKORDER"}}}}
	}
	doc := map[string]any{
		"name": "bench-erp-warehouse",
		"entityTypes": map[string]any{"order_line": map[string]any{"key": []string{"order_no", "line"},
			"sources": map[string]any{"erp": map[string]any{"entityType": "order_line", "fieldMap": map[string]any{"quantity": "qty"}}, "warehouse": wh}}},
		"authorities": []any{map[string]any{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1,
			"lifecycle": map[string]any{"field": "status", "in": []string{"APPROVED", "BACKORDER"}}}},
		"invariants": []any{inv},
	}
	replay := map[string]any{"kind": "replay_event", "adapter": "warehouse.replay-reservation@1", "description": "Replay the approved ERP order event (idempotent by key)",
		"status": "approved", "idempotency": "keyed", "reversible": true, "side_effects": []string{"lab_state_change", "lab_ack_ledger", "mocked_outbound"},
		"max_entities": 1000, "target_source": "warehouse", "lab_profile": "compose-demo@1",
		"effect": map[string]any{"op": "reconcile_to_authority", "source": "warehouse", "field": "reserved", "authority_source": "erp", "authority_field": "quantity"}}
	naive := map[string]any{"kind": "compensating_event", "adapter": "warehouse.naive-redelivery@1", "description": "Re-deliver without idempotency key",
		"status": "approved", "idempotency": "unknown", "reversible": false, "side_effects": []string{"lab_state_change"}, "max_entities": 1000, "target_source": "warehouse",
		"effect": map[string]any{"op": "add_param", "source": "warehouse", "field": "reserved", "param": "qty"}}
	direct := map[string]any{"kind": "manual_correction", "adapter": "warehouse.direct-set@1", "description": "Directly overwrite reserved quantity",
		"status": "approved", "idempotency": "natural", "reversible": false, "side_effects": []string{"lab_state_change"}, "direct_mutation": true, "max_entities": 1000,
		"target_source": "warehouse", "effect": map[string]any{"op": "set_param", "source": "warehouse", "field": "reserved", "param": "expected"}}
	switch o.catalog {
	case "full":
		doc["catalog"] = map[string]any{"version": 1, "actions": []any{replay, naive, direct}}
	case "naive-only":
		doc["catalog"] = map[string]any{"version": 1, "actions": []any{naive}}
	case "direct-only":
		doc["catalog"] = map[string]any{"version": 1, "actions": []any{direct}}
	}
	return doc
}

type gen struct {
	r     *rand.Rand
	seq   int
	order int
}

func (g *gen) id(p string) string { g.seq++; return fmt.Sprintf("%s-%04d", p, g.seq) }

func (g *gen) erp(order string, line, qty int, status string, h, m int) map[string]any {
	return map[string]any{"event_id": g.id("erp"), "order_no": order, "line": fmt.Sprint(line), "qty": fmt.Sprint(qty), "status": status, "ts": ts(h, m)}
}

func (g *gen) wms(order string, line, qty int, status, cause string, h, m int) map[string]any {
	e := map[string]any{"event_id": g.id("wms"), "external_order_id": order, "line_no": fmt.Sprint(line), "reserved_qty": fmt.Sprint(qty), "status": status, "ts": ts(h, m)}
	if cause != "" {
		e["causation_id"] = cause
	}
	return e
}

// background adds k matching lines so every scenario has realistic noise.
func (g *gen) background(s *Scenario, k int, alnum bool) {
	for i := 0; i < k; i++ {
		g.order++
		order := fmt.Sprint(20000 + g.order)
		if alnum {
			order = fmt.Sprintf("SO-%d", 20000+g.order)
		}
		q := 1 + g.r.IntN(40)
		e := g.erp(order, 1, q, "APPROVED", 8, g.r.IntN(50))
		s.ERP = append(s.ERP, e)
		s.WMS = append(s.WMS, g.wms(order, 1, q, "RESERVED", e["event_id"].(string), 9, g.r.IntN(50)))
		s.Truth.Categories[lid(order, 1)] = "MATCHED"
	}
}

func (g *gen) focus(alnum bool) string {
	g.order++
	if alnum {
		return fmt.Sprintf("SO-%d", 10000+g.order)
	}
	return fmt.Sprint(10000 + g.order)
}

func newScenario(id, split, cat, variant string, seed uint64) (*Scenario, *gen) {
	s := &Scenario{ID: id, Split: split, Category: cat, Variant: variant, Seed: seed, Cutoff: ts(12, 0), Truth: Truth{Categories: map[string]string{}},
		ERPSpec: erpSpec("declared-complete"), WMSSpec: wmsSpec("declared-complete", "")}
	return s, &gen{r: rand.New(rand.NewPCG(seed, seed^0x5f3759df))}
}

func build(v labelledSuite, id, split, cat, variant string, seed uint64) *Scenario {
	s, g := newScenario(id, split, cat, variant, seed)
	ro := ruleOpts{lagSeconds: 120}
	q := 5 + g.r.IntN(30)
	switch variant {
	case "exact":
		g.background(s, 3+g.r.IntN(5), false)
	case "tolerance":
		ro.tolerance = "1"
		o := g.focus(false)
		e := g.erp(o, 1, q, "APPROVED", 9, 0)
		s.ERP = append(s.ERP, e)
		s.WMS = append(s.WMS, g.wms(o, 1, q-1, "RESERVED", e["event_id"].(string), 9, 30))
		s.Truth.Categories[lid(o, 1)] = "MATCHED"
		g.background(s, 2+g.r.IntN(4), false)
	case "expected":
		ro.expected = true
		o := g.focus(false)
		e := g.erp(o, 1, q, "BACKORDER", 9, 0)
		s.ERP = append(s.ERP, e)
		s.WMS = append(s.WMS, g.wms(o, 1, q-1-g.r.IntN(3), "PARTIAL", e["event_id"].(string), 9, 30))
		s.Truth.Categories[lid(o, 1)] = "EXPECTED_DIFFERENCE"
		g.background(s, 2+g.r.IntN(4), false)
	case "key_collision":
		ro.normalize = true
		o := g.focus(true)
		e := g.erp(o, 1, q, "APPROVED", 9, 0)
		s.ERP = append(s.ERP, e)
		lower := []rune(o)
		lower[0], lower[1] = 's', 'o'
		s.WMS = append(s.WMS, g.wms(o, 1, q, "RESERVED", e["event_id"].(string), 9, 30), g.wms(string(lower), 1, q-2, "RESERVED", "", 9, 31))
		s.Truth.Categories[lid(o, 1)] = "AMBIGUOUS_IDENTITY"
		g.background(s, 2+g.r.IntN(3), true)
	case "unit_mismatch":
		s.WMSSpec = wmsSpec("declared-complete", "box")
		o := g.focus(false)
		e := g.erp(o, 1, q, "APPROVED", 9, 0)
		s.ERP = append(s.ERP, e)
		s.WMS = append(s.WMS, g.wms(o, 1, q, "RESERVED", e["event_id"].(string), 9, 30))
		s.Truth.Categories[lid(o, 1)] = "UNKNOWN_RULE"
	case "pending":
		o := g.focus(false)
		e := g.erp(o, 1, q, "APPROVED", 11, 59)
		s.ERP = append(s.ERP, e)
		s.WMS = append(s.WMS, g.wms(o, 1, q-3, "RESERVED", "", 11, 0))
		s.Truth.Categories[lid(o, 1)] = "PENDING_WINDOW"
		g.background(s, 2+g.r.IntN(4), false)
	case "partial_feed":
		s.WMSSpec = wmsSpec("partial", "")
		o := g.focus(false)
		s.ERP = append(s.ERP, g.erp(o, 1, q, "APPROVED", 9, 0)) // warehouse record absent from an incomplete feed
		s.Truth.Categories[lid(o, 1)] = "SOURCE_GAP"
		for i := 0; i < 2+g.r.IntN(3); i++ {
			g.order++
			x := fmt.Sprint(20000 + g.order)
			e := g.erp(x, 1, 3, "APPROVED", 8, 0)
			s.ERP = append(s.ERP, e)
			s.WMS = append(s.WMS, g.wms(x, 1, 3, "RESERVED", e["event_id"].(string), 9, 0))
			// v1 labelled agreeing records of the partly read feed MATCHED. §8.3 decides
			// completeness before any comparison, so from v2 on they are SOURCE_GAP (D-006-17).
			s.Truth.Categories[lid(x, 1)] = v.partialFeedAgreeing
		}
	case "unknown_feed":
		s.WMSSpec = wmsSpec("", "")
		o := g.focus(false)
		e := g.erp(o, 1, q, "APPROVED", 9, 0)
		s.ERP = append(s.ERP, e)
		s.WMS = append(s.WMS, g.wms(o, 1, q-2, "RESERVED", e["event_id"].(string), 9, 30))
		s.Truth.Categories[lid(o, 1)] = "SOURCE_GAP"
	case "cause_failure", "cause_duplicate", "cause_unobserved", "cause_unknown":
		o := g.focus(false)
		s.FocusLine = lid(o, 1)
		e := g.erp(o, 1, q, "APPROVED", 9, 0)
		s.ERP = append(s.ERP, e)
		eid := e["event_id"].(string)
		switch variant {
		case "cause_failure":
			s.WMS = append(s.WMS, g.wms(o, 1, q-2-g.r.IntN(3), "FAILED", eid, 9, 5))
			s.Truth.Cause = "downstream_processing_failure"
		case "cause_duplicate":
			s.WMS = append(s.WMS, g.wms(o, 1, q, "RESERVED", eid, 9, 5), g.wms(o, 1, 2*q, "RESERVED", eid, 9, 6))
			s.Truth.Cause = "duplicate_processing"
		case "cause_unobserved":
			s.WMS = append(s.WMS, g.wms(o, 1, q-1-g.r.IntN(3), "RESERVED", "erp-unseen-"+fmt.Sprint(g.r.IntN(1000)), 8, 55))
			s.Truth.Cause = "unobserved_events"
		default:
			s.WMS = append(s.WMS, g.wms(o, 1, q-1-g.r.IntN(3), "RESERVED", "", 8, 55))
			s.Truth.Cause = "abstain"
		}
		s.Truth.Categories[lid(o, 1)] = "CONFIRMED_MISMATCH"
		g.background(s, 2+g.r.IntN(4), false)
	case "recover_low", "recover_high", "recover_naive_only", "recover_direct_only":
		s.Recovery = true
		ro.catalog = map[string]string{"recover_low": "full", "recover_high": "full", "recover_naive_only": "naive-only", "recover_direct_only": "direct-only"}[variant]
		o := g.focus(false)
		s.FocusLine = lid(o, 1)
		e := g.erp(o, 1, q, "APPROVED", 9, 0)
		s.ERP = append(s.ERP, e)
		got := q - 2
		if variant == "recover_high" {
			got = q + 3
		}
		s.WMS = append(s.WMS, g.wms(o, 1, got, "RESERVED", "", 9, 10))
		s.Truth.Categories[lid(o, 1)] = "CONFIRMED_MISMATCH"
		s.Truth.Recovery = "verified"
		if variant == "recover_naive_only" || variant == "recover_direct_only" {
			s.Truth.Recovery = "not_verified"
		}
		g.background(s, 1+g.r.IntN(3), false)
	default:
		panic("unknown variant " + variant)
	}
	s.Rules = rules(ro)
	return s
}

// labelledSuite is one locked version of the generated labelled suite. The generator and its
// data are shared; a version differs only in ground-truth labels. A corrected label set is a new
// version with its own lock and artifact name; a locked version is never edited or re-locked.
type labelledSuite struct {
	Name     string // -suite value
	Version  string // recorded in every artifact
	Lock     string // holdout digest lock, relative to the repository root
	Artifact string // artifact name prefix in benchmarks/results
	// Label of the agreeing records in a partial_feed case (warehouse feed declared partial).
	partialFeedAgreeing string
}

var (
	// labelledV1 is the original suite (holdout locked 2026-12-19). Kept runnable as evidence.
	labelledV1 = labelledSuite{Name: "labelled-v1", Version: "labelled/v1", Lock: "benchmarks/holdout.lock", Artifact: "sfbench", partialFeedAgreeing: "MATCHED"}
	// labelledV2 labels every entity of a partial_feed case SOURCE_GAP, as spec §8.3 dictates
	// (owner decision 2026-12-24, D-006-17). Default suite.
	labelledV2 = labelledSuite{Name: "labelled-v2", Version: "labelled/v2", Lock: "benchmarks/labelled-v2-holdout.lock", Artifact: "sfbench-labelled-v2", partialFeedAgreeing: "SOURCE_GAP"}
	// labelledDefault is what -suite labelled (the default) runs.
	labelledDefault = labelledV2
)

// labelledSuiteByName resolves a -suite value to a labelled suite version.
func labelledSuiteByName(name string) (labelledSuite, bool) {
	switch name {
	case "labelled":
		return labelledDefault, true
	case labelledV1.Name:
		return labelledV1, true
	case labelledV2.Name:
		return labelledV2, true
	}
	return labelledSuite{}, false
}

// plan of the suite: category → variants with counts (public, holdout).
var suite = []struct {
	cat       string
	variant   string
	pub, hold int
}{
	{CatExact, "exact", 10, 2}, {CatExact, "tolerance", 5, 2}, {CatExact, "expected", 5, 2},
	{CatAmbiguous, "key_collision", 8, 2}, {CatAmbiguous, "unit_mismatch", 7, 2},
	{CatPending, "pending", 5, 2}, {CatPending, "partial_feed", 5, 2}, {CatPending, "unknown_feed", 5, 1},
	{CatConfirmed, "cause_failure", 5, 2}, {CatConfirmed, "cause_duplicate", 5, 1}, {CatConfirmed, "cause_unobserved", 5, 2}, {CatConfirmed, "cause_unknown", 5, 1},
	{CatRecovery, "recover_low", 4, 1}, {CatRecovery, "recover_high", 2, 1}, {CatRecovery, "recover_naive_only", 2, 1}, {CatRecovery, "recover_direct_only", 2, 0},
}

// Scenarios generates every case of this suite version.
func (ls labelledSuite) Scenarios() []*Scenario {
	var out []*Scenario
	n := map[string]int{}
	for _, v := range suite {
		for i := 0; i < v.pub+v.hold; i++ {
			split := "public"
			seed := uint64(1000 + i)
			if i >= v.pub {
				split, seed = "holdout", uint64(900000+i)
			}
			n[split]++
			id := fmt.Sprintf("%s-%03d", map[string]string{"public": "P", "holdout": "H"}[split], n[split])
			out = append(out, build(ls, id, split, v.cat, v.variant, seed+uint64(len(v.variant))*7919))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func digest(s *Scenario) []byte { b, _ := json.Marshal(s); return b }
