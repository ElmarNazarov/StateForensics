package mcpserver_test

import (
	"context"
	"encoding/json"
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
