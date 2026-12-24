package main

import (
	"math"
	"testing"
)

// TestLinfit: the extrapolation of the SF-NFR-18 drill evaluates a least-squares line and a
// power law at the reference size (scale 1); the larger one counts.
func TestLinfit(t *testing.T) {
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-6 }
	f := linfit([]float64{0.1, 0.2, 0.5}, []float64{12, 22, 52}) // y = 2 + 100x
	if !near(f.Intercept, 2) || !near(f.Slope, 100) || !near(f.AtRef, 102) {
		t.Fatalf("linear fit: %+v", f)
	}
	g := linfit([]float64{0.1, 0.2, 0.4}, []float64{1, 4, 16}) // y = 100 x^2
	if !near(g.Exponent, 2) || !near(g.PowerAtRef, 100) || g.worst() != g.PowerAtRef || g.AtRef >= g.PowerAtRef {
		t.Fatalf("power fit: %+v", g)
	}
	if one := linfit([]float64{0.5}, []float64{10}); !near(one.AtRef, 20) || !near(one.worst(), 20) {
		t.Fatalf("one point scales proportionally: %+v", one)
	}
}
