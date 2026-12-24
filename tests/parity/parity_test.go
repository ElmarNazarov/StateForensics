// Package parity drives one scenario through every StateForensics surface against one
// running API (SF-T-32, SF-FR-34/35). This file covers the Go-side surfaces: raw REST, the Go
// client, the CLI binary and the MCP server over stdio and Streamable HTTP with the Go MCP
// SDK client. tests/parity/node and tests/parity/python cover the TypeScript and Python SDKs
// and the official TypeScript and Python MCP clients; compare.py checks that all surfaces
// agree. Run it with `just parity-test` (tests/parity/run.sh); without SF_PARITY_DIR the
// test is skipped.
package parity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/service"
)

type seedDoc struct {
	API      string            `json:"api"`
	MCPHTTP  string            `json:"mcp_http"`
	Project  string            `json:"project"`
	Cutoff   string            `json:"cutoff"`
	Rulesets map[string]string `json:"rulesets"`
	Tokens   map[string]string `json:"tokens"`
	Bin      map[string]string `json:"bin"`
}

type scenarioCase struct {
	ID     string         `json:"id"`
	Token  string         `json:"token"`
	Op     string         `json:"op"`
	Args   map[string]any `json:"args"`
	Follow bool           `json:"follow"`
	Expect string         `json:"expect"`
	// Surfaces limits a case: "non-mcp" for writes that have no MCP tool by design (they are
	// required on every other surface and must not be reported by MCP surfaces).
	Surfaces string `json:"surfaces"`
}

// appliesTo reports whether a case runs on a surface.
func appliesTo(c scenarioCase, surface string) bool {
	return c.Surfaces != "non-mcp" || !strings.HasPrefix(surface, "mcp-")
}

type scenarioDoc struct {
	MCPPageSize int            `json:"mcp_page_size"`
	Cases       []scenarioCase `json:"cases"`
}

type result struct {
	Case    string `json:"case"`
	Surface string `json:"surface"`
	Outcome string `json:"outcome"`
	Value   any    `json:"value,omitempty"`
}

// surface is one way of reaching the API. Each method returns the stable error code ("" on
// success); list methods return the ids of one page and its next cursor.
type surface interface {
	name() string
	listSources(ctx context.Context, tok string, limit int, cursor string) ([]string, string, string)
	listProjects(ctx context.Context, tok string, limit int, cursor string) ([]string, string, string)
	startReconciliation(ctx context.Context, tok, ruleset, key string) (string, string, string)
	getFinding(ctx context.Context, tok, id string) (string, string)
	reconciliationStatus(ctx context.Context, tok, id string) (string, string)
	cancelJob(ctx context.Context, tok, id string) (string, string)
	// §9 surface routes. listRuleComponents returns one page of rule-set version ids (MCP: the
	// whole capped list of the rules resource, no cursor); the writes are non-MCP only.
	listRuleComponents(ctx context.Context, tok, component string, limit int, cursor string) ([]string, string, string)
	entityViews(ctx context.Context, tok, entity string) (string, string)
	resumeReconciliation(ctx context.Context, tok, id, key string) (string, string)
	reviewReconciliation(ctx context.Context, tok, id, decision, comment string) (string, string)
	cancelPlan(ctx context.Context, tok, id, reason string) (string, string)
}

type env struct {
	dir  string
	seed seedDoc
	sc   scenarioDoc
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func num(m map[string]any, k string) int    { f, _ := m[k].(float64); return int(f) }

// run executes one case on one surface and normalises the outcome.
func run(ctx context.Context, e env, s surface, c scenarioCase) result {
	tok := e.seed.Tokens[c.Token]
	r := result{Case: c.ID, Surface: s.name()}
	set := func(code string, v any) result {
		if code != "" {
			r.Outcome = code
		} else {
			r.Outcome, r.Value = "ok", v
		}
		return r
	}
	switch c.Op {
	case "list_sources", "list_projects":
		list := s.listSources
		if c.Op == "list_projects" {
			list = s.listProjects
		}
		limit, cursor := num(c.Args, "limit"), str(c.Args, "cursor")
		if !c.Follow {
			ids, next, code := list(ctx, tok, limit, cursor)
			return set(code, map[string]any{"ids": ids, "has_next": next != ""})
		}
		pages := [][]string{}
		for range 20 {
			ids, next, code := list(ctx, tok, limit, cursor)
			if code != "" {
				return set(code, nil)
			}
			pages = append(pages, ids)
			if next == "" {
				return set("", map[string]any{"pages": pages})
			}
			cursor = next
		}
		return set("PAGINATION_DID_NOT_END", nil)
	case "start_reconciliation":
		id, kind, code := s.startReconciliation(ctx, tok, e.seed.Rulesets[str(c.Args, "ruleset")], str(c.Args, "idempotency_key"))
		return set(code, map[string]any{"job_id": id, "kind": kind})
	case "get_finding":
		id, code := s.getFinding(ctx, tok, str(c.Args, "id"))
		return set(code, map[string]any{"id": id})
	case "reconciliation_status":
		id, code := s.reconciliationStatus(ctx, tok, str(c.Args, "id"))
		return set(code, map[string]any{"id": id})
	case "cancel_job":
		id, code := s.cancelJob(ctx, tok, str(c.Args, "id"))
		return set(code, map[string]any{"id": id})
	case "list_rule_components":
		// Every surface reports the full id list; REST/SDK/CLI follow the cursors with the
		// case's page size (each page must respect it), MCP reads the rules resource once.
		limit, cursor := num(c.Args, "limit"), str(c.Args, "cursor")
		all := []string{}
		for range 20 {
			ids, next, code := s.listRuleComponents(ctx, tok, str(c.Args, "component"), limit, cursor)
			if code != "" {
				return set(code, nil)
			}
			if limit > 0 && len(ids) > limit && !strings.HasPrefix(s.name(), "mcp-") {
				return set("PAGE_LIMIT_EXCEEDED", nil)
			}
			all = append(all, ids...)
			if next == "" {
				return set("", map[string]any{"ids": all})
			}
			cursor = next
		}
		return set("PAGINATION_DID_NOT_END", nil)
	case "entity_views":
		id, code := s.entityViews(ctx, tok, str(c.Args, "entity"))
		return set(code, map[string]any{"logical_id": id})
	case "resume_reconciliation":
		id, code := s.resumeReconciliation(ctx, tok, str(c.Args, "id"), str(c.Args, "idempotency_key"))
		return set(code, map[string]any{"job_id": id})
	case "review_reconciliation":
		id, code := s.reviewReconciliation(ctx, tok, str(c.Args, "id"), str(c.Args, "decision"), str(c.Args, "comment"))
		return set(code, map[string]any{"id": id})
	case "cancel_plan":
		id, code := s.cancelPlan(ctx, tok, str(c.Args, "id"), str(c.Args, "reason"))
		return set(code, map[string]any{"id": id})
	}
	return set("UNKNOWN_OP", nil)
}

// ---------------------------------------------------------------- REST (raw HTTP)

type restSurface struct{ e env }

func (restSurface) name() string { return "rest" }

func (s restSurface) do(ctx context.Context, tok, method, path string, body any, hdr map[string]string) (map[string]any, string) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, s.e.seed.API+path, rd)
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "TRANSPORT_ERROR"
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode >= 300 {
		if c := str(out, "code"); c != "" {
			return nil, c
		}
		return nil, fmt.Sprintf("HTTP_%d", resp.StatusCode)
	}
	return out, ""
}

func pageIDs(out map[string]any) ([]string, string) {
	ids := []string{}
	items, _ := out["items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		ids = append(ids, str(m, "id"))
	}
	return ids, str(out, "next")
}

func (s restSurface) list(ctx context.Context, tok, path string, limit int, cursor string) ([]string, string, string) {
	out, code := s.do(ctx, tok, "GET", client.WithPage(path, limit, cursor), nil, nil)
	if code != "" {
		return nil, "", code
	}
	ids, next := pageIDs(out)
	return ids, next, ""
}
func (s restSurface) listSources(ctx context.Context, tok string, limit int, cursor string) ([]string, string, string) {
	return s.list(ctx, tok, client.P(s.e.seed.Project, "sources"), limit, cursor)
}
func (s restSurface) listProjects(ctx context.Context, tok string, limit int, cursor string) ([]string, string, string) {
	return s.list(ctx, tok, "/v1/projects", limit, cursor)
}
func (s restSurface) startReconciliation(ctx context.Context, tok, ruleset, key string) (string, string, string) {
	out, code := s.do(ctx, tok, "POST", client.P(s.e.seed.Project, "reconciliations"), map[string]any{"ruleset_id": ruleset, "cutoff": s.e.seed.Cutoff},
		map[string]string{"Idempotency-Key": key})
	return str(out, "id"), str(out, "kind"), code
}
func (s restSurface) getFinding(ctx context.Context, tok, id string) (string, string) {
	out, code := s.do(ctx, tok, "GET", client.P(s.e.seed.Project, "findings", url.PathEscape(id)), nil, nil)
	return str(out, "id"), code
}
func (s restSurface) reconciliationStatus(ctx context.Context, tok, id string) (string, string) {
	out, code := s.do(ctx, tok, "GET", client.P(s.e.seed.Project, "reconciliations", url.PathEscape(id)), nil, nil)
	return str(out, "id"), code
}
func (s restSurface) cancelJob(ctx context.Context, tok, id string) (string, string) {
	out, code := s.do(ctx, tok, "POST", "/v1/jobs/"+url.PathEscape(id)+"/cancel", nil, nil)
	return str(out, "id"), code
}
func (s restSurface) listRuleComponents(ctx context.Context, tok, component string, limit int, cursor string) ([]string, string, string) {
	return s.list(ctx, tok, client.P(s.e.seed.Project, url.PathEscape(component)), limit, cursor)
}
func (s restSurface) entityViews(ctx context.Context, tok, entity string) (string, string) {
	out, code := s.do(ctx, tok, "GET", client.P(s.e.seed.Project, "entities", url.PathEscape(entity), "views"), nil, nil)
	return str(out, "logical_id"), code
}
func (s restSurface) resumeReconciliation(ctx context.Context, tok, id, key string) (string, string) {
	out, code := s.do(ctx, tok, "POST", client.P(s.e.seed.Project, "reconciliations", url.PathEscape(id), "resume"), nil, map[string]string{"Idempotency-Key": key})
	return str(out, "id"), code
}
func (s restSurface) reviewReconciliation(ctx context.Context, tok, id, decision, comment string) (string, string) {
	out, code := s.do(ctx, tok, "POST", client.P(s.e.seed.Project, "reconciliations", url.PathEscape(id), "review"), map[string]any{"decision": decision, "comment": comment}, nil)
	return str(out, "id"), code
}
func (s restSurface) cancelPlan(ctx context.Context, tok, id, reason string) (string, string) {
	out, code := s.do(ctx, tok, "POST", client.P(s.e.seed.Project, "recovery-plans", url.PathEscape(id), "cancel"), map[string]any{"reason": reason}, nil)
	return str(out, "id"), code
}

// ---------------------------------------------------------------- Go client

type goSurface struct{ e env }

func (goSurface) name() string { return "go-sdk" }
func codeOf(err error) string {
	if err == nil {
		return ""
	}
	return service.AsError(err).Code
}
func (s goSurface) c(tok string) *client.Client { return client.New(s.e.seed.API, tok) }
func (s goSurface) list(ctx context.Context, tok, path string, limit int, cursor string) ([]string, string, string) {
	p, err := client.GetPage[struct {
		ID string `json:"id"`
	}](ctx, s.c(tok), path, limit, cursor)
	if err != nil {
		return nil, "", codeOf(err)
	}
	ids := []string{}
	for _, x := range p.Items {
		ids = append(ids, x.ID)
	}
	return ids, p.Next, ""
}
func (s goSurface) listSources(ctx context.Context, tok string, limit int, cursor string) ([]string, string, string) {
	return s.list(ctx, tok, client.P(s.e.seed.Project, "sources"), limit, cursor)
}
func (s goSurface) listProjects(ctx context.Context, tok string, limit int, cursor string) ([]string, string, string) {
	return s.list(ctx, tok, "/v1/projects", limit, cursor)
}
func (s goSurface) startReconciliation(ctx context.Context, tok, ruleset, key string) (string, string, string) {
	var j client.Job
	err := s.c(tok).PostIdem(ctx, client.P(s.e.seed.Project, "reconciliations"), map[string]any{"ruleset_id": ruleset, "cutoff": s.e.seed.Cutoff}, &j, key)
	return j.ID, j.Kind, codeOf(err)
}
func (s goSurface) get(ctx context.Context, tok, path string) (string, string) {
	var v struct {
		ID string `json:"id"`
	}
	err := s.c(tok).Get(ctx, path, &v)
	return v.ID, codeOf(err)
}
func (s goSurface) getFinding(ctx context.Context, tok, id string) (string, string) {
	return s.get(ctx, tok, client.P(s.e.seed.Project, "findings", url.PathEscape(id)))
}
func (s goSurface) reconciliationStatus(ctx context.Context, tok, id string) (string, string) {
	return s.get(ctx, tok, client.P(s.e.seed.Project, "reconciliations", url.PathEscape(id)))
}
func (s goSurface) cancelJob(ctx context.Context, tok, id string) (string, string) {
	var j client.Job
	err := s.c(tok).Post(ctx, "/v1/jobs/"+url.PathEscape(id)+"/cancel", nil, &j)
	return j.ID, codeOf(err)
}
func (s goSurface) listRuleComponents(ctx context.Context, tok, component string, limit int, cursor string) ([]string, string, string) {
	return s.list(ctx, tok, client.RuleComponentPath(s.e.seed.Project, component, ""), limit, cursor)
}
func (s goSurface) entityViews(ctx context.Context, tok, entity string) (string, string) {
	v, err := s.c(tok).EntityViews(ctx, s.e.seed.Project, entity, "")
	return str(v, "logical_id"), codeOf(err)
}
func (s goSurface) resumeReconciliation(ctx context.Context, tok, id, key string) (string, string) {
	j, err := s.c(tok).ResumeReconciliation(ctx, s.e.seed.Project, id, key)
	return j.ID, codeOf(err)
}
func (s goSurface) reviewReconciliation(ctx context.Context, tok, id, decision, comment string) (string, string) {
	v, err := s.c(tok).ReviewReconciliation(ctx, s.e.seed.Project, id, decision, comment)
	return str(v, "id"), codeOf(err)
}
func (s goSurface) cancelPlan(ctx context.Context, tok, id, reason string) (string, string) {
	v, err := s.c(tok).CancelPlan(ctx, s.e.seed.Project, id, reason)
	return str(v, "id"), codeOf(err)
}

// ---------------------------------------------------------------- CLI binary

type cliSurface struct{ e env }

func (cliSurface) name() string { return "cli" }

var cliErr = regexp.MustCompile(`(?m)^error: ([A-Z_]+):`)

func (s cliSurface) run(ctx context.Context, tok string, args ...string) (map[string]any, string) {
	full := append([]string{"--server", s.e.seed.API, "--token", tok, "-p", s.e.seed.Project, "-o", "json", "--data-dir", s.e.dir + "/cli-data"}, args...)
	cmd := exec.CommandContext(ctx, s.e.seed.Bin["cli"], full...)
	cmd.Env = []string{"HOME=" + s.e.dir, "PATH=/usr/bin:/bin"}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if m := cliErr.FindStringSubmatch(stderr.String()); m != nil {
			return nil, m[1]
		}
		return nil, "CLI_FAILED: " + strings.TrimSpace(stderr.String())
	}
	var out map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return nil, "CLI_BAD_JSON"
	}
	return out, ""
}
func pagingArgs(limit int, cursor string) []string {
	var a []string
	if limit > 0 {
		a = append(a, "--limit", fmt.Sprint(limit))
	}
	if cursor != "" {
		a = append(a, "--cursor", cursor)
	}
	return a
}
func (s cliSurface) list(ctx context.Context, tok string, args []string) ([]string, string, string) {
	out, code := s.run(ctx, tok, args...)
	if code != "" {
		return nil, "", code
	}
	ids, next := pageIDs(out)
	return ids, next, ""
}
func (s cliSurface) listSources(ctx context.Context, tok string, limit int, cursor string) ([]string, string, string) {
	return s.list(ctx, tok, append([]string{"source", "list"}, pagingArgs(limit, cursor)...))
}
func (s cliSurface) listProjects(ctx context.Context, tok string, limit int, cursor string) ([]string, string, string) {
	return s.list(ctx, tok, append([]string{"project", "list"}, pagingArgs(limit, cursor)...))
}
func (s cliSurface) startReconciliation(ctx context.Context, tok, ruleset, key string) (string, string, string) {
	out, code := s.run(ctx, tok, "reconcile", "run", "--ruleset", ruleset, "--cutoff", s.e.seed.Cutoff, "--idempotency-key", key, "--no-wait")
	return str(out, "id"), str(out, "kind"), code
}
func (s cliSurface) getFinding(ctx context.Context, tok, id string) (string, string) {
	out, code := s.run(ctx, tok, "finding", id)
	return str(out, "id"), code
}
func (s cliSurface) reconciliationStatus(ctx context.Context, tok, id string) (string, string) {
	out, code := s.run(ctx, tok, "status", id)
	return str(out, "id"), code
}
func (s cliSurface) cancelJob(ctx context.Context, tok, id string) (string, string) {
	out, code := s.run(ctx, tok, "cancel", id)
	return str(out, "id"), code
}
func (s cliSurface) listRuleComponents(ctx context.Context, tok, component string, limit int, cursor string) ([]string, string, string) {
	return s.list(ctx, tok, append([]string{"rules", component, "list"}, pagingArgs(limit, cursor)...))
}
func (s cliSurface) entityViews(ctx context.Context, tok, entity string) (string, string) {
	out, code := s.run(ctx, tok, "entity", "views", entity)
	return str(out, "logical_id"), code
}
func (s cliSurface) resumeReconciliation(ctx context.Context, tok, id, key string) (string, string) {
	out, code := s.run(ctx, tok, "reconcile", "resume", id, "--idempotency-key", key, "--no-wait")
	return str(out, "id"), code
}
func (s cliSurface) reviewReconciliation(ctx context.Context, tok, id, decision, comment string) (string, string) {
	args := []string{"reconcile", "review", id, decision}
	if comment != "" {
		args = append(args, "--comment", comment)
	}
	out, code := s.run(ctx, tok, args...)
	return str(out, "id"), code
}
func (s cliSurface) cancelPlan(ctx context.Context, tok, id, reason string) (string, string) {
	args := []string{"cancel-plan", id}
	if reason != "" {
		args = append(args, "--reason", reason)
	}
	out, code := s.run(ctx, tok, args...)
	return str(out, "id"), code
}

// ---------------------------------------------------------------- MCP (Go SDK client)

type mcpSurface struct {
	e        env
	label    string
	sessions map[string]*mcp.ClientSession
	connErr  map[string]string
	connect  func(ctx context.Context, tok string) (*mcp.ClientSession, error)
}

func (s *mcpSurface) name() string { return s.label }

type bearer struct{ tok string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.tok)
	return http.DefaultTransport.RoundTrip(r)
}

var mcpCode = regexp.MustCompile(`^([A-Z][A-Z_]+):`)

// transportCode maps a connection failure to the stable code: the HTTP transport answers a
// missing, unknown or revoked token with 401 before any MCP message is processed.
func transportCode(err error) string {
	if s := err.Error(); strings.Contains(s, "401") || strings.Contains(strings.ToLower(s), "unauthorized") {
		return "UNAUTHENTICATED"
	}
	return "CONNECT_ERROR: " + err.Error()
}

func (s *mcpSurface) session(ctx context.Context, tok string) (*mcp.ClientSession, string) {
	if cs, ok := s.sessions[tok]; ok {
		return cs, ""
	}
	if c, ok := s.connErr[tok]; ok {
		return nil, c
	}
	cs, err := s.connect(ctx, tok)
	if err != nil {
		s.connErr[tok] = transportCode(err)
		return nil, s.connErr[tok]
	}
	s.sessions[tok] = cs
	return cs, ""
}

// rpcCode maps a JSON-RPC error: the server puts the stable code first in the message.
func rpcCode(err error) string {
	var re *jsonrpc.Error
	msg := err.Error()
	if errors.As(err, &re) {
		msg = re.Message
	}
	if m := mcpCode.FindStringSubmatch(msg); m != nil {
		return m[1]
	}
	// resources/read of an unknown resource: "Resource not found" with code -32602 (current
	// MCP specification) or -32002 (earlier revisions).
	if re != nil && (re.Code == jsonrpc.CodeInvalidParams || re.Code == -32002) && strings.Contains(strings.ToLower(msg), "not found") {
		return service.CodeNotFound
	}
	return transportCode(err)
}

func (s *mcpSurface) tool(ctx context.Context, tok, name string, args map[string]any) (map[string]any, string) {
	cs, code := s.session(ctx, tok)
	if code != "" {
		return nil, code
	}
	r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return nil, rpcCode(err)
	}
	text := r.Content[0].(*mcp.TextContent).Text
	if r.IsError {
		var e map[string]any
		_ = json.Unmarshal([]byte(text), &e)
		return nil, str(e, "error")
	}
	_, body, _ := strings.Cut(text, "\n")
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		return nil, "MCP_BAD_RESULT"
	}
	return out, ""
}
func (s *mcpSurface) listSources(ctx context.Context, tok string, limit int, cursor string) ([]string, string, string) {
	args := map[string]any{"project": s.e.seed.Project}
	if limit > 0 {
		args["limit"] = limit
	}
	if cursor != "" {
		args["cursor"] = cursor
	}
	out, code := s.tool(ctx, tok, "list_sources", args)
	if code != "" {
		return nil, "", code
	}
	ids, next := pageIDs(out)
	return ids, next, ""
}

// listProjects is resources/list: one summary resource per visible project, paged by the
// server (SF_MCP_PAGE_SIZE) with the API's cursors.
func (s *mcpSurface) listProjects(ctx context.Context, tok string, _ int, cursor string) ([]string, string, string) {
	cs, code := s.session(ctx, tok)
	if code != "" {
		return nil, "", code
	}
	r, err := cs.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cursor})
	if err != nil {
		return nil, "", rpcCode(err)
	}
	ids := []string{}
	for _, x := range r.Resources {
		ids = append(ids, strings.TrimSuffix(strings.TrimPrefix(x.URI, "stateforensics://projects/"), "/summary"))
	}
	return ids, r.NextCursor, ""
}
func (s *mcpSurface) startReconciliation(ctx context.Context, tok, ruleset, key string) (string, string, string) {
	out, code := s.tool(ctx, tok, "start_reconciliation", map[string]any{"project": s.e.seed.Project, "ruleset_id": ruleset, "cutoff": s.e.seed.Cutoff, "idempotency_key": key})
	return str(out, "id"), str(out, "kind"), code
}
func (s *mcpSurface) getFinding(ctx context.Context, tok, id string) (string, string) {
	out, code := s.tool(ctx, tok, "get_finding", map[string]any{"project": s.e.seed.Project, "finding_id": id})
	return str(out, "id"), code
}
func (s *mcpSurface) reconciliationStatus(ctx context.Context, tok, id string) (string, string) {
	out, code := s.tool(ctx, tok, "get_reconciliation_status", map[string]any{"project": s.e.seed.Project, "reconciliation_id": id})
	rec, _ := out["reconciliation"].(map[string]any)
	return str(rec, "id"), code
}
func (s *mcpSurface) cancelJob(ctx context.Context, tok, id string) (string, string) {
	out, code := s.tool(ctx, tok, "cancel_job", map[string]any{"job_id": id})
	return str(out, "id"), code
}

// resource reads one resource and returns its data object (the untrusted-note envelope).
func (s *mcpSurface) resource(ctx context.Context, tok, uri string) (map[string]any, string) {
	cs, code := s.session(ctx, tok)
	if code != "" {
		return nil, code
	}
	r, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		return nil, rpcCode(err)
	}
	var doc struct {
		Data map[string]any `json:"data"`
	}
	if len(r.Contents) == 0 || json.Unmarshal([]byte(r.Contents[0].Text), &doc) != nil {
		return nil, "MCP_BAD_RESULT"
	}
	return doc.Data, ""
}

// listRuleComponents reads the rules resource: the whole (capped) version list, no cursor.
func (s *mcpSurface) listRuleComponents(ctx context.Context, tok, component string, _ int, _ string) ([]string, string, string) {
	data, code := s.resource(ctx, tok, "stateforensics://projects/"+s.e.seed.Project+"/rules/"+component)
	if code != "" {
		return nil, "", code
	}
	versions, _ := data["versions"].(map[string]any)
	ids, _ := pageIDs(versions)
	return ids, "", ""
}

// entityViews reads the views resource; {entity} is fully percent-encoded (':' as %3A).
func (s *mcpSurface) entityViews(ctx context.Context, tok, entity string) (string, string) {
	enc := strings.ReplaceAll(url.PathEscape(entity), ":", "%3A")
	data, code := s.resource(ctx, tok, "stateforensics://projects/"+s.e.seed.Project+"/entities/"+enc+"/views")
	v, _ := data["entity_views"].(map[string]any)
	return str(v, "logical_id"), code
}

// The §9 writes have no MCP tool by design; the scenario marks those cases non-mcp.
func (s *mcpSurface) resumeReconciliation(context.Context, string, string, string) (string, string) {
	return "", "NO_MCP_TOOL"
}
func (s *mcpSurface) reviewReconciliation(context.Context, string, string, string, string) (string, string) {
	return "", "NO_MCP_TOOL"
}
func (s *mcpSurface) cancelPlan(context.Context, string, string, string) (string, string) {
	return "", "NO_MCP_TOOL"
}

// host records what an MCP host sees on connect (compared across MCP client SDKs).
func (s *mcpSurface) host(ctx context.Context, tok string) []result {
	cs, code := s.session(ctx, tok)
	if code != "" {
		return []result{{Case: "host:connect", Surface: s.label, Outcome: code}}
	}
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		return []result{{Case: "host:tools", Surface: s.label, Outcome: rpcCode(err)}}
	}
	names := []string{}
	for _, t := range tools.Tools {
		names = append(names, t.Name)
	}
	sort.Strings(names)
	tpl, err := cs.ListResourceTemplates(ctx, nil)
	if err != nil {
		return []result{{Case: "host:templates", Surface: s.label, Outcome: rpcCode(err)}}
	}
	uris := []string{}
	for _, t := range tpl.ResourceTemplates {
		uris = append(uris, t.URITemplate)
	}
	sort.Strings(uris)
	return []result{
		{Case: "host:server", Surface: s.label, Outcome: "ok", Value: map[string]any{"name": cs.InitializeResult().ServerInfo.Name}},
		{Case: "host:tools", Surface: s.label, Outcome: "ok", Value: names},
		{Case: "host:templates", Surface: s.label, Outcome: "ok", Value: uris},
	}
}

func (s *mcpSurface) close() {
	for _, cs := range s.sessions {
		_ = cs.Close()
	}
}

func newMCP(e env, label string, connect func(ctx context.Context, tok string) (*mcp.ClientSession, error)) *mcpSurface {
	return &mcpSurface{e: e, label: label, sessions: map[string]*mcp.ClientSession{}, connErr: map[string]string{}, connect: connect}
}

// TestSurfaceParity runs every scenario case on the Go-side surfaces and writes the
// normalised outcomes to $SF_PARITY_DIR/results-go.json for compare.py. It also fails on
// its own when a surface disagrees with the scenario's expected outcome.
func TestSurfaceParity(t *testing.T) {
	dir := os.Getenv("SF_PARITY_DIR")
	if dir == "" {
		t.Skip("cross-surface parity runs via `just parity-test` (needs a running API)")
	}
	var e env
	e.dir = t.TempDir()
	for name, dst := range map[string]any{filepath.Join(dir, "seed.json"): &e.seed, "scenario.json": &e.sc} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, dst); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range e.seed.Bin {
		e.seed.Bin[k], _ = filepath.Abs(filepath.Join("../..", v))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	stdio := newMCP(e, "mcp-stdio/go-client", func(ctx context.Context, tok string) (*mcp.ClientSession, error) {
		cmd := exec.Command(e.seed.Bin["mcp"])
		cmd.Env = []string{"SF_SERVER=" + e.seed.API, "SF_TOKEN=" + tok, fmt.Sprintf("SF_MCP_PAGE_SIZE=%d", e.sc.MCPPageSize), "HOME=" + e.dir}
		return mcp.NewClient(&mcp.Implementation{Name: "parity-go", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	})
	httpS := newMCP(e, "mcp-http/go-client", func(ctx context.Context, tok string) (*mcp.ClientSession, error) {
		tr := &mcp.StreamableClientTransport{Endpoint: e.seed.MCPHTTP, HTTPClient: &http.Client{Transport: bearer{tok}}, MaxRetries: -1}
		return mcp.NewClient(&mcp.Implementation{Name: "parity-go", Version: "1"}, nil).Connect(ctx, tr, nil)
	})
	defer stdio.close()
	defer httpS.close()
	surfaces := []surface{restSurface{e}, goSurface{e}, cliSurface{e}, stdio, httpS}
	var results []result
	for _, c := range e.sc.Cases {
		for _, s := range surfaces {
			if !appliesTo(c, s.name()) {
				continue
			}
			r := run(ctx, e, s, c)
			results = append(results, r)
			if r.Outcome != c.Expect {
				t.Errorf("%s on %s: got %s, want %s", c.ID, s.name(), r.Outcome, c.Expect)
			}
		}
	}
	for _, m := range []*mcpSurface{stdio, httpS} {
		results = append(results, m.host(ctx, e.seed.Tokens["agent"])...)
	}
	b, _ := json.MarshalIndent(results, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "results-go.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}
