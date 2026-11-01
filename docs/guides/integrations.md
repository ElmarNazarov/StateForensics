# Integrations: API, SDKs, MCP, AI

## REST API

The contract is [api/openapi.yaml](../../api/openapi.yaml). A test fails if the router and
the document drift apart.

- Authentication: `Authorization: Bearer sf_...`. Create tokens with
  `stateforensics token create --scopes read,reconcile --ttl-hours 72`, or use an OIDC
  access token.
- Errors are `application/problem+json` with a stable `code`: `INVALID_INPUT`,
  `POLICY_DENIED`, `APPROVAL_REQUIRED`, `CONFLICT`, `RESOURCE_LIMIT`, `UNSUPPORTED`,
  `INCONCLUSIVE`, `INTERNAL_ERROR`, `NOT_FOUND` or `UNAUTHENTICATED`. They also carry the
  `request_id`.
- Objects you cannot see return `404`, never `403`, so IDs cannot be probed.
- Job-creating calls accept `Idempotency-Key`. The same key with the same input returns
  the same job; the same key with different input returns `409`.
- Progress streams are Server-Sent Events and resume with `Last-Event-ID`.

## SDKs

```python
from stateforensics import Client          # sdk/python, standard library only
c = Client("http://127.0.0.1:8080", token)
job = c.wait(c.reconcile(project, ruleset_id, idempotency_key="nightly-2026-12-20"))
for f in c.findings(project, category="CONFIRMED_MISMATCH"):
    print(f["logical_id"])
```

```ts
import { Client } from "@stateforensics/sdk";   // sdk/typescript, uses fetch
const c = new Client("http://127.0.0.1:8080", token);
for await (const f of c.findings(project, "CONFIRMED_MISMATCH")) console.log(f.logical_id);
```

Neither SDK has a live-execution method.

## MCP

`stateforensics-mcp` speaks MCP over stdio and exposes exactly 11 tools:
`list_sources`, `get_reconciliation_status`, `start_reconciliation`, `get_finding`,
`get_evidence_timeline`, `propose_recovery_plan`, `rehearse_recovery_plan`,
`get_recovery_evidence`, `export_forensic_case`, `verify_current_state` and `cancel_job`.
None of them approves, executes, runs SQL or writes to a source. Approval always stays
with a human reviewer. Text derived from sources is marked as untrusted in tool output.

```json
{
  "mcpServers": {
    "stateforensics": {
      "command": "stateforensics-mcp",
      "env": { "SF_SERVER": "http://127.0.0.1:8080", "SF_TOKEN": "sf_..." }
    }
  }
}
```

Without `SF_SERVER`, the server opens the local data directory in-process. It issues
itself a non-admin service token for `SF_MCP_SUBJECT` (default `svc:mcp-agent`).

## AI assistance

AI is off by default, both per deployment and per project. To enable it:

```sh
export SF_AI_CMD="python -m stateforensics_ai"
export SF_AI_PROVIDER=local          # off | local | openai | anthropic
stateforensics project ai on local
stateforensics explain <finding> --ai
```

The helper receives one redacted case: business values are replaced by typed
placeholders, free text is removed, and PII and secrets are masked. Only allowlisted
environment variables reach it. Every proposal must cite existing graph nodes, may claim
at most `CORRELATED`, and is grounded again by the engine. Rejected proposals are shown
separately. Network providers need an explicit `SF_AI_MODEL`, and there is no default
model. See [ai/README.md](../../ai/README.md).
