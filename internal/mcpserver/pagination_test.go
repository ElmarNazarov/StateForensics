package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/mcpserver"
)

func inMemoryWith(t *testing.T, c *client.Client, o mcpserver.Options) *mcp.ClientSession {
	t.Helper()
	srvT, cliT := mcp.NewInMemoryTransports()
	go func() { _ = mcpserver.NewWithOptions(c, o).Run(context.Background(), srvT) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(), cliT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// TestResourcesListIsPagedWithAPICursorsAndScoped: resources/list returns one summary per
// project the token can see, in pages carried by the REST API's opaque cursors.
func TestResourcesListIsPagedWithAPICursorsAndScoped(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := client.InProcess(e.h, e.owner)
	// The agent token lacks the write scope that creating a project needs: create them with a
	// full token of the same subject; the agent token still sees them.
	fullTok, _, err := auth.IssueToken(ctx, e.st, "alice", nil, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	full := client.InProcess(e.h, fullTok)
	want := map[string]bool{e.prj: true}
	for i := range 2 {
		var p struct {
			ID string `json:"id"`
		}
		if err := full.Post(ctx, "/v1/projects", map[string]any{"name": fmt.Sprintf("p%d", i)}, &p); err != nil {
			t.Fatal(err)
		}
		want[p.ID] = true
	}
	cs := inMemoryWith(t, owner, mcpserver.Options{PageSize: 1})
	got := map[string]bool{}
	cursor := ""
	for pages := 1; ; pages++ {
		if pages > 5 {
			t.Fatal("resources/list does not terminate")
		}
		res, err := cs.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Resources) != 1 {
			t.Fatalf("page %d holds %d resources, want 1", pages, len(res.Resources))
		}
		r := res.Resources[0]
		id := strings.TrimSuffix(strings.TrimPrefix(r.URI, "stateforensics://projects/"), "/summary")
		if got[id] {
			t.Fatalf("project %s listed twice", id)
		}
		got[id] = true
		// Every listed URI reads back through the summary template.
		if _, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: r.URI}); err != nil {
			t.Fatalf("listed resource %s does not read: %v", r.URI, err)
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	if len(got) != len(want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
	if _, err := cs.ListResources(ctx, &mcp.ListResourcesParams{Cursor: "c1_forged"}); err == nil {
		t.Fatal("forged cursor accepted")
	}
	// A principal without memberships lists nothing.
	other, _, err := auth.IssueToken(ctx, e.st, "mallory", []string{"read"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	res, err := inMemory(t, client.InProcess(e.h, other)).ListResources(ctx, nil)
	if err != nil || len(res.Resources) != 0 {
		t.Fatalf("non-member resources: %v %v", err, res)
	}
}

// TestListSourcesToolPagesWithTheAPICursor: list_sources takes limit/cursor and returns the
// API page (items + next) unchanged, so agents page exactly like REST and SDK callers.
func TestListSourcesToolPagesWithTheAPICursor(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := client.InProcess(e.h, e.owner)
	// The env token is scope-limited (no write); the same user registers sources unscoped.
	full, _, err := auth.IssueToken(ctx, e.st, "alice", nil, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	writer := client.InProcess(e.h, full)
	for i := range 3 {
		spec := domain.SourceSpec{SourceID: fmt.Sprintf("s%d", i), Adapter: "csv-v1", Location: "s.csv", SchemaVersion: "v1", Scope: domain.SourceScope{EntityType: "order"},
			Keys: map[string][]string{"order": {"order_id"}}, Fields: map[string]domain.FieldDef{"order_id": {Type: "id"}}}
		if err := writer.Post(ctx, client.P(e.prj, "sources"), spec, nil); err != nil {
			t.Fatal(err)
		}
	}
	cs := inMemory(t, owner)
	page := func(args map[string]any) (bool, []string, string) {
		isErr, out, text := call(t, cs, "list_sources", args)
		if isErr {
			return true, nil, fmt.Sprint(out["error"])
		}
		var pg struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			Next string `json:"next"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(text, mcpserver.UntrustedNote+"\n")), &pg); err != nil {
			t.Fatalf("result is not a page: %v\n%s", err, text)
		}
		var ids []string
		for _, x := range pg.Items {
			ids = append(ids, x.ID)
		}
		return false, ids, pg.Next
	}
	all, _ := client.ListAll[domain.Source](ctx, owner, client.P(e.prj, "sources"))
	var got []string
	cursor := ""
	for {
		isErr, ids, next := page(map[string]any{"project": e.prj, "limit": 2, "cursor": cursor})
		if isErr || len(ids) > 2 {
			t.Fatalf("page: %v %v", isErr, ids)
		}
		got = append(got, ids...)
		if next == "" {
			break
		}
		cursor = next
	}
	if len(got) != len(all) || len(got) != 3 {
		t.Fatalf("paged %v, want %d sources", got, len(all))
	}
	if isErr, _, code := page(map[string]any{"project": e.prj, "cursor": "not-a-cursor"}); !isErr || code != "INVALID_INPUT" {
		t.Fatalf("bad cursor: %v %s", isErr, code)
	}
}
