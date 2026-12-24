package lab

import (
	"sort"
	"testing"

	"github.com/stateforensics/stateforensics/internal/lab/sdk"
)

// Every approved adapter of the built-in profiles refuses an action whose dependency was not
// applied (out-of-order delivery, SF-FR-29), and refuses to act on an entity that carries
// none of the state it derives from instead of inventing values.
func TestStoreLabProfileAdaptersRefuseUnsafeInput(t *testing.T) {
	names := []string{}
	for n := range Fixtures() {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		p := Fixtures()[name]()
		for _, ad := range p.Adapters {
			spec := ad.Spec()
			if spec.NegativeControl {
				continue
			}
			ent := sdk.EntityView{LogicalID: p.EntityType + ":lab-00000000000000b1", EntityType: p.EntityType, Sources: map[string]sdk.SourceState{}}
			run := sdk.NewTestRun(ent)
			a := sdk.Action{LogicalID: ent.LogicalID, IdempotencyKey: "k1", After: []string{"k0"}, Params: map[string]string{}}
			if _, err := sdk.Apply(p, run, spec.ID, a); sdk.Status(err) != 409 {
				t.Errorf("%s %s: unmet dependency: want 409, got %v", name, spec.ID, err)
			}
			a.After = nil
			if _, err := sdk.Apply(p, run, spec.ID, a); err == nil {
				t.Errorf("%s %s: an entity without state must be refused", name, spec.ID)
			}
		}
	}
}
