package client

import (
	"context"
	"encoding/json"
	"net/url"
)

// Helpers for the §9 surface routes (entity views, reconciliation resume/review, rule
// components, plan cancel). Every caller-supplied path segment is escaped here.

func projectPath(project string, parts ...string) string {
	s := "/v1/projects/" + url.PathEscape(project)
	for _, p := range parts {
		s += "/" + url.PathEscape(p)
	}
	return s
}

// EntityViews reads the per-source state views of one logical entity (rec: optional
// reconciliation id; empty = the latest completed run declaring the entity type).
func (c *Client) EntityViews(ctx context.Context, project, logicalID, rec string) (map[string]any, error) {
	path := projectPath(project, "entities", logicalID, "views")
	if rec != "" {
		path += "?reconciliation=" + url.QueryEscape(rec)
	}
	var out map[string]any
	return out, c.Get(ctx, path, &out)
}

// ResumeReconciliation re-submits a failed or cancelled reconciliation as a new job.
func (c *Client) ResumeReconciliation(ctx context.Context, project, rec, idemKey string) (Job, error) {
	var j Job
	return j, c.PostIdem(ctx, projectPath(project, "reconciliations", rec, "resume"), nil, &j, idemKey)
}

// ReviewReconciliation records a reviewer's accept or reject of a completed run.
func (c *Client) ReviewReconciliation(ctx context.Context, project, rec, decision, comment string) (map[string]any, error) {
	in := map[string]any{"decision": decision}
	if comment != "" {
		in["comment"] = comment
	}
	var out map[string]any
	return out, c.Post(ctx, projectPath(project, "reconciliations", rec, "review"), in, &out)
}

// RuleComponentPath is the list path of a rule component (mappings, authorities,
// invariants), optionally filtered by rule set name.
func RuleComponentPath(project, component, ruleset string) string {
	p := projectPath(project, component)
	if ruleset != "" {
		p += "?ruleset=" + url.QueryEscape(ruleset)
	}
	return p
}

// GetRuleComponent reads one component of a rule-set version.
func (c *Client) GetRuleComponent(ctx context.Context, project, component, id string) (map[string]any, error) {
	var out map[string]any
	return out, c.Get(ctx, projectPath(project, component, id), &out)
}

// ProposeRuleComponent creates a new draft rule-set version with one component replaced.
func (c *Client) ProposeRuleComponent(ctx context.Context, project, component, ruleset string, spec json.RawMessage, baseVersion int) (map[string]any, error) {
	in := map[string]any{"ruleset": ruleset, "spec": spec}
	if baseVersion > 0 {
		in["base_version"] = baseVersion
	}
	var out map[string]any
	return out, c.Post(ctx, projectPath(project, component), in, &out)
}

// ApproveRuleComponent approves the rule-set version carrying a component (four-eyes).
func (c *Client) ApproveRuleComponent(ctx context.Context, project, component, id string) (map[string]any, error) {
	var out map[string]any
	return out, c.Post(ctx, projectPath(project, component, id, "approve"), nil, &out)
}

// CancelPlan withdraws a recovery plan (terminal state CANCELLED).
func (c *Client) CancelPlan(ctx context.Context, project, plan, reason string) (map[string]any, error) {
	in := map[string]any{}
	if reason != "" {
		in["reason"] = reason
	}
	var out map[string]any
	return out, c.Post(ctx, projectPath(project, "recovery-plans", plan, "cancel"), in, &out)
}
