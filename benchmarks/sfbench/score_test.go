package main

import "testing"

func TestScoreCaseNeverAssumesMatchedAndCountsUnexpectedFindings(t *testing.T) {
	truth := map[string]string{"a": "MATCHED", "b": "CONFIRMED_MISMATCH", "c": "MATCHED"}
	// "a" was never evaluated (no finding at all, not even MATCHED); "z" is not in the truth set.
	fs := []engineFinding{
		{LogicalID: "b", RuleID: "r1", Category: "MATCHED"},
		{LogicalID: "b", RuleID: "r2", Category: "CONFIRMED_MISMATCH"},
		{LogicalID: "c", RuleID: "r1", Category: "MATCHED"},
		{LogicalID: "z", RuleID: "r1", Category: "CONFIRMED_MISMATCH"},
	}
	got, unexpected, exact := scoreCase(truth, fs)
	if got["a"] != notEvaluated {
		t.Fatalf("entity without any finding scored %q, want %q", got["a"], notEvaluated)
	}
	if got["b"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("several rules on one entity: got %q (a later MATCHED must not overwrite a mismatch)", got["b"])
	}
	if got["c"] != "MATCHED" {
		t.Fatalf("explicit MATCHED: got %q", got["c"])
	}
	if unexpected["z"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("finding outside the truth set not recorded: %v", unexpected)
	}
	if exact {
		t.Fatal("case with an unevaluated entity and an unexpected verdict scored exact")
	}
	if _, _, exact := scoreCase(map[string]string{"c": "MATCHED"}, fs[2:3]); !exact {
		t.Fatal("clean case not exact")
	}
	// A non-verdict finding on an unresolved record outside the truth set is recorded but
	// does not by itself make the case inexact.
	if _, u, exact := scoreCase(map[string]string{"c": "MATCHED"}, append(fs[2:3:3], engineFinding{LogicalID: "unresolved:x", Category: "AMBIGUOUS_IDENTITY"})); !exact || u["unresolved:x"] == "" {
		t.Fatalf("non-verdict extra: exact=%v unexpected=%v", exact, u)
	}
}

func TestSummarizeCountsUnexpectedVerdictsAsFalsePositives(t *testing.T) {
	rs := []caseResult{{
		ID: "c1", Category: "x", Want: map[string]string{"a": "CONFIRMED_MISMATCH", "m": "MATCHED"},
		Got:        map[string]string{"a": "CONFIRMED_MISMATCH", "m": notEvaluated},
		Unexpected: map[string]string{"z": "CONFIRMED_MISMATCH", "y": "MATCHED"},
		Baseline:   map[string]string{},
	}}
	s := summarize(rs, 0)
	if s.ConfirmedPrecision != 0.5 {
		t.Fatalf("confirmed precision = %v, want 0.5 (one TP, one unexpected FP)", s.ConfirmedPrecision)
	}
	if s.MatchedPrecision != 0 || s.MatchedRecall != 0 {
		t.Fatalf("matched precision/recall = %v/%v, want 0/0 (unexpected MATCHED, unevaluated truth)", s.MatchedPrecision, s.MatchedRecall)
	}
	if s.NotEvaluated != 1 || s.UnexpectedFindings != 2 {
		t.Fatalf("not_evaluated=%d unexpected=%d", s.NotEvaluated, s.UnexpectedFindings)
	}
}
