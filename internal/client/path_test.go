package client

import "testing"

// SF-FR-35 / §17.2: every part of a project path is one escaped segment, so a value from a
// user or a model cannot address another route.
func TestPathPartsAreEscapedSegments(t *testing.T) {
	for _, tc := range []struct {
		parts []string
		want  string
	}{
		{[]string{"recovery-plans", "plan_1", "verify-current-state"}, "/v1/projects/prj_a/recovery-plans/plan_1/verify-current-state"},
		{[]string{"recovery-plans", "plan_1/approvals?x=", "verify-current-state"}, "/v1/projects/prj_a/recovery-plans/plan_1%2Fapprovals%3Fx=/verify-current-state"},
		{[]string{"recovery-plans", "..", "export"}, "/v1/projects/prj_a/recovery-plans/%2E%2E/export"},
		{[]string{"findings", "f#frag"}, "/v1/projects/prj_a/findings/f%23frag"},
		{[]string{"findings", "fnd_01:7"}, "/v1/projects/prj_a/findings/fnd_01:7"},
	} {
		if got := P("prj_a", tc.parts...); got != tc.want {
			t.Errorf("P(%q) = %q, want %q", tc.parts, got, tc.want)
		}
	}
	if got := P("../prj_b", "sources"); got != "/v1/projects/..%2Fprj_b/sources" {
		t.Errorf("project segment: %q", got)
	}
}
