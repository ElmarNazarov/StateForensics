package main

import "testing"

// The fresh-replay rate counts only exported bundles; refused exports are reported by code
// and never counted as successful replays, and the target needs at least one replay.
func TestSummarizeReplayCountsOnlyCertifiedExports(t *testing.T) {
	rs := []replayResult{
		{Category: "CONFIRMED_MISMATCH", Exported: true, Certified: true},
		{Category: "SOURCE_GAP", Exported: true, Certified: false},
		{Category: "SOURCE_GAP", ExportError: "POLICY_DENIED clear identifier"},
	}
	s := summarizeReplay(rs)
	if s.Findings != 3 || s.Exported != 2 || s.Certified != 1 || s.SuccessRate != 0.5 || s.MeetsTarget || s.Refused["POLICY_DENIED"] != 1 || len(s.Failures) != 1 {
		t.Fatalf("summary: %+v", s)
	}
	if s := summarizeReplay(nil); s.MeetsTarget {
		t.Fatal("an empty corpus must not meet the target")
	}
}
