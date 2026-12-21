package lab

import (
	"fmt"

	"github.com/stateforensics/stateforensics/internal/lab/sdk"
)

// Lab profile names.
const (
	Profile         = "compose-demo@1"
	ShippingProfile = "shipping-demo@1"
)

// fn adapts a function to the sdk.Adapter interface.
type fn struct {
	spec  sdk.Spec
	apply func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error)
}

func (f fn) Spec() sdk.Spec { return f.spec }
func (f fn) Apply(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
	return f.apply(run, ent, a)
}

// setIfChanged writes source.field := v; it reports whether the value changed.
func setIfChanged(ent *sdk.EntityView, source, field string, v sdk.Value) bool {
	if cur, ok := ent.Field(source, field); ok && fmt.Sprint(cur.V) == fmt.Sprint(v.V) && cur.T == v.T && ent.Sources[source].Present {
		return false
	}
	ent.Set(source, field, v)
	return true
}

// natural records an effect only when the action changed state.
func natural(run *sdk.Run, a sdk.Action, changed bool, what string) (sdk.Result, error) {
	if !changed {
		run.Noop(a.IdempotencyKey, "noop "+what+" "+a.LogicalID)
		return sdk.Result{Applied: false, Deduplicated: true, Note: "already consistent"}, nil
	}
	run.Effect(a.IdempotencyKey, what+" "+a.LogicalID)
	return sdk.Result{Applied: true}, nil
}

// keyedOnce deduplicates a keyed action through the durable ledger.
func keyedOnce(run *sdk.Run, a sdk.Action) bool {
	if run.Ledger[a.IdempotencyKey] > 0 || run.Acked[a.IdempotencyKey] {
		run.Noop(a.IdempotencyKey, "dedup "+a.IdempotencyKey)
		return true
	}
	return false
}

// ComposeDemo is compose-demo@1: an ERP order-line system with a warehouse reservation
// handler. The ERP is authoritative for quantity; the warehouse keeps reserved, a durable
// allocation ledger (allocated) and a read view (reserved_view).
func ComposeDemo() *sdk.Profile {
	p := &sdk.Profile{Name: Profile, FixtureVersion: "compose-demo@1+fixture.3", EntityType: "order_line", AuthoritySource: "erp"}
	qty := func(ent *sdk.EntityView) (sdk.Value, error) {
		v, ok := ent.Field("erp", "quantity")
		if !ok {
			return v, sdk.Conflict("authoritative order event not available")
		}
		return v, nil
	}
	p.Adapters = []sdk.Adapter{
		fn{sdk.Spec{ID: "warehouse.replay-reservation@1", Kind: "replay_event", Idempotency: "keyed", Description: "replay the authoritative order event into the warehouse reservation handler (idempotent by key)"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if err := sdk.CheckAfter(run, a); err != nil {
					return sdk.Result{}, err
				}
				if keyedOnce(run, a) {
					return sdk.Result{Deduplicated: true}, nil
				}
				if err := sdk.CheckPinned(p, ent, a); err != nil {
					return sdk.Result{}, err
				}
				q, err := qty(ent)
				if err != nil {
					return sdk.Result{}, err
				}
				ent.Set("warehouse", "reserved", q)
				run.Effect(a.IdempotencyKey, "replay "+a.LogicalID)
				run.Notify("reservation.updated")
				return sdk.Result{Applied: true}, nil
			}},
		fn{sdk.Spec{ID: "warehouse.regenerate-projection@1", Kind: "regenerate_projection", Idempotency: "natural", Description: "rebuild reserved from the warehouse's own durable allocation ledger"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if err := sdk.CheckAfter(run, a); err != nil {
					return sdk.Result{}, err
				}
				al, ok := ent.Field("warehouse", "allocated")
				if !ok {
					return sdk.Result{}, sdk.Conflict("no durable allocation ledger to rebuild the projection from")
				}
				return natural(run, a, setIfChanged(ent, "warehouse", "reserved", al), "regenerate projection")
			}},
		fn{sdk.Spec{ID: "warehouse.backfill-reservations@1", Kind: "rerun_backfill", Idempotency: "natural", Description: "idempotent backfill of reservations from approved ERP order lines"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if err := sdk.CheckAfter(run, a); err != nil {
					return sdk.Result{}, err
				}
				if err := sdk.CheckPinned(p, ent, a); err != nil {
					return sdk.Result{}, err
				}
				if st := ent.Text("erp", "status"); st != "" && st != "APPROVED" {
					return sdk.Result{}, sdk.Conflict("order line is %s, not APPROVED: nothing to backfill", st)
				}
				q, err := qty(ent)
				if err != nil {
					return sdk.Result{}, err
				}
				return natural(run, a, setIfChanged(ent, "warehouse", "reserved", q), "backfill")
			}},
		fn{sdk.Spec{ID: "warehouse.compensate-overallocation@1", Kind: "compensating_event", Idempotency: "keyed", Description: "emit a compensating release for reservations above the approved quantity"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if err := sdk.CheckAfter(run, a); err != nil {
					return sdk.Result{}, err
				}
				if keyedOnce(run, a) {
					return sdk.Result{Deduplicated: true}, nil
				}
				if err := sdk.CheckPinned(p, ent, a); err != nil {
					return sdk.Result{}, err
				}
				q, err := qty(ent)
				if err != nil {
					return sdk.Result{}, err
				}
				if sdk.CmpDec(ent.Text("warehouse", "reserved"), fmt.Sprint(q.V)) <= 0 {
					return sdk.Result{}, sdk.Conflict("reservation is not above the approved quantity: nothing to compensate")
				}
				ent.Set("warehouse", "reserved", q)
				run.Effect(a.IdempotencyKey, "compensate "+a.LogicalID)
				run.Notify("reservation.released")
				return sdk.Result{Applied: true}, nil
			}},
		fn{sdk.Spec{ID: "warehouse.recompute-view@1", Kind: "recompute_view", Idempotency: "natural", Description: "recompute the reservation read view from durable reservations"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if err := sdk.CheckAfter(run, a); err != nil {
					return sdk.Result{}, err
				}
				r, ok := ent.Field("warehouse", "reserved")
				if !ok {
					return sdk.Result{}, sdk.Conflict("no reservation to derive the view from")
				}
				return natural(run, a, setIfChanged(ent, "warehouse", "reserved_view", r), "recompute view")
			}},
		fn{sdk.Spec{ID: "warehouse.naive-redelivery@1", Kind: "compensating_event", Idempotency: "unknown", NegativeControl: true, Description: "re-deliver the order event without idempotency (negative control)"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				add := a.Params["qty"]
				if add == "" {
					add = ent.Text("erp", "quantity")
				}
				sum, err := sdk.AddDec(ent.Text("warehouse", "reserved"), add)
				if err != nil {
					return sdk.Result{}, sdk.Invalid("%s", err.Error())
				}
				ent.Set("warehouse", "reserved", sdk.Dec(sum))
				run.Effect(a.IdempotencyKey, "naive redelivery "+a.LogicalID) // no dedup: duplicates show in the ledger
				return sdk.Result{Applied: true}, nil
			}},
		fn{sdk.Spec{ID: "warehouse.cached-replay@1", Kind: "replay_event", Idempotency: "keyed", NegativeControl: true, Description: "replay the missing delta, deduplicated only in handler memory (restart-unsafe negative control)"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if run.Processed[a.IdempotencyKey] {
					run.Noop(a.IdempotencyKey, "cached dedup "+a.IdempotencyKey)
					return sdk.Result{Deduplicated: true}, nil
				}
				sum, err := sdk.AddDec(ent.Text("warehouse", "reserved"), a.Params["delta"])
				if err != nil {
					return sdk.Result{}, sdk.Invalid("%s", err.Error())
				}
				ent.Set("warehouse", "reserved", sdk.Dec(sum))
				run.Processed[a.IdempotencyKey] = true
				run.Effect(a.IdempotencyKey, "cached replay "+a.LogicalID)
				return sdk.Result{Applied: true}, nil
			}},
	}
	p.Faults = []sdk.FaultSpec{
		{ID: "handler_failure", Description: "the warehouse handler fails on the order event and reserves nothing", Hypotheses: []string{"downstream_processing_failure"}},
		{ID: "partial_failure", Description: "the warehouse handler crashes after reserving part of the quantity (the remainder is lost)", Hypotheses: []string{"downstream_processing_failure"}},
		{ID: "duplicate_delivery", Description: "the order event is delivered twice to a handler without deduplication", Hypotheses: []string{"duplicate_processing", "redelivery"}},
		{ID: "drop_event", Description: "the order event never reaches the warehouse", Hypotheses: []string{"unobserved_events"}},
	}
	p.PreFault = func(e sdk.EntityView) sdk.EntityView {
		c := e.Clone()
		c.Set("erp", "quantity", sdk.Dec("0"))
		c.Set("warehouse", "reserved", sdk.Dec("0"))
		return c
	}
	p.Deliver = func(run *sdk.Run, ent *sdk.EntityView, params map[string]string, fault string) (bool, error) {
		q := params["expected"]
		if q == "" {
			return false, sdk.Invalid("expected quantity required")
		}
		ent.Set("erp", "quantity", sdk.Dec(q))
		cur := ent.Text("warehouse", "reserved")
		switch fault {
		case "":
			ent.Set("warehouse", "reserved", sdk.Dec(q))
		case "handler_failure", "drop_event":
			// nothing reserved
		case "partial_failure":
			if sdk.CmpDec(q, "1") <= 0 {
				return false, sdk.Conflict("quantity %s too small for a partial reservation", q)
			}
			half, _ := sdk.AddDec(q, "-1")
			ent.Set("warehouse", "reserved", sdk.Dec(half))
		case "duplicate_delivery":
			once, _ := sdk.AddDec(cur, q)
			twice, _ := sdk.AddDec(once, q)
			ent.Set("warehouse", "reserved", sdk.Dec(twice))
		default:
			return false, sdk.Invalid("fault %q is not implemented by %s", fault, Profile)
		}
		if fault != "" {
			run.Faults = append(run.Faults, fault)
		}
		run.Log = append(run.Log, "deliver order event "+ent.LogicalID+" fault="+fault)
		return fault != "", nil
	}
	p.Bump = func(run *sdk.Run, ent *sdk.EntityView) error {
		next, err := sdk.AddDec(ent.Text("erp", "quantity"), "1")
		if err != nil {
			return err
		}
		ent.Set("erp", "quantity", sdk.Dec(next))
		run.Log = append(run.Log, "newer upstream version "+ent.LogicalID)
		return nil
	}
	return p
}

// ShippingDemo is shipping-demo@1, a non-ERP profile: an order service is authoritative for
// a shipment's item count and status; the shipping service keeps items, status, a durable
// manifest (manifest_items) and a tracking read view (tracking_view).
func ShippingDemo() *sdk.Profile {
	p := &sdk.Profile{Name: ShippingProfile, FixtureVersion: "shipping-demo@1+fixture.1", EntityType: "shipment", AuthoritySource: "orders"}
	items := func(ent *sdk.EntityView) (sdk.Value, error) {
		v, ok := ent.Field("orders", "items")
		if !ok {
			return v, sdk.Conflict("authoritative order not available")
		}
		return v, nil
	}
	p.Adapters = []sdk.Adapter{
		fn{sdk.Spec{ID: "shipping.replay-order-event@1", Kind: "replay_event", Idempotency: "keyed", Description: "replay the order event into the shipping handler (idempotent by key)"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if err := sdk.CheckAfter(run, a); err != nil {
					return sdk.Result{}, err
				}
				if keyedOnce(run, a) {
					return sdk.Result{Deduplicated: true}, nil
				}
				if err := sdk.CheckPinned(p, ent, a); err != nil {
					return sdk.Result{}, err
				}
				n, err := items(ent)
				if err != nil {
					return sdk.Result{}, err
				}
				ent.Set("shipping", "items", n)
				if st, ok := ent.Field("orders", "status"); ok {
					ent.Set("shipping", "status", st)
				}
				run.Effect(a.IdempotencyKey, "replay order event "+a.LogicalID)
				run.Notify("shipment.updated")
				return sdk.Result{Applied: true}, nil
			}},
		fn{sdk.Spec{ID: "shipping.rebuild-manifest@1", Kind: "regenerate_projection", Idempotency: "natural", Description: "rebuild the shipment item count from the durable manifest"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if err := sdk.CheckAfter(run, a); err != nil {
					return sdk.Result{}, err
				}
				m, ok := ent.Field("shipping", "manifest_items")
				if !ok {
					return sdk.Result{}, sdk.Conflict("no durable manifest to rebuild from")
				}
				return natural(run, a, setIfChanged(ent, "shipping", "items", m), "rebuild manifest")
			}},
		fn{sdk.Spec{ID: "shipping.resync-backfill@1", Kind: "rerun_backfill", Idempotency: "natural", Description: "idempotent resync of shipments from the order service"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if err := sdk.CheckAfter(run, a); err != nil {
					return sdk.Result{}, err
				}
				if err := sdk.CheckPinned(p, ent, a); err != nil {
					return sdk.Result{}, err
				}
				n, err := items(ent)
				if err != nil {
					return sdk.Result{}, err
				}
				return natural(run, a, setIfChanged(ent, "shipping", "items", n), "resync")
			}},
		fn{sdk.Spec{ID: "shipping.cancel-compensation@1", Kind: "compensating_event", Idempotency: "keyed", Description: "emit a cancellation for a shipment whose order was cancelled"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if err := sdk.CheckAfter(run, a); err != nil {
					return sdk.Result{}, err
				}
				if keyedOnce(run, a) {
					return sdk.Result{Deduplicated: true}, nil
				}
				if ent.Text("orders", "status") != "CANCELLED" {
					return sdk.Result{}, sdk.Conflict("order is not cancelled: no compensation")
				}
				if ent.Text("shipping", "status") == "CANCELLED" {
					return sdk.Result{}, sdk.Conflict("shipment already cancelled")
				}
				ent.Set("shipping", "status", sdk.Str("CANCELLED"))
				ent.Set("shipping", "items", sdk.Dec("0"))
				run.Effect(a.IdempotencyKey, "cancel shipment "+a.LogicalID)
				run.Notify("shipment.cancelled")
				return sdk.Result{Applied: true}, nil
			}},
		fn{sdk.Spec{ID: "shipping.recompute-tracking-view@1", Kind: "recompute_view", Idempotency: "natural", Description: "recompute the tracking read view from the shipment status"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				if err := sdk.CheckAfter(run, a); err != nil {
					return sdk.Result{}, err
				}
				st, ok := ent.Field("shipping", "status")
				if !ok {
					return sdk.Result{}, sdk.Conflict("no shipment status to derive the view from")
				}
				return natural(run, a, setIfChanged(ent, "shipping", "tracking_view", st), "recompute tracking view")
			}},
		fn{sdk.Spec{ID: "shipping.naive-status-push@1", Kind: "replay_event", Idempotency: "unknown", NegativeControl: true, Description: "push the order again without deduplication (negative control)"},
			func(run *sdk.Run, ent *sdk.EntityView, a sdk.Action) (sdk.Result, error) {
				sum, err := sdk.AddDec(ent.Text("shipping", "items"), ent.Text("orders", "items"))
				if err != nil {
					return sdk.Result{}, sdk.Invalid("%s", err.Error())
				}
				ent.Set("shipping", "items", sdk.Dec(sum))
				run.Effect(a.IdempotencyKey, "naive push "+a.LogicalID)
				return sdk.Result{Applied: true}, nil
			}},
	}
	p.Faults = []sdk.FaultSpec{
		{ID: "drop_event", Description: "the order event never reaches the shipping service", Hypotheses: []string{"unobserved_events"}},
		{ID: "handler_failure", Description: "the shipping handler updates the status but fails before recording items", Hypotheses: []string{"downstream_processing_failure"}},
		{ID: "duplicate_delivery", Description: "the order event is processed twice", Hypotheses: []string{"duplicate_processing", "redelivery"}},
	}
	p.PreFault = func(e sdk.EntityView) sdk.EntityView {
		c := e.Clone()
		c.Set("orders", "items", sdk.Dec("0"))
		c.Set("shipping", "items", sdk.Dec("0"))
		return c
	}
	p.Deliver = func(run *sdk.Run, ent *sdk.EntityView, params map[string]string, fault string) (bool, error) {
		n := params["expected"]
		if n == "" {
			return false, sdk.Invalid("expected item count required")
		}
		ent.Set("orders", "items", sdk.Dec(n))
		switch fault {
		case "":
			ent.Set("shipping", "items", sdk.Dec(n))
		case "drop_event", "handler_failure":
			if fault == "handler_failure" {
				if st, ok := ent.Field("orders", "status"); ok {
					ent.Set("shipping", "status", st)
				}
			}
		case "duplicate_delivery":
			twice, _ := sdk.AddDec(n, n)
			ent.Set("shipping", "items", sdk.Dec(twice))
		default:
			return false, sdk.Invalid("fault %q is not implemented by %s", fault, ShippingProfile)
		}
		if fault != "" {
			run.Faults = append(run.Faults, fault)
		}
		run.Log = append(run.Log, "deliver order event "+ent.LogicalID+" fault="+fault)
		return fault != "", nil
	}
	p.Bump = func(run *sdk.Run, ent *sdk.EntityView) error {
		next, err := sdk.AddDec(ent.Text("orders", "items"), "1")
		if err != nil {
			return err
		}
		ent.Set("orders", "items", sdk.Dec(next))
		run.Log = append(run.Log, "newer upstream version "+ent.LogicalID)
		return nil
	}
	return p
}

// Fixtures returns every built-in lab profile by name.
func Fixtures() map[string]func() *sdk.Profile {
	return map[string]func() *sdk.Profile{Profile: ComposeDemo, ShippingProfile: ShippingDemo}
}
