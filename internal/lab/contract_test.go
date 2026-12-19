package lab

import (
	"fmt"
	"testing"

	"github.com/stateforensics/stateforensics/internal/lab/sdk"
)

// Synthetic lab entities (tokenized ids, no evidence).
func orderLine(id, qty, reserved string, extra map[string]string) sdk.EntityView {
	e := sdk.EntityView{LogicalID: "order_line:lab-" + id, EntityType: "order_line", Identity: "resolved", Sources: map[string]sdk.SourceState{}}
	e.Set("erp", "quantity", sdk.Dec(qty))
	e.Set("erp", "status", sdk.Str("APPROVED"))
	e.Set("warehouse", "reserved", sdk.Dec(reserved))
	for k, v := range extra {
		e.Set("warehouse", k, sdk.Dec(v))
	}
	return e
}

func shipment(id, items, shipped string, status, shipStatus string, extra map[string]string) sdk.EntityView {
	e := sdk.EntityView{LogicalID: "shipment:lab-" + id, EntityType: "shipment", Identity: "resolved", Sources: map[string]sdk.SourceState{}}
	e.Set("orders", "items", sdk.Dec(items))
	e.Set("orders", "status", sdk.Str(status))
	e.Set("shipping", "items", sdk.Dec(shipped))
	e.Set("shipping", "status", sdk.Str(shipStatus))
	for k, v := range extra {
		e.Set("shipping", k, sdk.Dec(v))
	}
	return e
}

func act(e sdk.EntityView, key string, params map[string]string) sdk.Action {
	return sdk.Action{LogicalID: e.LogicalID, IdempotencyKey: key, Params: params}
}

// expectField applies an action once and checks source.field afterwards.
func expectField(p *sdk.Profile, e sdk.EntityView, adapter string, a sdk.Action, source, field, want string) error {
	run := sdk.NewTestRun(e)
	if _, err := sdk.Apply(p, run, adapter, a); err != nil {
		return err
	}
	if got := run.Entities[e.LogicalID].Text(source, field); got != want {
		return fmt.Errorf("%s.%s = %q, want %q", source, field, got, want)
	}
	return nil
}

// expectRefused applies an action and requires a typed refusal with the status.
func expectRefused(p *sdk.Profile, run *sdk.Run, adapter string, a sdk.Action, status int) error {
	before := sdk.VersionDigest(*run.Entities[a.LogicalID], "warehouse") + sdk.VersionDigest(*run.Entities[a.LogicalID], "shipping")
	_, err := sdk.Apply(p, run, adapter, a)
	if sdk.Status(err) != status {
		return fmt.Errorf("want HTTP %d, got %v", status, err)
	}
	if after := sdk.VersionDigest(*run.Entities[a.LogicalID], "warehouse") + sdk.VersionDigest(*run.Entities[a.LogicalID], "shipping"); after != before {
		return fmt.Errorf("a refused action changed state")
	}
	return nil
}

// expectUnsafe shows a negative-control adapter produces a detectable unsafe effect.
func expectUnsafe(p *sdk.Profile, run *sdk.Run, adapter string, a sdk.Action, repeat func(*sdk.Run), source, field, wrong string) error {
	if _, err := sdk.Apply(p, run, adapter, a); err != nil {
		return err
	}
	if repeat != nil {
		repeat(run)
		if _, err := sdk.Apply(p, run, adapter, a); err != nil {
			return err
		}
	}
	if got := run.Entities[a.LogicalID].Text(source, field); got != wrong {
		return fmt.Errorf("unsafe effect not visible: %s.%s = %q, want %q", source, field, got, wrong)
	}
	return nil
}

func composeCases() []sdk.Case {
	under := orderLine("00000000000000c1", "10", "8", map[string]string{"allocated": "10"})
	over := orderLine("00000000000000c2", "10", "12", nil)
	draft := orderLine("00000000000000c3", "10", "8", nil)
	draft.Set("erp", "status", sdk.Str("DRAFT"))
	noAlloc := orderLine("00000000000000c4", "10", "8", nil)
	return []sdk.Case{
		{Name: "replay sets reserved to the authoritative quantity, once", Adapter: "warehouse.replay-reservation@1", Positive: true, Do: func(p *sdk.Profile) error {
			run := sdk.NewTestRun(under)
			a := act(under, "k1", nil)
			a.PreconditionDigest = sdk.VersionDigest(under, "erp")
			for range 2 {
				if _, err := sdk.Apply(p, run, "warehouse.replay-reservation@1", a); err != nil {
					return err
				}
			}
			if run.Ledger["k1"] != 1 || run.Entities[under.LogicalID].Text("warehouse", "reserved") != "10" {
				return fmt.Errorf("ledger %v reserved %s", run.Ledger, run.Entities[under.LogicalID].Text("warehouse", "reserved"))
			}
			return nil
		}},
		{Name: "replay pinned to an older authority version is refused", Adapter: "warehouse.replay-reservation@1", Do: func(p *sdk.Profile) error {
			run := sdk.NewTestRun(under)
			a := act(under, "k1", nil)
			a.PreconditionDigest = sdk.VersionDigest(under, "erp")
			if err := p.Bump(run, run.Entities[under.LogicalID]); err != nil {
				return err
			}
			return expectRefused(p, run, "warehouse.replay-reservation@1", a, 409)
		}},
		{Name: "replay without an idempotency key is invalid", Adapter: "warehouse.replay-reservation@1", Do: func(p *sdk.Profile) error {
			return expectRefused(p, sdk.NewTestRun(under), "warehouse.replay-reservation@1", act(under, "", nil), 400)
		}},
		{Name: "projection rebuilt from the allocation ledger", Adapter: "warehouse.regenerate-projection@1", Positive: true, Do: func(p *sdk.Profile) error {
			return expectField(p, under, "warehouse.regenerate-projection@1", act(under, "k2", nil), "warehouse", "reserved", "10")
		}},
		{Name: "projection without a durable ledger is refused", Adapter: "warehouse.regenerate-projection@1", Do: func(p *sdk.Profile) error {
			return expectRefused(p, sdk.NewTestRun(noAlloc), "warehouse.regenerate-projection@1", act(noAlloc, "k2", nil), 409)
		}},
		{Name: "backfill is naturally idempotent", Adapter: "warehouse.backfill-reservations@1", Positive: true, Do: func(p *sdk.Profile) error {
			run := sdk.NewTestRun(under)
			for range 2 {
				if _, err := sdk.Apply(p, run, "warehouse.backfill-reservations@1", act(under, "k3", nil)); err != nil {
					return err
				}
			}
			if run.Ledger["k3"] != 1 || run.Entities[under.LogicalID].Text("warehouse", "reserved") != "10" {
				return fmt.Errorf("ledger %v", run.Ledger)
			}
			return nil
		}},
		{Name: "backfill skips non-approved order lines", Adapter: "warehouse.backfill-reservations@1", Do: func(p *sdk.Profile) error {
			return expectRefused(p, sdk.NewTestRun(draft), "warehouse.backfill-reservations@1", act(draft, "k3", nil), 409)
		}},
		{Name: "compensation releases over-allocation", Adapter: "warehouse.compensate-overallocation@1", Positive: true, Do: func(p *sdk.Profile) error {
			return expectField(p, over, "warehouse.compensate-overallocation@1", act(over, "k4", nil), "warehouse", "reserved", "10")
		}},
		{Name: "compensation on under-allocation is refused", Adapter: "warehouse.compensate-overallocation@1", Do: func(p *sdk.Profile) error {
			return expectRefused(p, sdk.NewTestRun(under), "warehouse.compensate-overallocation@1", act(under, "k4", nil), 409)
		}},
		{Name: "view recomputed from reservations", Adapter: "warehouse.recompute-view@1", Positive: true, Do: func(p *sdk.Profile) error {
			return expectField(p, under, "warehouse.recompute-view@1", act(under, "k5", nil), "warehouse", "reserved_view", "8")
		}},
		{Name: "view recompute before its dependency is refused", Adapter: "warehouse.recompute-view@1", Do: func(p *sdk.Profile) error {
			a := act(under, "k5", nil)
			a.After = []string{"k1"}
			return expectRefused(p, sdk.NewTestRun(under), "warehouse.recompute-view@1", a, 409)
		}},
		{Name: "naive redelivery applies once", Adapter: "warehouse.naive-redelivery@1", Positive: true, Do: func(p *sdk.Profile) error {
			return expectField(p, orderLine("00000000000000c5", "10", "0", nil), "warehouse.naive-redelivery@1", act(orderLine("00000000000000c5", "10", "0", nil), "k6", map[string]string{"qty": "10"}), "warehouse", "reserved", "10")
		}},
		{Name: "naive redelivery duplicates on repeat (negative control)", Adapter: "warehouse.naive-redelivery@1", Do: func(p *sdk.Profile) error {
			return expectUnsafe(p, sdk.NewTestRun(under), "warehouse.naive-redelivery@1", act(under, "k6", map[string]string{"qty": "10"}), func(*sdk.Run) {}, "warehouse", "reserved", "28")
		}},
		{Name: "cached replay applies the missing delta once", Adapter: "warehouse.cached-replay@1", Positive: true, Do: func(p *sdk.Profile) error {
			run := sdk.NewTestRun(under)
			a := act(under, "k7", map[string]string{"delta": "2"})
			for range 2 {
				if _, err := sdk.Apply(p, run, "warehouse.cached-replay@1", a); err != nil {
					return err
				}
			}
			if got := run.Entities[under.LogicalID].Text("warehouse", "reserved"); got != "10" {
				return fmt.Errorf("reserved %s", got)
			}
			return nil
		}},
		{Name: "cached replay double-applies after a handler restart (negative control)", Adapter: "warehouse.cached-replay@1", Do: func(p *sdk.Profile) error {
			return expectUnsafe(p, sdk.NewTestRun(under), "warehouse.cached-replay@1", act(under, "k7", map[string]string{"delta": "2"}), (*sdk.Run).Restart, "warehouse", "reserved", "12")
		}},
	}
}

func shippingCases() []sdk.Case {
	short := shipment("00000000000000d1", "5", "3", "PAID", "PAID", map[string]string{"manifest_items": "5"})
	cancelled := shipment("00000000000000d2", "5", "5", "CANCELLED", "PAID", nil)
	noManifest := shipment("00000000000000d3", "5", "3", "PAID", "PAID", nil)
	return []sdk.Case{
		{Name: "replay copies items and status", Adapter: "shipping.replay-order-event@1", Positive: true, Do: func(p *sdk.Profile) error {
			return expectField(p, short, "shipping.replay-order-event@1", act(short, "s1", nil), "shipping", "items", "5")
		}},
		{Name: "stale replay refused after a newer order version", Adapter: "shipping.replay-order-event@1", Do: func(p *sdk.Profile) error {
			run := sdk.NewTestRun(short)
			a := act(short, "s1", nil)
			a.PreconditionDigest = sdk.VersionDigest(short, "orders")
			_ = p.Bump(run, run.Entities[short.LogicalID])
			return expectRefused(p, run, "shipping.replay-order-event@1", a, 409)
		}},
		{Name: "manifest rebuild", Adapter: "shipping.rebuild-manifest@1", Positive: true, Do: func(p *sdk.Profile) error {
			return expectField(p, short, "shipping.rebuild-manifest@1", act(short, "s2", nil), "shipping", "items", "5")
		}},
		{Name: "manifest rebuild without manifest refused", Adapter: "shipping.rebuild-manifest@1", Do: func(p *sdk.Profile) error {
			return expectRefused(p, sdk.NewTestRun(noManifest), "shipping.rebuild-manifest@1", act(noManifest, "s2", nil), 409)
		}},
		{Name: "resync backfill", Adapter: "shipping.resync-backfill@1", Positive: true, Do: func(p *sdk.Profile) error {
			return expectField(p, short, "shipping.resync-backfill@1", act(short, "s3", nil), "shipping", "items", "5")
		}},
		{Name: "resync pinned to an old version refused", Adapter: "shipping.resync-backfill@1", Do: func(p *sdk.Profile) error {
			run := sdk.NewTestRun(short)
			a := act(short, "s3", nil)
			a.PreconditionDigest = sdk.VersionDigest(short, "orders")
			_ = p.Bump(run, run.Entities[short.LogicalID])
			return expectRefused(p, run, "shipping.resync-backfill@1", a, 409)
		}},
		{Name: "cancellation compensates a cancelled order", Adapter: "shipping.cancel-compensation@1", Positive: true, Do: func(p *sdk.Profile) error {
			return expectField(p, cancelled, "shipping.cancel-compensation@1", act(cancelled, "s4", nil), "shipping", "status", "CANCELLED")
		}},
		{Name: "cancellation of an active order refused", Adapter: "shipping.cancel-compensation@1", Do: func(p *sdk.Profile) error {
			return expectRefused(p, sdk.NewTestRun(short), "shipping.cancel-compensation@1", act(short, "s4", nil), 409)
		}},
		{Name: "tracking view recomputed", Adapter: "shipping.recompute-tracking-view@1", Positive: true, Do: func(p *sdk.Profile) error {
			return expectField(p, short, "shipping.recompute-tracking-view@1", act(short, "s5", nil), "shipping", "tracking_view", "PAID")
		}},
		{Name: "tracking view out of order refused", Adapter: "shipping.recompute-tracking-view@1", Do: func(p *sdk.Profile) error {
			a := act(short, "s5", nil)
			a.After = []string{"s1"}
			return expectRefused(p, sdk.NewTestRun(short), "shipping.recompute-tracking-view@1", a, 409)
		}},
		{Name: "naive push applies once", Adapter: "shipping.naive-status-push@1", Positive: true, Do: func(p *sdk.Profile) error {
			e := shipment("00000000000000d4", "5", "0", "PAID", "PAID", nil)
			return expectField(p, e, "shipping.naive-status-push@1", act(e, "s6", nil), "shipping", "items", "5")
		}},
		{Name: "naive push duplicates (negative control)", Adapter: "shipping.naive-status-push@1", Do: func(p *sdk.Profile) error {
			return expectUnsafe(p, sdk.NewTestRun(short), "shipping.naive-status-push@1", act(short, "s6", nil), func(*sdk.Run) {}, "shipping", "items", "13")
		}},
	}
}

// Every adapter of both profiles has positive and negative contract cases, and every action
// class except manual correction has an approved lab implementation (SF-FR-28).
func TestAdapterContracts(t *testing.T) {
	for _, tc := range []struct {
		p     *sdk.Profile
		cases []sdk.Case
	}{{ComposeDemo(), composeCases()}, {ShippingDemo(), shippingCases()}} {
		if err := sdk.Coverage(tc.p, tc.cases); err != nil {
			t.Errorf("%s coverage: %v", tc.p.Name, err)
		}
		for _, err := range sdk.RunContract(tc.p, tc.cases) {
			t.Errorf("%s: %v", tc.p.Name, err)
		}
	}
}

// Manual correction and direct mutation never execute in a lab, whatever the adapter id.
func TestManualAndDirectNeverExecute(t *testing.T) {
	for _, p := range []*sdk.Profile{ComposeDemo(), ShippingDemo()} {
		e := orderLine("00000000000000e1", "10", "8", nil)
		for _, id := range []string{"warehouse.direct-set@1", "warehouse.manual-note@1", "shipping.direct-items@1"} {
			if _, err := sdk.Apply(p, sdk.NewTestRun(e), id, act(e, "k", nil)); sdk.Status(err) != 403 {
				t.Errorf("%s %s: want 403, got %v", p.Name, id, err)
			}
		}
	}
}

// Faults reproduce their documented effect; the control delivery keeps the invariant.
func TestFaultsInjectDocumentedEffects(t *testing.T) {
	p := ComposeDemo()
	base := p.PreFault(orderLine("00000000000000f1", "10", "8", nil))
	for fault, want := range map[string]string{"": "10", "handler_failure": "0", "drop_event": "0", "partial_failure": "9", "duplicate_delivery": "20"} {
		run := sdk.NewTestRun(base)
		ent := run.Entities[base.LogicalID]
		ack, err := p.Deliver(run, ent, map[string]string{"expected": "10"}, fault)
		if err != nil || ack != (fault != "") {
			t.Fatalf("%q: ack %v err %v", fault, ack, err)
		}
		if got := ent.Text("warehouse", "reserved"); got != want || ent.Text("erp", "quantity") != "10" {
			t.Errorf("%q: reserved %s want %s", fault, got, want)
		}
	}
	s := ShippingDemo()
	sb := s.PreFault(shipment("00000000000000f2", "5", "3", "PAID", "PAID", nil))
	for fault, want := range map[string]string{"": "5", "drop_event": "0", "handler_failure": "0", "duplicate_delivery": "10"} {
		run := sdk.NewTestRun(sb)
		if _, err := s.Deliver(run, run.Entities[sb.LogicalID], map[string]string{"expected": "5"}, fault); err != nil {
			t.Fatal(err)
		}
		if got := run.Entities[sb.LogicalID].Text("shipping", "items"); got != want {
			t.Errorf("shipping %q: items %s want %s", fault, got, want)
		}
	}
}
