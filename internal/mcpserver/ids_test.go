package mcpserver_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/mcpserver"
)

func connectTo(t *testing.T, h http.Handler) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	c := client.InProcess(h, "sf_test")
	srvT, cliT := mcp.NewInMemoryTransports()
	go func() { _ = mcpserver.New(c).Run(ctx, srvT) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, cliT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// SF-FR-35 / §17.2: identifier arguments must be opaque ids; a model-supplied value that tries
// to reach another route ("x/approvals?", "../..", "#") is refused before any API call.
func TestToolIDsMustBeOpaqueAndNeverReachOtherRoutes(t *testing.T) {
	var hits atomic.Int32
	cs := connectTo(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"verify_current_state", map[string]any{"project": "prj_a", "plan_id": "plan_1/approvals?x="}},
		{"verify_current_state", map[string]any{"project": "prj_a", "plan_id": "../../../projects/q/findings/f9/approvals#"}},
		{"get_reconciliation_status", map[string]any{"project": "prj_a", "reconciliation_id": "r1/../../sources/s1/quarantine/rec1/raw?"}},
		{"get_recovery_evidence", map[string]any{"project": "prj_a", "plan_id": "x/approvals?"}},
		{"rehearse_recovery_plan", map[string]any{"project": "prj_a", "plan_id": "p#frag"}},
		{"export_forensic_case", map[string]any{"project": "prj_a", "plan_id": "p/../x"}},
		{"export_forensic_case", map[string]any{"project": "prj_a", "finding_id": "f?x=1"}},
		{"get_finding", map[string]any{"project": "../prj_b", "finding_id": "f1"}},
		{"start_reconciliation", map[string]any{"project": "prj_a", "ruleset_id": "rs/x"}},
		{"cancel_job", map[string]any{"job_id": "job_1/../../x"}},
		{"list_sources", map[string]any{"project": "prj a"}},
	} {
		isErr, out, text := call(t, cs, tc.tool, tc.args)
		if !isErr || out["error"] != "INVALID_INPUT" {
			t.Errorf("%s %v: accepted (%s)", tc.tool, tc.args, text)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d API calls were made with invalid ids", n)
	}
	if isErr, _, text := call(t, cs, "get_finding", map[string]any{"project": "prj_a", "finding_id": "fnd_01JABC:7"}); isErr {
		t.Fatalf("valid ids refused: %s", text)
	}
}

// §17.2: a tool result is size-capped; a longer one is cut and ends with the truncation
// marker, so the agent knows it saw part of it.
func TestToolResultsAreSizeCappedWithMarker(t *testing.T) {
	big := `{"items":[{"name":"` + strings.Repeat("x", 2*mcpserver.MaxResultBytes) + `"}]}`
	cs := connectTo(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(big))
	}))
	isErr, _, text := call(t, cs, "list_sources", map[string]any{"project": "prj_a"})
	if isErr || !strings.HasSuffix(text, mcpserver.TruncatedMarker) {
		t.Fatalf("no truncation marker (error=%v, %d bytes)", isErr, len(text))
	}
	if max := len(mcpserver.UntrustedNote) + 1 + mcpserver.MaxResultBytes + len(mcpserver.TruncatedMarker); len(text) > max {
		t.Fatalf("result of %d bytes exceeds the cap (%d)", len(text), max)
	}
	if !strings.HasPrefix(text, mcpserver.UntrustedNote) {
		t.Fatal("truncated result lost the untrusted-data note")
	}
}
