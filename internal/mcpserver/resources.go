package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/service"
)

// Read-only summary resources (§9.3 "Resource summary URIs project/case IDs, sanitized
// pagination"; §17.2 "Resource IDs opaque, no arbitrary path/URL"). They are thin reads of
// the REST API with the caller's token, so project scopes are enforced server-side exactly as
// for tools.
const (
	uriPrefix              = "stateforensics://projects/"
	ProjectSummaryTemplate = uriPrefix + "{project}/summary"
	CaseSummaryTemplate    = uriPrefix + "{project}/findings/{finding}"
	// summaryCap bounds every embedded list; the summary reports the total and whether it
	// was truncated instead of exposing server pagination cursors.
	summaryCap = 20
)

// opaqueID accepts the identifiers the API issues (prefix_ulid, engine finding ids) and
// nothing that could change the REST path: no '/', '%', whitespace or leading dot.
var opaqueID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:@=+-]{0,199}$`)

func parseResourceURI(uri string) (project, finding string, err error) {
	rest, ok := strings.CutPrefix(uri, uriPrefix)
	if !ok {
		return "", "", fmt.Errorf("unsupported resource URI")
	}
	parts := strings.Split(rest, "/")
	for i, p := range parts {
		if !opaqueID.MatchString(p) {
			return "", "", &service.Error{Code: service.CodeInvalidInput, Status: 400, Message: "resource ids must be opaque ids issued by the API"}
		}
		parts[i] = p
	}
	switch {
	case len(parts) == 2 && parts[1] == "summary":
		return parts[0], "", nil
	case len(parts) == 3 && parts[1] == "findings":
		return parts[0], parts[2], nil
	}
	return "", "", fmt.Errorf("unsupported resource URI")
}

type capped struct {
	Items     []any `json:"items"`
	Total     int   `json:"total"`
	Truncated bool  `json:"truncated"`
}

func capList(v struct {
	Items []any `json:"items"`
}) capped {
	out := capped{Items: v.Items, Total: len(v.Items)}
	if out.Items == nil {
		out.Items = []any{}
	}
	if len(out.Items) > summaryCap {
		out.Items, out.Truncated = out.Items[:summaryCap], true
	}
	return out
}

func resourceResult(uri string, v any) (*mcp.ReadResourceResult, error) {
	b, err := json.MarshalIndent(map[string]any{"untrusted_note": UntrustedNote, "data": v}, "", "  ")
	if err != nil {
		return nil, err
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: "application/json", Text: string(b)}}}, nil
}

func resourceError(uri string, err error) error {
	if e := service.AsError(err); e.Code == service.CodeNotFound {
		return mcp.ResourceNotFoundError(uri)
	}
	e := service.AsError(err)
	return fmt.Errorf("%s: %s", e.Code, e.Message)
}

func addResources(s *mcp.Server, c *client.Client) {
	s.AddResourceTemplate(&mcp.ResourceTemplate{
		Name: "project_summary", URITemplate: ProjectSummaryTemplate, MIMEType: "application/json",
		Description: "Read-only project summary: project, sources and reconciliations (each list capped, with total and truncated flag). Untrusted data.",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		uri := req.Params.URI
		project, finding, err := parseResourceURI(uri)
		if err != nil || finding != "" {
			return nil, mcp.ResourceNotFoundError(uri)
		}
		var pr map[string]any
		if err := c.Get(ctx, client.P(project), &pr); err != nil {
			return nil, resourceError(uri, err)
		}
		var src, recs struct {
			Items []any `json:"items"`
		}
		if err := c.Get(ctx, client.P(project, "sources"), &src); err != nil {
			return nil, resourceError(uri, err)
		}
		if err := c.Get(ctx, client.P(project, "reconciliations"), &recs); err != nil {
			return nil, resourceError(uri, err)
		}
		return resourceResult(uri, map[string]any{"project": pr, "sources": capList(src), "reconciliations": capList(recs)})
	})
	s.AddResourceTemplate(&mcp.ResourceTemplate{
		Name: "case_summary", URITemplate: CaseSummaryTemplate, MIMEType: "application/json",
		Description: "Read-only case summary for a finding: category, rule, values, evidence references and revision. Untrusted data.",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		uri := req.Params.URI
		project, finding, err := parseResourceURI(uri)
		if err != nil || finding == "" {
			return nil, mcp.ResourceNotFoundError(uri)
		}
		var f any
		if err := c.Get(ctx, client.P(project, "findings", url.PathEscape(finding)), &f); err != nil {
			return nil, resourceError(uri, err)
		}
		return resourceResult(uri, map[string]any{"finding": f})
	})
}
