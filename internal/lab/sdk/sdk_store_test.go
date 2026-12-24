package sdk

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type storeAdapter struct {
	spec Spec
}

func (a storeAdapter) Spec() Spec { return a.spec }
func (a storeAdapter) Apply(run *Run, _ *EntityView, x Action) (Result, error) {
	run.Effect(x.IdempotencyKey, "applied")
	return Result{Applied: true}, nil
}

func storeProfile() *Profile {
	return &Profile{Name: "store-demo@1", Adapters: []Adapter{
		storeAdapter{Spec{ID: "a.replay@1", Kind: "replay_event", Idempotency: "keyed"}},
		storeAdapter{Spec{ID: "a.fix@1", Kind: "manual_correction", Idempotency: "natural"}},
	}, Faults: []FaultSpec{{ID: "handler_failure"}}}
}

// Apply refuses what a lab must never execute and what the profile does not implement.
func TestStoreSDKApplyRefusals(t *testing.T) {
	p := storeProfile()
	ent := EntityView{LogicalID: "order:lab-01"}
	run := NewTestRun(ent)
	for _, c := range []struct {
		name, adapter string
		a             Action
		status        int
	}{
		{"direct", "a.direct-write@1", Action{LogicalID: ent.LogicalID}, 403},
		{"unknown", "a.other@1", Action{LogicalID: ent.LogicalID}, 404},
		{"manual kind", "a.fix@1", Action{LogicalID: ent.LogicalID}, 403},
		{"missing entity", "a.replay@1", Action{LogicalID: "order:lab-02", IdempotencyKey: "k"}, 409},
		{"missing key", "a.replay@1", Action{LogicalID: ent.LogicalID}, 400},
		{"ok", "a.replay@1", Action{LogicalID: ent.LogicalID, IdempotencyKey: "k"}, 200},
	} {
		_, err := Apply(p, run, c.adapter, c.a)
		if got := Status(err); got != c.status {
			t.Errorf("%s: want %d, got %d (%v)", c.name, c.status, got, err)
		}
	}
	if Status(errors.New("plain")) != 500 {
		t.Fatal("an untyped error is a 500")
	}
	if _, ok := p.Fault("clock_skew"); ok {
		t.Fatal("unknown fault found")
	}
	if _, ok := p.Fault("handler_failure"); !ok {
		t.Fatal("declared fault not found")
	}
}

// RunContract reports cases for missing adapters and failed expectations; Coverage lists
// every adapter without positive and negative cases and every missing action kind.
func TestStoreSDKContractAndCoverage(t *testing.T) {
	p := storeProfile()
	errs := RunContract(p, []Case{
		{Name: "missing", Adapter: "a.none@1", Do: func(*Profile) error { return nil }},
		{Name: "fails", Adapter: "a.replay@1", Do: func(*Profile) error { return errors.New("wrong state") }},
		{Name: "passes", Adapter: "a.replay@1", Positive: true, Do: func(*Profile) error { return nil }},
	})
	if len(errs) != 2 || !strings.Contains(errs[0].Error(), "not implemented") || !strings.Contains(errs[1].Error(), "wrong state") {
		t.Fatalf("contract errors: %v", errs)
	}
	err := Coverage(p, []Case{{Name: "pos", Adapter: "a.replay@1", Positive: true}})
	if err == nil {
		t.Fatal("incomplete coverage must be reported")
	}
	for _, want := range []string{"a.replay@1: no negative case", "a.fix@1: no positive case", "no approved adapter for action kind recompute_view"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("coverage error lacks %q: %v", want, err)
		}
	}
}

// Decimal helpers are exact; invalid operands are refused (AddDec) or count as zero (CmpDec);
// a value's unit survives encoding.
func TestStoreSDKDecimalsAndValues(t *testing.T) {
	if got, err := AddDec("1.25", "2.5"); err != nil || got != "3.75" {
		t.Fatalf("AddDec: %q %v", got, err)
	}
	if got, err := AddDec("bogus", "2"); err != nil || got != "2" {
		t.Fatalf("AddDec with invalid a: %q %v", got, err)
	}
	if _, err := AddDec("1", "x"); err == nil {
		t.Fatal("invalid b must be refused")
	}
	if CmpDec("x", "y") != 0 || CmpDec("2", "10") != -1 {
		t.Fatal("CmpDec")
	}
	unit := "kg"
	b, err := json.Marshal(Value{T: "dec", V: "1", Unit: &unit})
	if err != nil || string(b) != `{"t":"dec","unit":"kg","v":"1"}` {
		t.Fatalf("value: %s %v", b, err)
	}
}
