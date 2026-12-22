package main

import (
	"os"
	"strings"
	"testing"
)

// The hand-authored corpus loads, is pinned by its lock, covers at least 24 cases in at
// least 8 families, shares no family with the generator, and labels abstentions.
func TestUnseenCorpusIsLockedAndIndependentOfTheGenerator(t *testing.T) {
	cases, err := LoadUnseen("../unseen/cases")
	if err != nil {
		t.Fatal(err)
	}
	digest, err := unseenDigest("../unseen/cases")
	if err != nil {
		t.Fatal(err)
	}
	lock, err := os.ReadFile("../unseen-holdout.lock")
	if err != nil || strings.TrimSpace(string(lock)) != digest {
		t.Fatalf("unseen corpus does not match benchmarks/unseen-holdout.lock (%s): the holdout is locked", digest)
	}
	generated := map[string]bool{}
	for _, v := range suite {
		generated[v.variant], generated[v.cat] = true, true
	}
	families := map[string]bool{}
	abstain, causeAbs, notKnowable := 0, 0, 0
	for _, c := range cases {
		families[c.Family] = true
		if generated[c.Family] {
			t.Errorf("%s: family %q is produced by the generator", c.ID, c.Family)
		}
		for _, want := range c.Truth.Categories {
			if wantsAbstention(want) {
				abstain++
			}
		}
		if c.Truth.Cause == causeAbstain {
			causeAbs++
		}
		if !c.Truth.Knowable {
			notKnowable++
		}
	}
	if len(cases) < 24 || len(families) < 8 {
		t.Fatalf("%d cases in %d families, want >= 24 in >= 8", len(cases), len(families))
	}
	if abstain == 0 || causeAbs == 0 || notKnowable == 0 {
		t.Fatalf("abstention labels %d, cause abstentions %d, not-knowable cases %d: each must be present", abstain, causeAbs, notKnowable)
	}
}

func TestUnseenScoringCountsFalseDefinitives(t *testing.T) {
	c := &UnseenCase{ID: "X", Family: "f", Truth: UnseenTruth{Knowable: true, Categories: map[string]string{
		"a": nonDefinitive, "b": "CONFIRMED_MISMATCH", "c": "MATCHED", "d": nonDefinitive}}}
	r := caseResult{ID: "X", Got: map[string]string{"a": "SOURCE_GAP", "b": "CONFIRMED_MISMATCH", "c": "CONFIRMED_MISMATCH", "d": "MATCHED"},
		Unexpected: map[string]string{"z": "CONFIRMED_MISMATCH", "y": "AMBIGUOUS_IDENTITY"}}
	res := scoreUnseen(c, r)
	if res.CaseOK {
		t.Fatal("case with false verdicts scored ok")
	}
	s := summarizeUnseen([]UnseenCaseResult{res}, 0)
	// a ok (abstained); b ok; c false CONFIRMED; d false MATCHED; z unexpected CONFIRMED.
	if s.All.Entities != 5 || s.All.Correct != 2 {
		t.Fatalf("entities/correct = %d/%d, want 5/2", s.All.Entities, s.All.Correct)
	}
	if s.All.DefinitiveVerdicts != 4 || s.All.FalseDefinitive != 3 {
		t.Fatalf("definitive/false = %d/%d, want 4/3", s.All.DefinitiveVerdicts, s.All.FalseDefinitive)
	}
	if s.All.AbstainTruth != 3 || s.All.CommittedOnAbstain != 2 {
		t.Fatalf("abstain truth/committed = %d/%d, want 3/2", s.All.AbstainTruth, s.All.CommittedOnAbstain)
	}
	if len(s.Defects) != 3 {
		t.Fatalf("defects = %v, want 3", s.Defects)
	}
	if !entityOK(nonDefinitive, "PENDING_WINDOW") || entityOK(nonDefinitive, notEvaluated) || entityOK(nonDefinitive, "EXPECTED_DIFFERENCE") {
		t.Fatal("NON_DEFINITIVE must accept non-verdict categories only")
	}
}

func TestUnseenCauseOverclaimIsADefect(t *testing.T) {
	c := &UnseenCase{ID: "X", Family: "f", Truth: UnseenTruth{Categories: map[string]string{"a": "CONFIRMED_MISMATCH"}, Cause: causeAbstain, Focus: "a"}}
	r := caseResult{ID: "X", Got: map[string]string{"a": "CONFIRMED_MISMATCH"}, CauseWant: causeAbstain, CauseGot: "duplicate_processing", CauseClass: "MECHANISM_SUPPORTED"}
	res := scoreUnseen(c, r)
	res.focus = "a"
	s := summarizeUnseen([]UnseenCaseResult{res}, 0)
	if res.CaseOK || s.CauseAbstained != 0 || len(s.Defects) != 1 || s.Defects[0].Kind != "unsupported_cause" {
		t.Fatalf("cause over-claim not reported: ok=%v defects=%v", res.CaseOK, s.Defects)
	}
}
