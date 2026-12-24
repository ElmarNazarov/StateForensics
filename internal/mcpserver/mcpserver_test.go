package mcpserver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/mcpserver"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func connect(t *testing.T) (*mcp.ClientSession, *client.Client) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir})
	tok, _, err := auth.IssueToken(ctx, st, "agent", []string{"read", "reconcile", "lab", "export"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c := client.InProcess(api.New(svc).Handler(), tok)
	srvT, cliT := mcp.NewInMemoryTransports()
	go func() { _ = mcpserver.New(c).Run(ctx, srvT) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, cliT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, c
}

func TestToolSurfaceIsExactAndHasNoDangerousTools(t *testing.T) {
	cs, _ := connect(t)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tl := range res.Tools {
		got = append(got, tl.Name)
		for _, bad := range []string{"approve", "execute", "sql", "shell", "command", "delete", "token"} {
			if strings.Contains(tl.Name, bad) {
				t.Errorf("forbidden tool %q", tl.Name)
			}
		}
		if tl.InputSchema == nil {
			t.Errorf("%s has no input schema", tl.Name)
		}
	}
	want := mcpserver.ToolNames()
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("tools = %v, want %v", got, want)
	}
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (bool, map[string]any, string) {
	t.Helper()
	r, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	text := r.Content[0].(*mcp.TextContent).Text
	var out map[string]any
	_ = json.Unmarshal([]byte(text), &out)
	return r.IsError, out, text
}

func TestToolErrorsUseStableCodesAndScopesAreEnforced(t *testing.T) {
	cs, _ := connect(t)
	if isErr, out, _ := call(t, cs, "list_sources", map[string]any{"project": ""}); !isErr || out["error"] != "INVALID_INPUT" {
		t.Fatalf("missing project: %v", out)
	}
	if isErr, out, _ := call(t, cs, "list_sources", map[string]any{"project": "prj_unknown"}); !isErr || out["error"] != "NOT_FOUND" {
		t.Fatalf("unknown project: %v", out)
	}
	if isErr, out, _ := call(t, cs, "rehearse_recovery_plan", map[string]any{"project": "prj_unknown", "plan_id": "plan_x"}); !isErr || out["error"] != "NOT_FOUND" {
		t.Fatalf("rehearse on unknown: %v", out)
	}
	if isErr, out, _ := call(t, cs, "cancel_job", map[string]any{"job_id": "job_nope"}); !isErr || out["error"] != "NOT_FOUND" {
		t.Fatalf("cancel unknown job: %v", out)
	}
}

// The read-only evidence tools carry the lab experiments of a finding and the plan manifest.
func TestEvidenceToolsIncludeExperimentsAndManifest(t *testing.T) {
	ctx := context.Background()
	stub := http.NewServeMux()
	reply := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("%s %s: evidence tools must only read", r.Method, r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	stub.Handle("/v1/projects/p/findings/f1/timeline", reply(map[string]any{"events": []any{}}))
	stub.Handle("/v1/projects/p/findings/f1/hypotheses", reply(map[string]any{"items": []any{map[string]any{"kind": "downstream_processing_failure", "evidence_class": "EXPERIMENT_SUPPORTED"}}}))
	stub.Handle("/v1/projects/p/findings/f1/experiments", reply(map[string]any{"items": []any{map[string]any{"id": "exp_1", "reproduced": true, "profile": "compose-demo@1"}}}))
	stub.Handle("/v1/projects/p/recovery-plans/plan_1", reply(map[string]any{"id": "plan_1", "verdict": "LAB_VERIFIED"}))
	stub.Handle("/v1/projects/p/recovery-plans/plan_1/trials", reply(map[string]any{"items": []any{}}))
	stub.Handle("/v1/projects/p/recovery-plans/plan_1/manifest", reply(map[string]any{"schema": "validated-plan/v1", "plan_id": "plan_1"}))
	srvT, cliT := mcp.NewInMemoryTransports()
	go func() { _ = mcpserver.New(client.InProcess(stub, "t")).Run(ctx, srvT) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, cliT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	// Successful results are prefixed by the untrusted-data note; the JSON follows it.
	body := func(text string) map[string]any {
		var out map[string]any
		if i := strings.Index(text, "{"); i >= 0 {
			_ = json.Unmarshal([]byte(text[i:]), &out)
		}
		return out
	}
	isErr, _, text := call(t, cs, "get_evidence_timeline", map[string]any{"project": "p", "finding_id": "f1"})
	out := body(text)
	if isErr {
		t.Fatalf("timeline: %s", text)
	}
	exps, _ := out["experiments"].(map[string]any)
	items, _ := exps["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["reproduced"] != true {
		t.Fatalf("experiments missing from timeline: %s", text)
	}
	isErr, _, text = call(t, cs, "get_recovery_evidence", map[string]any{"project": "p", "plan_id": "plan_1"})
	out = body(text)
	if isErr {
		t.Fatalf("recovery evidence: %s", text)
	}
	if m, _ := out["manifest"].(map[string]any); m["plan_id"] != "plan_1" {
		t.Fatalf("manifest missing from recovery evidence: %s", text)
	}
}
