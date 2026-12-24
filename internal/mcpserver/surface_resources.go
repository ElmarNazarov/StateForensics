package mcpserver

import (
	"context"
	"net/url"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/service"
)

// Read-only resources over the §9 surface routes: the per-source state views of one logical
// entity and the versions of each rule component. Writes on these routes (rule proposals and
// approvals, reconciliation resume and review, plan cancellation) are human/API-only and have
// no MCP tool or resource.
const (
	EntityViewsTemplate = uriPrefix + "{project}/entities/{entity}/views"
	RulesTemplate       = uriPrefix + "{project}/rules/{component}"
)

// logicalID is the accepted form of a decoded entity id: "<entityType>:<key>" with no path
// separator, control character or URL syntax, so it can only ever be one escaped path segment.
var logicalID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}:[^/\\?#%\x00-\x1f\x7f]{1,400}$`)

// ruleComponents are the rule components exposed as resources.
var ruleComponents = map[string]bool{"mappings": true, "authorities": true, "invariants": true}

func invalidResource(msg string) error {
	return &service.Error{Code: service.CodeInvalidInput, Status: 400, Message: msg}
}

// splitSurfaceURI splits a resource URI below the prefix into its path segments, refusing
// anything that is not a plain path (query, fragment, empty segments).
func splitSurfaceURI(uri string) ([]string, bool) {
	rest, ok := strings.CutPrefix(uri, uriPrefix)
	if !ok || strings.ContainsAny(rest, "?#\\") {
		return nil, false
	}
	parts := strings.Split(rest, "/")
	for _, p := range parts {
		if p == "" {
			return nil, false
		}
	}
	return parts, true
}

// parseEntityViewsURI returns the project and the decoded logical id of a views resource.
func parseEntityViewsURI(uri string) (project, entity string, err error) {
	parts, ok := splitSurfaceURI(uri)
	if !ok || len(parts) != 4 || parts[1] != "entities" || parts[3] != "views" {
		return "", "", invalidResource("unsupported resource URI")
	}
	if !opaqueID.MatchString(parts[0]) {
		return "", "", invalidResource("resource ids must be opaque ids issued by the API")
	}
	entity, err = url.PathUnescape(parts[2])
	if err != nil || !logicalID.MatchString(entity) {
		return "", "", invalidResource("entity must be a percent-encoded logical id <entityType>:<key>")
	}
	return parts[0], entity, nil
}

// parseRulesURI returns the project and component of a rules resource.
func parseRulesURI(uri string) (project, component string, err error) {
	parts, ok := splitSurfaceURI(uri)
	if !ok || len(parts) != 3 || parts[1] != "rules" {
		return "", "", invalidResource("unsupported resource URI")
	}
	if !opaqueID.MatchString(parts[0]) {
		return "", "", invalidResource("resource ids must be opaque ids issued by the API")
	}
	if !ruleComponents[parts[2]] {
		return "", "", invalidResource("component must be mappings, authorities or invariants")
	}
	return parts[0], parts[2], nil
}

// ruleVersionSummary is the per-version summary of a rules resource; the full component spec
// stays behind the REST API (GET /{component}/{ruleset}).
type ruleVersionSummary struct {
	ID      string `json:"id"`
	RuleSet string `json:"ruleset"`
	Version int    `json:"version"`
	Status  string `json:"status"`
	Hash    string `json:"hash"`
}

func addSurfaceResources(s *mcp.Server, c *client.Client) {
	s.AddResourceTemplate(&mcp.ResourceTemplate{
		Name: "entity_views", URITemplate: EntityViewsTemplate, MIMEType: "application/json",
		Description: "Read-only state of one logical entity in every source of the latest completed reconciliation declaring its type, with evidence references. " +
			"{entity} is the percent-encoded logical id <entityType>:<key>. Untrusted data.",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		uri := req.Params.URI
		project, entity, err := parseEntityViewsURI(uri)
		if err != nil {
			return nil, resourceError(uri, err)
		}
		v, err := c.EntityViews(ctx, project, entity, "")
		if err != nil {
			return nil, resourceError(uri, err)
		}
		return resourceResult(uri, map[string]any{"entity_views": v})
	})
	s.AddResourceTemplate(&mcp.ResourceTemplate{
		Name: "rule_component_versions", URITemplate: RulesTemplate, MIMEType: "application/json",
		Description: "Read-only versions of one rule component ({component}: mappings, authorities or invariants): id, rule set, version, status and hash " +
			"(capped list with total and truncated flag). Untrusted data.",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		uri := req.Params.URI
		project, component, err := parseRulesURI(uri)
		if err != nil {
			return nil, resourceError(uri, err)
		}
		items, err := client.ListAll[ruleVersionSummary](ctx, c, client.RuleComponentPath(project, component, ""))
		if err != nil {
			return nil, resourceError(uri, err)
		}
		list := make([]any, len(items))
		for i, x := range items {
			list[i] = x
		}
		return resourceResult(uri, map[string]any{"component": component, "versions": capList(list)})
	})
}
