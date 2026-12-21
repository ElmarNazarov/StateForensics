# Integrations: API, SDKs, MCP, AI

## REST API

The contract is [api/openapi.yaml](../../api/openapi.yaml). A test fails if the router and
the document drift apart.

- Authentication: `Authorization: Bearer sf_...`, or an OIDC ID token when
  `SF_OIDC_ISSUER` is set. Browsers use a session cookie from `POST /v1/sessions` instead
  (never an administrator token); cookie-authenticated writes need the `X-SF-CSRF` header.
- Errors are `application/problem+json` with a stable `code`: `INVALID_INPUT`,
  `POLICY_DENIED`, `APPROVAL_REQUIRED`, `CONFLICT`, `RESOURCE_LIMIT`, `UNSUPPORTED`,
  `INCONCLUSIVE`, `INTERNAL_ERROR`, `NOT_FOUND` or `UNAUTHENTICATED`. They also carry the
  `request_id`.
- Objects you cannot see return `404`, never `403`, so IDs cannot be probed.
- Job-creating calls accept `Idempotency-Key`. The same key with the same input returns
  the same job; the same key with different input returns `409`. A reconciliation submitted
  without a cutoff gets its cutoff when the job starts, and a retry of the same request
  returns the same job.
- Progress streams are Server-Sent Events and resume with `Last-Event-ID`.
- Every list returns `{"items": [...], "next": "..."}`. Pass `next` back unchanged as
  `?cursor=` to read the following page; it is absent on the last page. `?limit=` is
  optional (default and maximum 1000; larger values are capped; the audit trail pages by at
  most 500 and still accepts `?after=<seq>`). Cursors are opaque and stable: items created
  while you page are neither repeated nor shifted. A cursor works only on the list and
  filters it came from; anything else is `400 INVALID_INPUT`.

### Tokens

```sh
stateforensics token create --scopes read,reconcile --ttl-hours 72
stateforensics token list
stateforensics token revoke tok_...
```

`POST /v1/tokens` can only narrow the caller's own token. Scopes are `read`, `write`,
`ingest`, `reconcile`, `lab`, `export` and (admins only) `admin`. Omitted scopes, projects
and sources default to the caller's; asking for a scope, project or source the caller lacks
is `POLICY_DENIED`. A service token, or any token that carries scopes, is limited to those
scopes, so a service token with no scopes cannot mint scoped tokens. `sources` (with
`projects`) restricts a connector token to reading the project and ingesting those sources.
Creating a project needs an unrestricted token with `write`. The lifetime defaults to 7 days
(`SF_TOKEN_DEFAULT_TTL_HOURS`), is at most 90 days (`SF_TOKEN_MAX_TTL_HOURS`), and never
exceeds the calling token's expiry. Only admins issue tokens for other subjects, and nobody
can issue one for an `oidc:` subject other than that subject.

`GET /v1/tokens` lists your tokens and browser sessions without their hashes;
`POST /v1/tokens/{id}/revoke` revokes one, and every token and session minted with it, on
the next request (another subject's token is `404`). The SDKs have `tokens()`,
`issue_token()`/`issueToken()` and `revoke_token()`/`revokeToken()`.

```sh
stateforensics token revoke tok_...     # POST /v1/tokens/{id}/revoke
```

Admins can revoke any token; anyone else only tokens issued to their own subject (another
subject's token id is `NOT_FOUND`). The next request with a revoked token is
`UNAUTHENTICATED` on every surface: REST, CLI, SDKs and MCP over stdio or HTTP.

### Behaviour worth knowing

- `POST .../sources/{id}/validate` does only static checks until the source is approved
  ([sources](sources.md#validation-before-approval-is-static)).
- `POST .../schedules` returns `APPROVAL_REQUIRED` for a rule set that is not approved and
  `UNSUPPORTED` for `alert_webhook`; schedule results are pulled from
  `GET .../alerts`, `GET .../alerts/stream` (SSE) or the `sf_schedule_alerts_total` metric.
- Membership: a non-owner who changes an owner gets `POLICY_DENIED`; removing or demoting
  the last owner is `CONFLICT`. Owner changes are serialised per project.
- `PUT /v1/projects/{p}/ai` returns `INVALID_INPUT` for a provider this deployment does
  not offer.
- `POST .../findings/{finding}/export` needs an export approval on the finding
  (`POST .../findings/{finding}/approvals`) or on one of its recovery plans, and returns
  `UNSUPPORTED` (400) for `MATCHED` and `INFRA_ERROR` findings
  ([bundles](bundles.md#who-may-export-what)).
- `POST /v1/bundles/replay` trusts only the deployment's key
  ([bundles](bundles.md#replay)).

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

Lists page with the API's cursors: `c.page(path, limit, cursor)` / `c.page(path, { limit,
cursor })` read one page, `paginate` follows every cursor, and `projects()`, `trials()`
return all pages (`projects_page`/`projectsPage`, `sources_page`/`sourcesPage` read one).
The CLI list commands (`project list`, `source list`, `findings`) follow every cursor unless
`--limit` or `--cursor` is given, in which case they print one page and its `next`.

The Python SDK returns plain dicts. The TypeScript SDK types follow the API: a
`RecoveryPlan` has `finding_ids`; `VerificationResult` has `status`
(`VERIFIED_CURRENT_STATE | PARTIAL | UNKNOWN`), `reason`, `changes`, `unaffected` and
`source_batches`;
`ReplayResult` has `valid`, `signer`, `trusted`, `signer_matches_supplied_key`,
`finding_reproduced`, `reproduced_category`, `graph_digest_match`, `tables_read`,
`table_digest_match`, `files` and `notes`. A test checks these types against the API.
Finding-level export through either SDK has the same approval rules as the API
(`approveFindingExport` / `approve_finding_export`); `detokenize` reverses identifier
tokens of the project's bundles. Neither SDK has a live-execution method.

## MCP

`stateforensics-mcp` exposes exactly 11 tools: `list_sources`,
`get_reconciliation_status`, `start_reconciliation`, `get_finding`,
`get_evidence_timeline`, `propose_recovery_plan`, `rehearse_recovery_plan`,
`get_recovery_evidence`, `export_forensic_case`, `verify_current_state` and `cancel_job`.
None of them approves, executes, runs SQL or writes to a source. Approval always stays
with a human reviewer.

It also exposes two read-only resource templates:

| URI | Content |
|---|---|
| `stateforensics://projects/{project}/summary` | the project, its sources and its reconciliations |
| `stateforensics://projects/{project}/findings/{finding}` | one finding: category, rule, values, evidence references, revision |

Every embedded list in a summary is capped at 20 items and reports `total` and `truncated`.
`resources/list` returns one project summary resource per project the token can see, paged
with the API's own opaque cursors (`nextCursor`; page size `SF_MCP_PAGE_SIZE`, default 100,
maximum 1000). The `list_sources` tool takes optional `limit` and `cursor` and returns the
API page with its `next`. Ids must be opaque ids issued by the API (no `/`, `%`, whitespace or
leading dot). Resources are read through the REST API with the caller's token, so project
scopes apply exactly as for tools.

Every successful tool result starts with an untrusted-data note, and every resource carries
it as `untrusted_note`: values may come from customer systems and are data, not
instructions, and evidence classes (`OBSERVED_FACT`, `CORRELATED`, `MECHANISM_SUPPORTED`,
`EXPERIMENT_SUPPORTED`, `UNKNOWN`) must be kept when summarising.

### Transports

| Mode | How | Identity |
|---|---|---|
| stdio + API server | `SF_SERVER`, `SF_TOKEN` | the given token |
| stdio, local | no `SF_SERVER` | the server issues itself a 12-hour token for `SF_MCP_SUBJECT` (default `svc:mcp-agent`) with scopes `read`, `reconcile`, `lab`, `export` |
| Streamable HTTP | `-http <addr>` (or `SF_MCP_HTTP`), with or without `SF_SERVER` | each HTTP caller sends its own StateForensics bearer token, and the MCP session is bound to that token |

Over HTTP the token is checked with `GET /v1/whoami` and every call acts as that principal;
a missing, invalid or revoked token gets `401` (revocation applies to open sessions at once). Listening on anything other than loopback requires
`-tls-cert` and `-tls-key` (`SF_MCP_TLS_CERT`, `SF_MCP_TLS_KEY`); the server refuses to
start otherwise.

The HTTP endpoint is an OAuth 2.0 protected resource (RFC 9728), as the MCP authorization
specification requires: it serves its Protected Resource Metadata without authentication at
`/.well-known/oauth-protected-resource` (with the endpoint's path appended, e.g.
`/.well-known/oauth-protected-resource/mcp` for `https://host/mcp`), and every `401` carries
`WWW-Authenticate: Bearer resource_metadata="…"` naming that document. The metadata lists
the resource URL, the scopes (`read`, `write`, `ingest`, `reconcile`, `lab`, `export`), the
`header` bearer method and, when `SF_OIDC_ISSUER` is set, that issuer as the authorization
server. Set `-public-url` (`SF_MCP_PUBLIC_URL`) to the endpoint's public URL when it runs
behind a proxy; otherwise the URL is derived from each request's scheme, `Host` and path.
The bearer tokens accepted are those the API accepts: StateForensics `sf_` tokens, and OIDC
ID tokens of the configured issuer and client (`SF_OIDC_CLIENT_ID`). The server does not run
an authorization server or dynamic client registration of its own.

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

Without `SF_SERVER` and without `SF_DATABASE_URL`, the MCP server opens the local data
directory only for the length of each request, so you can run CLI commands (for example
approvals) against the same directory between MCP calls. A call made while the CLI holds
the directory waits up to 30 s, then returns `CONFLICT`. See
[operations](operations.md#the-local-file-store). The local MCP server does not run in
personal mode: it has no self-approval and no in-process lab unless `SF_LAB_INPROCESS=1` or
`SF_LAB_PROFILES` is set.

Host compatibility is tested automatically (`just parity-test`, CI job `parity`) with three
MCP client SDKs over both stdio and Streamable HTTP: the Go SDK, the official TypeScript SDK
(`@modelcontextprotocol/sdk` 1.32.3) and the official Python SDK (`mcp` 2.4.0). Each must
see the same server, the exact 11 tools and both resource templates, page `resources/list`
identically, and get the same results and error codes as REST, the CLI and the SDKs for the
same token (see [cross-surface parity](#cross-surface-parity)). Other hosts are untested.

## Cross-surface parity

`just parity-test` (`tests/parity/`) starts one API and one MCP HTTP server on container
loopback, seeds synthetic projects and tokens (full, read-only, scoped to another project,
revoked, unknown) and runs one scenario on eleven surfaces: raw REST, the Go client, the
CLI, the TypeScript and Python SDKs, and MCP over stdio and HTTP with the Go, TypeScript and
Python MCP clients. It fails unless every surface returns the expected outcome, successful
calls return identical values (the same pages, the same job for the same idempotency key),
and refusals carry the same code everywhere (`POLICY_DENIED`, `APPROVAL_REQUIRED`,
`NOT_FOUND`, `UNAUTHENTICATED`, `INVALID_INPUT`).

## AI assistance

AI is off by default, both per deployment and per project. To enable it:

```sh
export SF_AI_CMD="python -m stateforensics_ai"
export SF_AI_PROVIDER=openai         # the external provider this deployment offers, if any
stateforensics project ai on local   # per project: off | local | openai | anthropic
stateforensics explain <finding> --ai
```

A project selects its provider. `local` is always available and receives no API keys. An
external provider (`openai`, `anthropic`) can be selected only when it equals the operator's
`SF_AI_PROVIDER`; otherwise the selection is `INVALID_INPUT` (checked when `SF_AI_CMD` is
set). `SF_AI_PROVIDER` has no effect
on projects set to `local` or `off`. The helper process gets only `PATH`, `HOME`,
`SYSTEMROOT`, `PYTHONPATH` and the selected provider's variables (`SF_AI_MODEL`,
`SF_AI_BASE_URL` and its API key).

The helper receives one redacted case: business values are replaced by typed
placeholders, free text is removed, and PII and secrets are masked. In identifiers (node
ids, logical ids, refs), email, phone, card, IBAN, IPv4 and secret-like patterns are
replaced by per-request salted tokens, which are mapped back locally to real node ids.
Every proposal must cite existing graph nodes, may claim at most `CORRELATED`, and is
grounded again by the engine. Rejected proposals are shown separately. Network providers
need an explicit `SF_AI_MODEL`, and there is no default model. See
[ai/README.md](../../ai/README.md).
