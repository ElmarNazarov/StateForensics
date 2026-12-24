"""Generate api/openapi.yaml from the route table below.

The route table is the reviewed contract; `internal/api/routes_test.go` fails when the
router and this document drift. Run: python scripts/spec/gen_openapi.py
"""

from __future__ import annotations

import json
import pathlib
import re

ROOT = pathlib.Path(__file__).resolve().parents[2]

# method, path, tag, summary, request schema (or None), success status, response schema,
# flags: J = creates a job and honours Idempotency-Key, A = global admin, S = SSE, Z = zip,
# W = webhook (HMAC signature, no bearer), C = session cookie (set or used; writes need X-SF-CSRF)
ROUTES = [
    ("get", "/v1/capabilities", "meta", "Adapters, lab profiles, AI providers and limits of this deployment", None, 200, "Object", ""),
    ("get", "/v1/whoami", "meta", "The authenticated principal", None, 200, "Principal", ""),
    ("post", "/v1/tokens", "auth", "Issue an API token (shown once; scopes, projects, sources and lifetime cannot exceed the caller's)", "TokenRequest", 201, "TokenIssued", ""),
    ("get", "/v1/tokens", "auth", "List your API tokens and browser sessions (global admins: ?subject=<s> or *); hashes are never returned", None, 200, "TokenPage", ""),
    ("post", "/v1/tokens/{token}/revoke", "auth", "Revoke a token or session and every token minted with it (immediate, idempotent; another subject's token is 404)", None, 200, "APIToken", ""),
    ("post", "/v1/sessions", "auth", "Exchange a personal sf_ token or OIDC ID token for a short-lived HttpOnly SameSite=Strict session cookie (global admin and service tokens are refused)", "SessionRequest", 201, "Session", "C"),
    ("get", "/v1/sessions/current", "auth", "The current browser session and its CSRF token (cookie authentication only)", None, 200, "Session", "C"),
    ("delete", "/v1/sessions/current", "auth", "Sign out: revoke the browser session and clear its cookie (needs X-SF-CSRF)", None, 200, "Object", "C"),
    ("get", "/v1/jobs/{job}", "jobs", "Job state, attempts, result and error code", None, 200, "Job", ""),
    ("post", "/v1/jobs/{job}/cancel", "jobs", "Cancel a queued or running job (idempotent)", None, 200, "Job", ""),
    ("get", "/v1/jobs/{job}/events", "jobs", "Ordered job events as Server-Sent Events; resumes after Last-Event-ID", None, 200, None, "S"),
    ("post", "/v1/bundles/replay", "bundles", "Verify and replay an uploaded case bundle (zip body); optional trusted_key query (accepts that signer for integrity only; trusted stays false unless the deployment key signed it). Needs bundle.export or evidence.read in a project (or a global administrator) and the export scope on scope-limited tokens; source-restricted tokens are refused; capped in size (413) and concurrency (429); audited as bundle.replay", "Zip", 200, "ReplayResult", ""),
    ("get", "/v1/plugins", "plugins", "List registered plugin manifests", None, 200, "Page", ""),
    ("post", "/v1/plugins", "plugins", "Register a pinned plugin manifest (static preflight: protocol, contract, sha256 digest of the installed artifact, SPDX licence, allowlisted capabilities, quotas); name@version is immutable", "PluginManifest", 201, "Object", "A"),
    ("post", "/v1/plugins/{plugin}/approve", "plugins", "Approve a plugin for the digest of a passing contract-suite run of its pinned artifact (approver differs from the registrant)", "PluginApproval", 200, "Object", "A"),
    ("post", "/v1/plugins/{plugin}/conformance", "plugins", "Run the contract suite (preflight/normal/denied/mismatch/timeout/cancel/retry/cleanup) in the sandbox and store the result digest", None, 200, "PluginConformance", "A"),
    ("get", "/v1/plugins/{plugin}/conformance", "plugins", "Stored contract-suite runs of a plugin", None, 200, "Page", "A"),
    ("post", "/v1/plugins/{plugin}/revoke", "plugins", "Revoke a plugin: every later run (transform, lab action) fails closed", None, 200, "Object", "A"),
    ("get", "/v1/ops/connector-health", "ops", "Source state, completeness and last error: ?project=<id> for a project operator (ops.read); without it, every project (global admin)", None, 200, "Page", ""),
    ("get", "/v1/ops/worker-pools", "ops", "Queue depth by job state: ?project=<id> for a project operator (ops.read); without it, the deployment (global admin)", None, 200, "Object", ""),
    ("post", "/v1/ops/purge", "ops", "Apply retention (quarantine, artifacts, events) now", None, 200, "Object", "A"),
    ("get", "/v1/ops/backup", "ops", "Stream a metadata backup", None, 200, "Object", "A"),
    ("post", "/v1/ops/restore", "ops", "Restore metadata from a backup", "Object", 200, "Object", "A"),
    ("get", "/v1/ops/doctor", "ops", "Engine, storage, CAS, lab and runtime checks", None, 200, "Object", "A"),
    ("get", "/v1/ops/audit/verify", "ops", "Verify the audit trail: hash chain, signed retention checkpoint and signed head anchors (status verified, unanchored, tampered or key_unavailable)", None, 200, "AuditVerification", "A"),
    ("post", "/v1/ops/audit/anchor", "ops", "Sign the current audit chain head with the deployment key now (409 when the chain is empty)", None, 200, "AuditAnchor", "A"),
    ("post", "/v1/projects", "projects", "Create a project (caller becomes owner)", "ProjectCreate", 201, "Project", ""),
    ("get", "/v1/projects", "projects", "Projects the caller is a member of", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}", "projects", "Get a project", None, 200, "Project", ""),
    ("delete", "/v1/projects/{project}", "projects", "Delete a project and its artifacts (refused under legal hold)", None, 200, "Object", ""),
    ("put", "/v1/projects/{project}/ai", "projects", "Enable or disable AI assistance (off by default; a cloud provider is an owner decision)", "AISetting", 200, "Project", ""),
    ("get", "/v1/projects/{project}/policy", "projects", "The project policy in force: version, hash, self-approval, export, role overrides", None, 200, "Policy", ""),
    ("put", "/v1/projects/{project}/policy", "projects", "Replace the project policy (owners only; expected_version must match; approvals made under an older policy become stale)", "PolicyUpdate", 200, "Policy", ""),
    ("get", "/v1/projects/{project}/policy/versions/{version}", "projects", "A stored policy version (approvals reference the version and hash they were made under)", None, 200, "Policy", ""),
    ("post", "/v1/projects/{project}/break-glass", "projects", "Global admins: an explicit, expiring (max 24h), audited auditor or owner membership; needs a reason; refused to browser sessions", "BreakGlass", 201, "Member", "A"),
    ("get", "/v1/projects/{project}/limits", "projects", "Effective resource limits of the project: reconcile event budget and ingest quotas (quarantine records, storage bytes, ingest bytes per period) with deployment maximums and current usage", None, 200, "ProjectLimitsView", ""),
    ("put", "/v1/projects/{project}/limits", "projects", "Set the project's reconcile event budget and ingest quotas (project admin; 0 restores the deployment default, never negative or above the deployment maximum)", "ProjectLimits", 200, "ProjectLimitsView", ""),
    ("get", "/v1/projects/{project}/members", "projects", "List members and roles", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/members", "projects", "Add a member with a role", "Member", 201, "Member", ""),
    ("delete", "/v1/projects/{project}/members/{subject}", "projects", "Remove a member", None, 200, "Object", ""),
    ("get", "/v1/projects/{project}/audit", "projects", "Hash-chained audit trail in sequence order (at most 500 per page; ?after=seq is still accepted)", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/jobs", "jobs", "Jobs of the project", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/sources", "sources", "Register a source from SourceSpec v1 (read-only scopes only)", "SourceSpec", 201, "Source", ""),
    ("get", "/v1/projects/{project}/sources", "sources", "List sources", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/sources/{source}", "sources", "Get a source", None, 200, "Source", ""),
    ("post", "/v1/projects/{project}/sources/{source}/validate", "sources", "Discover schema, sample and PII preview read-only", None, 200, "Object", ""),
    ("post", "/v1/projects/{project}/sources/{source}/approve", "sources", "Record source-owner approval of the declared read scopes (four-eyes: not by the registrant unless the deployment allows self-approval)", None, 200, "Source", ""),
    ("post", "/v1/projects/{project}/sources/{source}/revoke", "sources", "Revoke a source (stops ingestion)", None, 200, "Source", ""),
    ("post", "/v1/projects/{project}/sources/{source}/snapshot", "sources", "Pull a snapshot / next stream pages", "SnapshotRequest", 202, "Job", "J"),
    ("post", "/v1/projects/{project}/sources/{source}/stream/{action}", "sources", "Start, pause or stop streaming (action: start|pause|stop)", None, 200, "Source", ""),
    ("get", "/v1/projects/{project}/sources/{source}/checkpoints", "sources", "Committed checkpoints", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/sources/{source}/checkpoints/reset", "sources", "Reset a partition checkpoint to the start or a cursor (source.approve + ops.write; a forward skip opens a gap)", "CheckpointReset", 200, "Object", ""),
    ("get", "/v1/projects/{project}/sources/{source}/gaps", "sources", "Gaps of one source", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/sources/{source}/quarantine", "sources", "Quarantined records (sanitized)", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/sources/{source}/quarantine/{record}/raw", "sources", "Restricted raw input of a quarantined record (raw-read permission, audited; expires after raw_days)", None, 200, "QuarantineRaw", ""),
    ("post", "/v1/projects/{project}/sources/{source}/quarantine/reprocess", "sources", "Reprocess buffered quarantined records with the current approved spec into a new batch", "ReprocessRequest", 200, "Object", ""),
    ("get", "/v1/projects/{project}/sources/{source}/profile", "sources", "Source profile kept from the latest successful validation (columns, types, row counts, privileges)", None, 200, "Object", ""),
    ("get", "/v1/projects/{project}/sources/{source}/schema-versions", "sources", "Approved schema versions of the source", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/sources/{source}/revisions", "sources", "Proposed and approved source spec revisions", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/sources/{source}/revisions", "sources", "Propose a source spec revision (new schema version, mapping, scope); checked against the compatibility rule", "SourceRevisionRequest", 201, "Object", ""),
    ("post", "/v1/projects/{project}/sources/{source}/revisions/{revision}/approve", "sources", "Approve a source spec revision (four-eyes); keeps checkpoints and ledger history", None, 200, "Source", ""),
    ("get", "/v1/projects/{project}/sources/{source}/batches", "sources", "Ingest batches", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/gaps", "sources", "Gaps across sources", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/gaps/{gap}/resolve", "sources", "Close a gap by the later full read that covers it (CONFLICT without one)", "Note", 200, "Object", ""),
    ("post", "/v1/projects/{project}/gaps/{gap}/attest", "sources", "Request a four-eyes accepted-loss attestation with evidence and loss interval", "GapAttest", 200, "Object", ""),
    ("post", "/v1/projects/{project}/gaps/{gap}/attest/approve", "sources", "Approve an accepted-loss attestation (approver must differ from requester)", "Note", 200, "Object", ""),
    ("post", "/v1/projects/{project}/rulesets", "rules", "Create a rule set version (draft; validated by the engine)", "RuleDoc", 201, "RuleSet", ""),
    ("get", "/v1/projects/{project}/rulesets", "rules", "List rule set versions", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/rulesets/{ruleset}", "rules", "Get a rule set version", None, 200, "RuleSet", ""),
    ("post", "/v1/projects/{project}/rulesets/{ruleset}/approve", "rules", "Approve a rule set (reviewer must differ from author)", None, 200, "RuleSet", ""),
    ("get", "/v1/projects/{project}/crosswalk", "identity", "Latest identity crosswalk revision", None, 200, "Object", ""),
    ("post", "/v1/projects/{project}/crosswalk", "identity", "Add a crosswalk revision", "Crosswalk", 201, "Object", ""),
    ("get", "/v1/projects/{project}/match-candidates", "identity", "Match candidates awaiting review (?decision=)", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/match-candidates/{candidate}/review", "identity", "Accept or reject a match candidate", "Decision", 200, "Object", ""),
    ("get", "/v1/projects/{project}/entities/{entity}/views", "identity", "State views of one logical entity (<entityType>:<key>, URL-escaped) in every source of a completed reconciliation (?reconciliation=<id>, default: the latest completed run whose rule set declares the entity type), rebuilt from that run's frozen inputs, with per-source evidence references (evidence.read; INCONCLUSIVE when the inputs can no longer be reproduced)", None, 200, "EntityViews", ""),
    ("get", "/v1/projects/{project}/mappings", "rules", "Entity type mappings of every rule-set version (?ruleset=<name>)", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/mappings", "rules", "Propose new mappings: a new draft version of the named rule set with only its entityTypes replaced (engine-validated; runs nothing until approved)", "RuleComponentRequest", 201, "RuleComponent", ""),
    ("get", "/v1/projects/{project}/mappings/{ruleset}", "rules", "Mappings of one rule-set version", None, 200, "RuleComponent", ""),
    ("post", "/v1/projects/{project}/mappings/{ruleset}/approve", "rules", "Approve the rule-set version carrying these mappings (rules.approve; reviewer must differ from the author)", None, 200, "RuleComponent", ""),
    ("get", "/v1/projects/{project}/authorities", "rules", "Field authorities of every rule-set version (?ruleset=<name>)", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/authorities", "rules", "Propose new authorities: a new draft version of the named rule set with only its authorities replaced", "RuleComponentRequest", 201, "RuleComponent", ""),
    ("get", "/v1/projects/{project}/authorities/{ruleset}", "rules", "Authorities of one rule-set version", None, 200, "RuleComponent", ""),
    ("post", "/v1/projects/{project}/authorities/{ruleset}/approve", "rules", "Approve the rule-set version carrying these authorities (reviewer must differ from the author)", None, 200, "RuleComponent", ""),
    ("get", "/v1/projects/{project}/invariants", "rules", "Invariants of every rule-set version (?ruleset=<name>)", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/invariants", "rules", "Propose new invariants: a new draft version of the named rule set with only its invariants replaced", "RuleComponentRequest", 201, "RuleComponent", ""),
    ("get", "/v1/projects/{project}/invariants/{ruleset}", "rules", "Invariants of one rule-set version", None, 200, "RuleComponent", ""),
    ("post", "/v1/projects/{project}/invariants/{ruleset}/approve", "rules", "Approve the rule-set version carrying these invariants (reviewer must differ from the author)", None, 200, "RuleComponent", ""),
    ("post", "/v1/projects/{project}/reconciliations", "reconciliation", "Start a read-only reconciliation", "ReconcileRequest", 202, "Job", "J"),
    ("get", "/v1/projects/{project}/reconciliations", "reconciliation", "List reconciliations", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/reconciliations/{rec}", "reconciliation", "Reconciliation state and summary", None, 200, "Object", ""),
    ("get", "/v1/projects/{project}/reconciliations/{rec}/findings", "reconciliation", "Findings this reconciliation reported, immutable (filters: category, rule_id, status, source, cursor, limit)", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/reconciliations/{rec}/coverage", "reconciliation", "Coverage and source completeness", None, 200, "Object", ""),
    ("get", "/v1/projects/{project}/reconciliations/{rec}/events", "reconciliation", "Progress events (SSE)", None, 200, None, "S"),
    ("post", "/v1/projects/{project}/reconciliations/{rec}/cancel", "reconciliation", "Cancel the reconciliation job", None, 200, "Job", ""),
    ("post", "/v1/projects/{project}/reconciliations/{rec}/resume", "reconciliation", "Resume a FAILED or CANCELLED reconciliation: the same rule set (still approved), cutoff and pinned knowledge time as a new job; the new run records resumed_from", None, 202, "Job", "J"),
    ("post", "/v1/projects/{project}/reconciliations/{rec}/review", "reconciliation", "Reviewer sign-off of a COMPLETED reconciliation (accept or reject; reviewer must differ from whoever ran it unless the project allows self-approval; final)", "ReconciliationReview", 200, "Object", ""),
    ("get", "/v1/projects/{project}/findings", "findings", "Findings (filters: category, rule_id, status, source, cutoff, reconciliation_id, include_superseded, cursor, limit)", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/findings/{finding}", "findings", "A finding with evidence references", None, 200, "Finding", ""),
    ("get", "/v1/projects/{project}/findings/{finding}/timeline", "findings", "Partial-order timeline of the latest investigation", None, 200, "Object", ""),
    ("get", "/v1/projects/{project}/findings/{finding}/graph", "findings", "Evidence graph of the latest investigation", None, 200, "Object", ""),
    ("get", "/v1/projects/{project}/findings/{finding}/hypotheses", "findings", "Evidence-classed hypotheses, rejected AI proposals, impact and divergence point", None, 200, "Object", ""),
    ("post", "/v1/projects/{project}/findings/{finding}/investigate", "findings", "Build graph, timeline and hypotheses (AI only if enabled)", "InvestigateRequest", 201, "Object", ""),
    ("post", "/v1/projects/{project}/findings/{finding}/review", "findings", "Record a disposition", "Disposition", 200, "Finding", ""),
    ("post", "/v1/projects/{project}/findings/{finding}/recovery-plans", "recovery", "Synthesize typed recovery candidates and run the model (at most MODEL_ONLY)", None, 201, "RecoveryPlan", ""),
    ("post", "/v1/projects/{project}/findings/{finding}/experiments", "recovery", "Run an approved controlled cause-injection lab experiment for one hypothesis (typed lab fault plus a control run without it; supports the hypothesis for that lab profile and fixture only)", "ExperimentRequest", 202, "Job", "J"),
    ("get", "/v1/projects/{project}/findings/{finding}/experiments", "recovery", "Cause-injection experiments of a finding", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/findings/{finding}/experiments/approvals", "recovery", "Reviewer decision for one cause-injection experiment (bound to finding signature, hypothesis, fault and profile; expiring)", "ExperimentApproval", 201, "Object", ""),
    ("post", "/v1/projects/{project}/findings/{finding}/export", "bundles", "Export a signed case bundle for a finding (categories that describe a case; needs a finding or recovery-plan export approval)", None, 201, "Bundle", ""),
    ("post", "/v1/projects/{project}/findings/{finding}/approvals", "bundles", "Reviewer export decision for a finding (scope export, expiring, bound to the finding's signature; the reviewer cannot export on it)", "Approval", 201, "Object", ""),
    ("get", "/v1/projects/{project}/recovery-plans", "recovery", "List recovery plans", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/recovery-plans/{plan}", "recovery", "Get a recovery plan", None, 200, "RecoveryPlan", ""),
    ("post", "/v1/projects/{project}/recovery-plans/{plan}/approvals", "recovery", "Reviewer decision for lab rehearsal or export (scoped, expiring, bound to input hash)", "Approval", 201, "Object", ""),
    ("post", "/v1/projects/{project}/recovery-plans/{plan}/cancel", "recovery", "Withdraw a recovery plan (plan.create or plan.approve): state CANCELLED (terminal, idempotent), its queued or running rehearsals are cancelled, it can no longer be approved or rehearsed; recorded trials stay as evidence", "PlanCancel", 200, "RecoveryPlan", ""),
    ("post", "/v1/projects/{project}/recovery-plans/{plan}/lab-rehearse", "recovery", "Rehearse the approved plan in the isolated lab", "RehearseRequest", 202, "Job", "J"),
    ("get", "/v1/projects/{project}/recovery-plans/{plan}/trials", "recovery", "Model and lab trials with checks", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/recovery-plans/{plan}/effects", "recovery", "Mocked/lab effects recorded per trial", None, 200, "Page", ""),
    ("get", "/v1/projects/{project}/recovery-plans/{plan}/manifest", "recovery", "ValidatedPlan manifest: versions, alternatives, action graph, effect diff, lab evidence, risks and the read-only validation recipe", None, 200, "ValidatedPlan", ""),
    ("post", "/v1/projects/{project}/recovery-plans/{plan}/export", "bundles", "Export a signed case bundle including plan, trials and limitations", None, 201, "Bundle", ""),
    ("post", "/v1/projects/{project}/recovery-plans/{plan}/verify-current-state", "recovery", "Re-reads the plan's approved sources (read-only snapshot pull; callers without ingest permission need snapshots newer than the plan) and re-reconciles: VERIFIED_CURRENT_STATE, PARTIAL or UNKNOWN with a reason; re-checks unaffected invariants; never infers operator action", None, 200, "VerificationResult", ""),
    ("get", "/v1/projects/{project}/bundles/{bundle}", "bundles", "Bundle metadata", None, 200, "Bundle", ""),
    ("get", "/v1/projects/{project}/bundles/{bundle}/download", "bundles", "Download the bundle zip", None, 200, None, "Z"),
    ("post", "/v1/projects/{project}/bundles/{bundle}/replay", "bundles", "Replay a stored bundle", None, 200, "ReplayResult", ""),
    ("post", "/v1/projects/{project}/bundles/detokenize", "bundles", "Reverse identifier tokens (idt_...) of this project's bundles with the project key (export permission; audited)", "DetokenizeRequest", 200, "DetokenizeResult", ""),
    ("post", "/v1/projects/{project}/schedules", "schedules", "Create a budgeted schedule (inactive until approved)", "ScheduleRequest", 201, "Object", ""),
    ("get", "/v1/projects/{project}/schedules", "schedules", "List schedules", None, 200, "Page", ""),
    ("post", "/v1/projects/{project}/schedules/{schedule}/approve", "schedules", "Approve and sign a schedule", None, 200, "Object", ""),
    ("post", "/v1/projects/{project}/schedules/{schedule}/revoke", "schedules", "Revoke a schedule and cancel the runs it queued", None, 200, "Object", ""),
    ("get", "/v1/projects/{project}/alerts", "schedules", "Sanitized schedule result alerts (counts per category, rule ids/versions, coverage; no business keys or values), cursor paginated; filters severity, schedule_id", None, 200, "AlertPage", ""),
    ("get", "/v1/projects/{project}/alerts/stream", "schedules", "Schedule alerts as Server-Sent Events in sequence order; resumes after Last-Event-ID (the alert id)", None, 200, None, "S"),
    ("post", "/v1/webhooks/{project}/{source}", "sources", "Signed push receiver (X-SF-Signature: t=<unix>,v1=<hmac>; replay-protected)", "Object", 202, "Object", "W"),
]

OBJ = {"type": "object", "additionalProperties": True}
SCHEMAS = {
    "Object": OBJ,
    "Problem": {"type": "object", "required": ["type", "title", "status", "code", "request_id"], "properties": {
        "type": {"type": "string", "format": "uri"}, "title": {"type": "string"}, "status": {"type": "integer"},
        "code": {"type": "string", "enum": ["INVALID_INPUT", "POLICY_DENIED", "APPROVAL_REQUIRED", "CONFLICT", "RESOURCE_LIMIT", "UNSUPPORTED",
                                              "INCONCLUSIVE", "INTERNAL_ERROR", "NOT_FOUND", "UNAUTHENTICATED"]},
        "detail": {"type": "string"}, "request_id": {"type": "string"},
        "correlation_ref": {"type": "string", "pattern": "^[0-9a-f]{32}$", "description": "W3C trace id of the request (also in X-Correlation-Ref, logs and the jobs it submitted)"},
        "fields": {"type": "object", "additionalProperties": {"type": "string"}}}},
    "Page": {"type": "object", "required": ["items"], "description": "One page of a list resource, ordered by the resource's stable id. Pass next back unchanged as ?cursor= for the following page; it is absent on the last page.",
             "properties": {"items": {"type": "array", "items": OBJ}, "next": {"type": "string", "description": "Opaque cursor bound to this list and its filters; absent on the last page"}}},
    "Principal": {"type": "object", "properties": {"subject": {"type": "string"}, "kind": {"type": "string"}, "admin": {"type": "boolean"}, "scopes": {"type": "array", "items": {"type": "string"}},
        "projects": {"type": "array", "items": {"type": "string"}}, "sources": {"type": "array", "items": {"type": "string"}}, "token_id": {"type": "string"},
        "expires_at": {"type": "string", "format": "date-time"}, "via": {"type": "string", "enum": ["token", "oidc", "session"]},
        "impersonated": {"type": "boolean", "description": "break-glass token an administrator issued for a project member: no evidence, export, approvals or policy"}}},
    "TokenRequest": {"type": "object", "properties": {"subject": {"type": "string"}, "scopes": {"type": "array", "items": {"type": "string",
        "enum": ["read", "write", "ingest", "reconcile", "lab", "export", "admin"]}}, "projects": {"type": "array", "items": {"type": "string"}},
        "sources": {"type": "array", "items": {"type": "string"}, "description": "restrict to these source ids of the token's projects: read the project and ingest only"},
        "ttl_hours": {"type": "integer", "minimum": 0, "maximum": 2160, "description": "0 = deployment default (7 days); the deployment maximum may be lower"},
        "reason": {"type": "string", "maxLength": 500, "description": "required (10..500 characters) when a global administrator issues a token for a human subject that is already a project member: break-glass impersonation, at most 24 hours, scopes read/write/ingest/reconcile/lab only, never evidence, export, approvals or policy; recorded in the subject's projects"}}},
    "TokenIssued": {"type": "object", "properties": {"token": {"type": "string"}, "id": {"type": "string"}, "expires_at": {"type": "string", "format": "date-time"},
        "scopes": {"type": ["array", "null"], "items": {"type": "string"}}, "projects": {"type": ["array", "null"], "items": {"type": "string"}},
        "sources": {"type": ["array", "null"], "items": {"type": "string"}}}},
    "APIToken": {"type": "object", "required": ["id", "subject", "expires_at"], "properties": {"id": {"type": "string"}, "subject": {"type": "string"},
        "scopes": {"type": ["array", "null"], "items": {"type": "string"}}, "projects": {"type": ["array", "null"], "items": {"type": "string"}},
        "sources": {"type": ["array", "null"], "items": {"type": "string"}}, "kind": {"type": "string", "enum": ["", "session"]}, "parent_id": {"type": "string"},
        "issued_with": {"type": "string"}, "origin": {"type": "string"}, "revoked": {"type": "boolean"}, "expires_at": {"type": "string", "format": "date-time"},
        "created_at": {"type": "string", "format": "date-time"}, "revoked_at": {"type": "string", "format": "date-time"}, "revoked_by": {"type": "string"},
        "impersonation": {"type": "boolean"}, "reason": {"type": "string"}}},
    "TokenPage": {"type": "object", "required": ["items"], "properties": {"items": {"type": "array", "items": {"$ref": "#/components/schemas/APIToken"}},
        "next": {"type": "string", "description": "Opaque cursor bound to this list and its filters; absent on the last page"}}},
    "SessionRequest": {"type": "object", "properties": {"projects": {"type": "array", "items": {"type": "string"}, "description": "narrow the session to some of the caller's projects"}}},
    "Session": {"type": "object", "required": ["id", "subject", "expires_at", "csrf_token"], "properties": {"id": {"type": "string"}, "subject": {"type": "string"},
        "projects": {"type": "array", "items": {"type": "string"}}, "origin": {"type": "string"}, "expires_at": {"type": "string", "format": "date-time"},
        "csrf_token": {"type": "string", "description": "send in X-SF-CSRF on every state-changing request made with the session cookie"}}},
    "Policy": {"type": "object", "properties": {"project_id": {"type": "string"}, "version": {"type": "integer"}, "hash": {"type": "string"},
        "allow_self_approval": {"type": "boolean"}, "export_allowed": {"type": "boolean"},
        "role_overrides": {"type": "object", "additionalProperties": {"type": "array", "items": {"type": "string"}}},
        "previous_hash": {"type": "string"}, "updated_by": {"type": "string"}, "updated_at": {"type": "string", "format": "date-time"},
        "deployment_allows_self_approval": {"type": "boolean"}, "effective_self_approval": {"type": "boolean"}}},
    "PolicyUpdate": {"type": "object", "required": ["expected_version", "allow_self_approval", "export_allowed"], "properties": {"expected_version": {"type": "integer"},
        "allow_self_approval": {"type": "boolean"}, "export_allowed": {"type": "boolean"},
        "role_overrides": {"type": "object", "description": "role -> actions; each list stays within the role's bounds; owner cannot be overridden",
                           "additionalProperties": {"type": "array", "items": {"type": "string"}}}}},
    "BreakGlass": {"type": "object", "required": ["role", "reason"], "properties": {"role": {"type": "string", "enum": ["auditor", "owner"]},
        "reason": {"type": "string", "minLength": 10, "maxLength": 500}, "ttl_hours": {"type": "integer", "minimum": 1, "maximum": 24, "default": 4}}},
    "Job": {"type": "object", "properties": {"id": {"type": "string"}, "project_id": {"type": "string"}, "kind": {"type": "string", "enum": ["ingest", "reconcile", "rehearse", "experiment"]},
        "state": {"type": "string", "enum": ["QUEUED", "RUNNING", "SUCCEEDED", "FAILED", "CANCELLED", "BLOCKED"]}, "attempts": {"type": "integer"},
        "result": OBJ, "error": {"type": "string"}, "error_code": {"type": "string"},
        "traceparent": {"type": "string", "description": "W3C traceparent of the submitting request; the worker continues this trace"},
        "request_id": {"type": "string", "description": "request id of the submitting request"}}},
    "ProjectCreate": {"type": "object", "required": ["name"], "properties": {"name": {"type": "string", "maxLength": 120}, "retention": {"$ref": "#/components/schemas/RetentionRequest"}}},
    "RetentionRequest": {"type": "object", "description": "Per-project retention (§17.3); an omitted or zero value takes the default (30/7/90 days); values outside the bounds are refused (400), never clamped",
        "properties": {"sanitized_days": {"type": "integer", "minimum": 1, "maximum": 3650}, "raw_days": {"type": "integer", "minimum": 1, "maximum": 365},
        "audit_days": {"type": "integer", "minimum": 30, "maximum": 3650}, "legal_hold": {"type": "boolean"},
        "legal_hold_reason": {"type": "string", "minLength": 10, "maxLength": 500, "description": "required with legal_hold; the hold is recorded as placed by the caller and audited (retention.legal_hold)"}}},
    "Project": {"type": "object", "properties": {"id": {"type": "string"}, "name": {"type": "string"}, "ai_enabled": {"type": "boolean"},
        "ai_provider": {"type": "string", "enum": ["", "off", "local", "openai", "anthropic"]}, "created_by": {"type": "string"},
        "created_at": {"type": "string", "format": "date-time"}, "retention": OBJ}},
    "AISetting": {"type": "object", "required": ["enabled"], "properties": {"enabled": {"type": "boolean"}, "provider": {"type": "string", "enum": ["off", "local", "openai", "anthropic"]}}},
    "ProjectLimits": {"type": "object", "properties": {"reconcile_event_budget": {"type": "integer", "minimum": 0},
        "quarantine_records": {"type": "integer", "format": "int64", "minimum": 0, "description": "max open quarantined records (0: deployment default)"},
        "storage_bytes": {"type": "integer", "format": "int64", "minimum": 0, "description": "max stored bytes: unexpired CAS artifacts plus ledger record bytes (0: deployment default)"},
        "ingest_bytes": {"type": "integer", "format": "int64", "minimum": 0, "description": "max ledger record bytes appended per ingest period (0: deployment default)"}}},
    "ProjectLimitsView": {"type": "object", "properties": {"reconcile_event_budget": {"type": "integer"}, "reconcile_event_budget_max": {"type": "integer"},
        "reconcile_event_budget_default": {"type": "boolean"},
        **{f"{q}{suffix}": {"type": "integer", "format": "int64", "description": desc.format(q=q)} for q in ("quarantine_records", "storage_bytes", "ingest_bytes")
           for suffix, desc in (("", "effective {q} quota (0: unlimited)"), ("_max", "deployment maximum of {q} (0: unlimited)"), ("_used", "current usage of {q}"))},
        "storage_artifact_bytes": {"type": "integer", "format": "int64", "description": "unexpired CAS artifact bytes in storage_bytes_used"},
        "storage_record_bytes": {"type": "integer", "format": "int64", "description": "ledger record bytes in storage_bytes_used"},
        "ingest_period_seconds": {"type": "integer", "format": "int64"}, "ingest_period_start": {"type": "string", "format": "date-time"}}},
    "QuarantineRaw": {"type": "object", "properties": {"record_id": {"type": "string"}, "kind": {"type": "string", "enum": ["record", "row"]},
        "classification": {"type": "string"}, "digest": {"type": "string"}, "expires_at": {"type": "string", "format": "date-time"}, "record": OBJ, "row": {"type": "string"}}},
    "ReprocessRequest": {"type": "object", "properties": {"ids": {"type": "array", "items": {"type": "string"}}}},
    "SourceRevisionRequest": {"type": "object", "required": ["spec"], "properties": {"spec": {"$ref": "../schemas/source/source-spec.v1.schema.json"}, "reason": {"type": "string"}}},
    "Member": {"type": "object", "required": ["subject", "role"], "properties": {"subject": {"type": "string"}, "role": {"type": "string",
        "enum": ["owner", "admin", "reviewer", "developer", "operator", "auditor", "service"]}}},
    "SourceSpec": {"$ref": "../schemas/source/source-spec.v1.schema.json"},
    "Source": OBJ,
    "SnapshotRequest": {"type": "object", "properties": {"max_pages": {"type": "integer", "minimum": 0}}},
    "Note": {"type": "object", "properties": {"note": {"type": "string"}}},
    "CheckpointReset": {"type": "object", "required": ["partition", "to"], "properties": {"partition": {"type": "string"},
        "to": {"type": "string", "enum": ["start", "cursor"]}, "cursor": {"type": "string"}}},
    "GapAttest": {"type": "object", "required": ["evidence", "loss_from"], "properties": {"evidence": {"type": "string"}, "note": {"type": "string"},
        "loss_from": {"type": "string", "format": "date-time"}, "loss_to": {"type": "string", "format": "date-time"}}},
    "RuleDoc": {"$ref": "../schemas/rule/rule-spec.v1.schema.json"},
    "RuleSet": OBJ,
    "Crosswalk": {"type": "object", "required": ["entries"], "properties": {"entries": {"type": "array", "items": {"$ref": "../schemas/crosswalk/crosswalk.v1.schema.json#/$defs/entry"}},
        "replace": {"type": "boolean"}, "reason": {"type": "string"}}},
    "Decision": {"type": "object", "required": ["decision"], "properties": {"decision": {"type": "string", "enum": ["accept", "reject"]}}},
    "ReconciliationReview": {"type": "object", "required": ["decision"], "properties": {"decision": {"type": "string", "enum": ["accept", "reject"]},
        "comment": {"type": "string", "maxLength": 2000}}},
    "PlanCancel": {"type": "object", "properties": {"reason": {"type": "string", "maxLength": 2000}}},
    "RuleComponentRequest": {"type": "object", "required": ["ruleset", "spec"], "properties": {"ruleset": {"type": "string", "description": "name of an existing rule set"},
        "spec": {"description": "the component: entityTypes object (mappings), authorities array or invariants array of rule-spec v1"},
        "base_version": {"type": "integer", "minimum": 0, "description": "when set, must be the latest version of the rule set (else 409)"}}},
    "RuleComponent": {"type": "object", "required": ["id", "component", "ruleset", "version", "status", "spec", "hash"], "properties": {
        "id": {"type": "string", "description": "the rule-set version id"}, "component": {"type": "string", "enum": ["mappings", "authorities", "invariants"]},
        "ruleset": {"type": "string"}, "version": {"type": "integer"}, "status": {"type": "string", "enum": ["draft", "invalid", "approved"]},
        "spec": {}, "hash": {"type": "string"}, "ruleset_hash": {"type": "string"}, "created_by": {"type": "string"},
        "created_at": {"type": "string", "format": "date-time"}, "approved_by": {"type": "string"}, "approved_at": {"type": "string", "format": "date-time"},
        "errors": {"type": ["array", "null"], "items": {"type": "string"}}, "warnings": {"type": ["array", "null"], "items": {"type": "string"}}}},
    "EntityViews": {"type": "object", "required": ["logical_id", "entity_type", "identity", "reconciliation_id", "cutoff", "views"], "properties": {
        "logical_id": {"type": "string"}, "entity_type": {"type": "string"}, "identity": {"type": "string", "enum": ["resolved", "ambiguous", "unmatched"]},
        "parent": {"type": "string"}, "reconciliation_id": {"type": "string"}, "cutoff": {"type": "string"}, "known_at": {"type": "string"},
        "ruleset_id": {"type": "string"}, "rule_hash": {"type": "string"}, "crosswalk_revision": {"type": "integer"}, "events_digest": {"type": "string"},
        "views": {"type": "array", "items": {"type": "object", "required": ["source", "present", "fields", "evidence"], "properties": {
            "source": {"type": "string"}, "present": {"type": "boolean"}, "fields": OBJ, "last_change": {"type": "string"},
            "order_basis": {"type": "string", "enum": ["", "offset", "time"]}, "completeness": {},
            "evidence": {"type": "array", "items": {"type": "object", "properties": {"source": {"type": "string"}, "event_id": {"type": "string"},
                "partition": {"type": "string"}, "offset": {"type": ["string", "null"]}, "digest": {"type": "string"}}}}}}}}},
    "ReconcileRequest": {"type": "object", "required": ["ruleset_id"], "properties": {"ruleset_id": {"type": "string"}, "cutoff": {"type": "string", "format": "date-time"},
        "known_at": {"type": "string", "format": "date-time"}, "schedule_id": {"type": "string"}, "parameters": OBJ}},
    "Finding": {"$ref": "../schemas/finding/finding.v1.schema.json"},
    "InvestigateRequest": {"type": "object", "properties": {"use_ai": {"type": "boolean", "default": False}}},
    "Disposition": {"type": "object", "required": ["disposition"], "properties": {"disposition": {"type": "string"}}},
    "RecoveryPlan": {"$ref": "../schemas/plan/recovery-plan.v1.schema.json"},
    "Approval": {"type": "object", "required": ["decision"], "properties": {"decision": {"type": "string", "enum": ["approve", "reject"]},
        "scope": {"type": "string", "enum": ["lab_rehearsal", "export"], "default": "lab_rehearsal"}, "comment": {"type": "string"}}},
    "RehearseRequest": {"type": "object", "properties": {"profile": {"type": "string", "default": "compose-demo@1", "enum": ["compose-demo@1", "shipping-demo@1"]}, "seed": {"type": "integer"}}},
    "ExperimentRequest": {"type": "object", "required": ["hypothesis_kind"], "properties": {"hypothesis_kind": {"type": "string"},
        "fault": {"type": "string", "description": "typed lab fault; default: the profile's first fault that tests the hypothesis"},
        "profile": {"type": "string", "default": "compose-demo@1"}}},
    "ExperimentApproval": {"type": "object", "required": ["hypothesis_kind", "decision"], "properties": {"hypothesis_kind": {"type": "string"}, "fault": {"type": "string"},
        "profile": {"type": "string", "default": "compose-demo@1"}, "decision": {"type": "string", "enum": ["approve", "reject"]}, "comment": {"type": "string"}}},
    "ValidatedPlan": {"$ref": "../schemas/plan/validated-plan.v1.schema.json"},
    "Bundle": OBJ,
    "DetokenizeRequest": {"type": "object", "required": ["tokens"], "properties": {"tokens": {"type": "array", "minItems": 1, "maxItems": 1000, "items": {"type": "string"}}}},
    "DetokenizeResult": {"type": "object", "properties": {"identifiers": {"type": "object", "additionalProperties": {"type": "string"}},
        "unresolved": {"type": "array", "items": {"type": "string"}}}},
    "AuditVerification": {"type": "object", "required": ["status", "ok", "events", "head_seq", "checkpoint_seq", "anchors", "untrusted_anchors", "anchored_seq", "unanchored_events"],
        "properties": {"status": {"type": "string", "enum": ["verified", "unanchored", "tampered", "key_unavailable"]}, "ok": {"type": "boolean"},
        "reason": {"type": "string"}, "events": {"type": "integer"}, "head_seq": {"type": "integer"}, "head_hash": {"type": "string"},
        "checkpoint_seq": {"type": "integer"}, "anchors": {"type": "integer"}, "untrusted_anchors": {"type": "integer"},
        "anchored_seq": {"type": "integer"}, "anchored_at": {"type": "string", "format": "date-time"}, "anchor_key_id": {"type": "string"},
        "unanchored_events": {"type": "integer"}, "key_id": {"type": "string"}}},
    "AuditAnchor": {"type": "object", "required": ["seq", "hash", "time", "reason", "key_id", "public_key", "signature"],
        "properties": {"seq": {"type": "integer"}, "hash": {"type": "string"}, "time": {"type": "string", "format": "date-time"},
        "reason": {"type": "string", "enum": ["interval", "on_demand", "backup", "restore", "shutdown"]}, "key_id": {"type": "string"},
        "public_key": {"type": "string"}, "signature": {"type": "string"}}},
    "ReplayResult": {"type": "object", "properties": {"case_id": {"type": "string"}, "valid": {"type": "boolean"}, "signer": {"type": "string"}, "trusted": {"type": "boolean"},
        "signer_matches_supplied_key": {"type": "boolean"}, "finding_reproduced": {"type": "boolean"}, "reproduced_category": {"type": "string"},
        "graph_digest_match": {"type": "boolean"}, "tables_read": {"type": ["array", "null"], "items": {"type": "string"}}, "table_digest_match": {"type": "boolean"}, "files": {"type": ["array", "null"], "items": {"type": "string"}},
        "notes": {"type": ["array", "null"], "items": {"type": "string"}}}},
    "VerificationResult": {"type": "object", "required": ["id", "plan_id", "status"], "properties": {"id": {"type": "string"}, "project_id": {"type": "string"},
        "plan_id": {"type": "string"}, "status": {"type": "string", "enum": ["VERIFIED_CURRENT_STATE", "PARTIAL", "UNKNOWN"]},
        "reason": {"type": "string", "enum": ["STILL_MISMATCHED", "INCONCLUSIVE", "NOT_EVALUATED", "UNAFFECTED_REGRESSION"]},
        "details": {"type": ["array", "null"], "items": OBJ}, "changes": {"type": ["array", "null"], "items": OBJ},
        "unaffected": {"type": ["array", "null"], "items": OBJ}, "snapshot_digest": {"type": "string"},
        "source_batches": {"type": "object", "additionalProperties": {"type": "string"}}, "created_at": {"type": "string", "format": "date-time"},
        "note": {"type": "string"}}},
    "ScheduleRequest": {"type": "object", "required": ["ruleset_id"], "properties": {"ruleset_id": {"type": "string"}, "interval_seconds": {"type": "integer", "minimum": 300},
        "budget_runs": {"type": "integer", "minimum": 1}}},
    "Zip": {"type": "string", "format": "binary"},
    "PluginManifest": {"$ref": "../schemas/plugin/plugin-manifest.v1.schema.json"},
    "PluginApproval": {"type": "object", "required": ["conformance_digest"], "properties": {"conformance_digest": {"type": "string", "pattern": "^sha256:[0-9a-f]{64}$"}}},
    "PluginConformance": {"type": "object", "required": ["id", "plugin_id", "suite", "artifact_digest", "cases", "passed", "digest"], "properties": {
        "id": {"type": "string"}, "plugin_id": {"type": "string"}, "suite": {"type": "string"}, "artifact_digest": {"type": "string"},
        "fixtures_digest": {"type": "string"}, "runner": {"type": "string", "enum": ["wasm"]}, "passed": {"type": "boolean"},
        "digest": {"type": "string"}, "cases": {"type": "array", "items": {"type": "object", "properties": {"name": {"type": "string",
            "enum": ["preflight", "normal", "denied", "mismatch", "timeout", "cancel", "retry", "cleanup"]}, "passed": {"type": "boolean"},
            "detail": {"type": "string"}, "evidence_digest": {"type": "string"}}}}}},
    "ScheduleAlert": {"$ref": "../schemas/alert/schedule-alert.v1.schema.json"},
    "AlertPage": {"type": "object", "required": ["items"], "properties": {"items": {"type": "array", "items": {"$ref": "#/components/schemas/ScheduleAlert"}},
        "next": {"type": "string"}}},
}


# Cursor pagination of every list resource (internal/api/pagination.go).
PAGE_PARAMS = [
    {"name": "limit", "in": "query", "required": False, "schema": {"type": "integer", "minimum": 1, "default": 1000},
     "description": "Page size; values above 1000 are capped"},
    {"name": "cursor", "in": "query", "required": False, "schema": {"type": "string", "maxLength": 2048},
     "description": "Opaque cursor: the next value of the previous page, unchanged. A cursor from another list or filter is 400 INVALID_INPUT"},
]


def ref(name: str) -> dict:
    return {"$ref": f"#/components/schemas/{name}"}


def problem(desc: str) -> dict:
    return {"description": desc, "content": {"application/problem+json": {"schema": ref("Problem")}}}


def build() -> dict:
    paths: dict[str, dict] = {}
    for method, path, tag, summary, req, status, resp, flags in ROUTES:
        op: dict = {"tags": [tag], "summary": summary, "operationId": re.sub(r"[^a-zA-Z0-9]+", "_", f"{method}{path}").strip("_")}
        params = [{"name": p, "in": "path", "required": True, "schema": {"type": "string"}} for p in re.findall(r"{(\w+)}", path)]
        if "J" in flags:
            params.append({"name": "Idempotency-Key", "in": "header", "required": False, "schema": {"type": "string", "maxLength": 200},
                           "description": "Same key + same input returns the same job; same key + different input is 409 CONFLICT"})
        if method == "get" and resp in ("Page", "TokenPage"):
            params += PAGE_PARAMS
            if path.endswith("/audit"):
                params.append({"name": "after", "in": "query", "required": False, "schema": {"type": "integer", "minimum": 0},
                               "description": "Legacy: return events after this sequence number (ignored when cursor is given)"})
        if "S" in flags:
            params.append({"name": "Last-Event-ID", "in": "header", "required": False, "schema": {"type": "string"}})
        if "C" in flags:
            params.append({"name": "X-SF-CSRF", "in": "header", "required": False, "schema": {"type": "string"},
                           "description": "the session's csrf_token; required on state-changing requests authenticated by the session cookie"})
        if "W" in flags:
            params += [{"name": "X-SF-Signature", "in": "header", "required": True, "schema": {"type": "string"}},
                       {"name": "X-SF-Nonce", "in": "header", "required": False, "schema": {"type": "string"}}]
            op["security"] = []
        if params:
            op["parameters"] = params
        if req:
            ct = "application/zip" if req == "Zip" else "application/json"
            op["requestBody"] = {"required": req not in ("Object",), "content": {ct: {"schema": ref(req)}}}
        if "S" in flags:
            ok = {"description": "event stream", "content": {"text/event-stream": {"schema": {"type": "string"}}}}
        elif "Z" in flags:
            ok = {"description": "signed bundle", "content": {"application/zip": {"schema": ref("Zip")}}}
        else:
            ok = {"description": "OK", "content": {"application/json": {"schema": ref(resp)}}}
        op["responses"] = {str(status): ok, "400": problem("invalid input"), "401": problem("unauthenticated"),
                           "403": problem("policy denied or approval required (code POLICY_DENIED / APPROVAL_REQUIRED)" + (" (global admin required)" if "A" in flags else "")),
                           "404": problem("not found or not visible to the caller"), "409": problem("conflict / stale / inconclusive")}
        paths.setdefault(path, {})[method] = op
    return {
        "openapi": "3.1.0",
        "info": {"title": "StateForensics API", "version": "1.0.0",
                 "description": "Read-only cross-system state forensics. There is intentionally no endpoint that executes "
                                "a recovery against a live system: plans are rehearsed only in an isolated lab.",
                 "license": {"name": "Apache-2.0", "identifier": "Apache-2.0"}},
        "servers": [{"url": "http://127.0.0.1:8080"}],
        "security": [{"bearer": []}, {"session": []}],
        "tags": [{"name": t} for t in dict.fromkeys(r[2] for r in ROUTES)],
        "paths": paths,
        "components": {"securitySchemes": {"bearer": {"type": "http", "scheme": "bearer", "description": "sf_ API token or OIDC ID token"},
                                           "session": {"type": "apiKey", "in": "cookie", "name": "__Host-sf_session",
                                                       "description": "browser session from POST /v1/sessions (sf_session without TLS); state-changing requests also need the X-SF-CSRF header"}},
                       "schemas": SCHEMAS},
    }


def to_yaml(v, indent: int = 0) -> str:
    """Minimal deterministic YAML emitter (JSON-compatible scalars)."""
    pad = "  " * indent
    if isinstance(v, dict):
        if not v:
            return "{}"
        lines = []
        for k, x in v.items():
            key = json.dumps(k) if re.search(r"[^A-Za-z0-9_$.-]", k) or k[:1].isdigit() else k
            if isinstance(x, (dict, list)) and x:
                lines.append(f"{pad}{key}:\n{to_yaml(x, indent + 1)}")
            else:
                lines.append(f"{pad}{key}: {to_yaml(x, 0)}")
        return "\n".join(lines)
    if isinstance(v, list):
        if not v:
            return "[]"
        out = []
        for x in v:
            if isinstance(x, (dict, list)) and x:
                inner = to_yaml(x, indent + 1).lstrip()
                out.append(f"{pad}- {inner}")
            else:
                out.append(f"{pad}- {to_yaml(x, 0)}")
        return "\n".join(out)
    return json.dumps(v, ensure_ascii=False)


if __name__ == "__main__":
    doc = build()
    (ROOT / "api" / "openapi.yaml").write_text("# Generated by scripts/spec/gen_openapi.py — edit the route table there.\n" + to_yaml(doc) + "\n",
                                               encoding="utf-8", newline="\n")
    print(f"api/openapi.yaml: {sum(len(v) for v in doc['paths'].values())} operations")
