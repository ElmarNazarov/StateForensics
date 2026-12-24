package main

import (
	"os"
	"strings"
	"testing"
)

// The second hand-authored corpus loads, is pinned by its own lock, covers 30-40 cases in at
// least 10 families none of which the generator produces, and has at least six cases whose
// correct answer is to abstain (every entity NON_DEFINITIVE, or the cause abstains).
func TestUnseenV2CorpusIsLockedAndCoversAbstention(t *testing.T) {
	dir := "../unseen-v2/cases"
	cases, err := LoadUnseen(dir)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := unseenDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := os.ReadFile("../unseen-v2-holdout.lock")
	if err != nil || strings.TrimSpace(string(lock)) != digest {
		t.Fatalf("unseen v2 corpus does not match benchmarks/unseen-v2-holdout.lock (%s): the holdout is locked", digest)
	}
	generated := map[string]bool{}
	for _, v := range suite {
		generated[v.variant], generated[v.cat] = true, true
	}
	families := map[string]bool{}
	abstainCases := 0
	for _, c := range cases {
		families[c.Family] = true
		if generated[c.Family] {
			t.Errorf("%s: family %q is produced by the generator", c.ID, c.Family)
		}
		all := true
		for _, want := range c.Truth.Categories {
			all = all && wantsAbstention(want)
		}
		if all || c.Truth.Cause == causeAbstain {
			abstainCases++
		}
	}
	if len(cases) < 30 || len(cases) > 40 || len(families) < 10 {
		t.Fatalf("%d cases in %d families, want 30-40 in >= 10", len(cases), len(families))
	}
	if abstainCases < 6 {
		t.Fatalf("%d abstention cases, want >= 6", abstainCases)
	}
}

func TestIngestAnomaliesMustBeIntended(t *testing.T) {
	if err := compareAnomalies([]string{"gap"}, []string{"gap"}); err != nil {
		t.Fatal(err)
	}
	if compareAnomalies(nil, []string{"quarantine"}) == nil {
		t.Fatal("an unintended quarantine must invalidate the fixture")
	}
	if compareAnomalies([]string{"quarantine"}, nil) == nil {
		t.Fatal("an intended quarantine that did not happen must invalidate the fixture")
	}
}

func TestBaselineReadsStreamAndCDCRows(t *testing.T) {
	c := &UnseenCase{unwrapRows: true, Baseline: UnseenBaseline{EntityType: "e", Left: baselineSide{Key: []string{"k"}, Value: "v"}, Right: baselineSide{Key: []string{"k"}, Value: "v"}},
		Left:  UnseenSource{Records: []map[string]any{{"topic": "t", "offset": 0, "value": map[string]any{"op": "u", "after": map[string]any{"k": "A", "v": "1"}}}}},
		Right: UnseenSource{Records: []map[string]any{{"topic": "t", "offset": 0, "value": map[string]any{"k": "A", "v": "1"}}}}}
	if got := c.baseline()["e:A"]; got != "MATCHED" {
		t.Fatalf("baseline = %q, want MATCHED from the message value and CDC after state", got)
	}
}
