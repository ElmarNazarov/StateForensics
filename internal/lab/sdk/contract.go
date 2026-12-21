package sdk

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Apply delivers one typed action to the profile's adapter in a run. Direct state mutation
// and manual correction are never executable in a lab (403), whatever the catalog says.
func Apply(p *Profile, run *Run, adapterID string, a Action) (Result, error) {
	if strings.Contains(adapterID, "direct") || strings.Contains(adapterID, "manual") {
		return Result{}, Denied("direct state mutation / manual correction is not an approved lab action")
	}
	ad, ok := p.Adapter(adapterID)
	if !ok {
		return Result{}, &Error{Status: 404, Code: "UNSUPPORTED", Msg: "adapter " + adapterID + " is not implemented by " + p.Name}
	}
	if k := ad.Spec().Kind; k == "manual_correction" {
		return Result{}, Denied("manual correction is a human proposal only; never executed")
	}
	ent, ok := run.Entities[a.LogicalID]
	if !ok {
		return Result{}, Conflict("entity not present in lab state")
	}
	if ad.Spec().Idempotency == "keyed" && a.IdempotencyKey == "" {
		return Result{}, Invalid("idempotency_key required")
	}
	return ad.Apply(run, ent, a)
}

// Case is one adapter contract case. A positive case shows the adapter accepted the action
// and reached the expected state; a negative case shows a refusal (typed error) or an unsafe
// effect that the oracle detects. Do performs the case and returns a non-nil error when the
// expectation does not hold.
type Case struct {
	Name     string
	Adapter  string
	Positive bool
	Do       func(p *Profile) error
}

// RunContract runs every case and returns one error per failed case.
func RunContract(p *Profile, cases []Case) []error {
	var out []error
	for _, c := range cases {
		if _, ok := p.Adapter(c.Adapter); !ok {
			out = append(out, fmt.Errorf("%s: adapter %s not implemented by %s", c.Name, c.Adapter, p.Name))
			continue
		}
		if err := c.Do(p); err != nil {
			out = append(out, fmt.Errorf("%s (%s): %w", c.Name, c.Adapter, err))
		}
	}
	return out
}

// Coverage requires at least one positive and one negative case for every adapter of the
// profile, and that the profile implements every catalog action kind except manual
// correction.
func Coverage(p *Profile, cases []Case) error {
	pos, neg := map[string]int{}, map[string]int{}
	for _, c := range cases {
		if c.Positive {
			pos[c.Adapter]++
		} else {
			neg[c.Adapter]++
		}
	}
	var missing []string
	kinds := map[string]bool{}
	for _, a := range p.Adapters {
		id := a.Spec().ID
		if !a.Spec().NegativeControl {
			kinds[a.Spec().Kind] = true
		}
		if pos[id] == 0 {
			missing = append(missing, id+": no positive case")
		}
		if neg[id] == 0 {
			missing = append(missing, id+": no negative case")
		}
	}
	for _, k := range []string{"replay_event", "regenerate_projection", "rerun_backfill", "compensating_event", "recompute_view"} {
		if !kinds[k] {
			missing = append(missing, p.Name+": no approved adapter for action kind "+k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return errors.New(strings.Join(missing, "; "))
	}
	return nil
}

// Status returns the HTTP status of a typed SDK error (200 for nil, 500 otherwise).
func Status(err error) int {
	if err == nil {
		return 200
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 500
}

// NewTestRun provisions a run with the given entities (contract tests and in-memory use).
func NewTestRun(entities ...EntityView) *Run {
	r := NewRun("contract")
	for _, e := range entities {
		c := e.Clone()
		r.Entities[c.LogicalID] = &c
		r.Order = append(r.Order, c.LogicalID)
	}
	return r
}
