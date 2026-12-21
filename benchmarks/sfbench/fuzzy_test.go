package main

import "testing"

// The fuzzy suite is generated from fixed seeds: the same digest every time, and labels that
// cover every outcome class the scorer distinguishes.
func TestFuzzySuiteIsDeterministicAndLabelled(t *testing.T) {
	a, b := FuzzySuite(), FuzzySuite()
	if fuzzyHoldoutDigest(a) != fuzzyHoldoutDigest(b) {
		t.Fatal("fuzzy suite is not deterministic")
	}
	kinds := map[string]bool{}
	for _, c := range a {
		for d, truth := range c.Truth {
			kinds[c.Kind[d]] = true
			if truth == fuzzyAmbiguous && len(c.AmbiguousWith[d]) != 2 {
				t.Fatalf("%s/%s: ambiguous record without its two orders", c.ID, d)
			}
		}
	}
	for _, k := range []string{"exact", "typo", "hard_negative_amount", "hard_negative_sister_company", "fee_deducted", "duplicate_order", "negative_unrelated"} {
		if !kinds[k] {
			t.Fatalf("variant %s missing from the suite", k)
		}
	}
}

func TestFuzzyScoring(t *testing.T) {
	rs := []fuzzyRecord{
		{Truth: "payment:a", Candidates: []string{"payment:a"}, Reason: "fuzzy_requires_review", Outcome: "tp"},
		{Truth: "payment:b", Candidates: []string{"payment:x", "payment:b"}, Reason: "fuzzy_margin_insufficient", Outcome: "fp_wrong"},
		{Truth: fuzzyNone, Candidates: []string{"payment:y"}, Reason: "fuzzy_requires_review", Outcome: "fp_negative"},
		{Truth: "payment:c", Outcome: "fn"},
		{Truth: fuzzyNone, Outcome: "tn"},
		{Truth: fuzzyAmbiguous, Candidates: []string{"payment:d", "payment:e"}, Reason: "fuzzy_margin_insufficient", Outcome: "ambiguous_held"},
	}
	s := summarizeFuzzy(rs, 1, 0)
	if s.Top1Precision != 1.0/3 || s.Positives != 3 || s.Negatives != 2 || s.Ambiguous != 1 {
		t.Fatalf("summary: %+v", s)
	}
	if s.RecallAtK != 2.0/3 || s.Top1Recall != 1.0/3 || s.ClearWinnerPrec != 0.5 || s.AmbiguousHeldRate != 1 {
		t.Fatalf("recall/clear-winner: %+v", s)
	}
	if ci := wilson(95, 100); !(ci[0] > 0.88 && ci[0] < 0.9 && ci[1] > 0.97 && ci[1] < 0.99) {
		t.Fatalf("wilson(95,100) = %v", ci)
	}
}
