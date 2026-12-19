# Decisions — Projects, roles and isolation (auth-security work package)

No ADR number was assigned to this work package, so its decisions are recorded here.

## D1 Sessions are API tokens of kind `session`

Browser sessions reuse the token store (`kind: "session"`, `sfs_` prefix, `ses_` id) so one
lookup path checks hash, kind, expiry, revocation and the parent chain. `parent_id` links a
self-minted token or session to the token it was minted with; authentication walks the chain
(at most 16 links), so a child of a revoked token is refused even if the cascade missed it.
Tokens an administrator issues for another subject record `issued_with` instead: rotating the
administrator's token must not revoke every provisioned service token.

## D2 CSRF token derived from the session secret

`X-SF-CSRF` = HMAC-SHA256(session secret, "sf-csrf-v1"). Nothing extra is stored and the
cookie secret cannot be derived from it. Together with `SameSite=Strict` and the same-origin
`Origin` check this is defense in depth; `GET /v1/sessions/current` returns it so a reload or
a new tab can resume without the token.

## D3 Global administrators have no implicit project access

The old `Admin` bypass in `Authorize` is removed. Administrators keep deployment operations
(backup, restore, purge, doctor, plugins, the deployment-wide ops view, token administration)
and gain project access only through break-glass memberships (expiring, reasoned, audited in
the project trail). Break-glass is refused to browser sessions (sessions never carry `admin`).

## D4 Policy object stored per version

`project_policy/current` plus `project_policy/v%06d` copies. Version 0 is the implicit
default (self-approval allowed — still bounded by the deployment —, export allowed, no
overrides) and is never stored. The hash covers the normalized content only, so an unchanged
update does not create a version. Plan approvals bind to the hash; a legacy approval without
a hash counts only while version 0 is in force.

## D5 Plaintext listener exceptions

The task asks to refuse a non-loopback plaintext listener unless a trusted TLS proxy is
declared (`SF_TLS_TERMINATED_UPSTREAM=true`). The Compose demo binds `0.0.0.0` inside the
container and publishes the port on the host loopback only; it sets a second, explicitly named
flag `SF_LISTEN_PUBLISHED_LOOPBACK_ONLY=true` (warned at start-up, no `Secure` cookies) rather
than claiming a TLS proxy that does not exist.

## D6 Ops views need an explicit project for operators

Operators query `?project=<id>`; the project-less deployment view stays administrator-only.
This keeps the existing contract (`403` for a non-admin without a project) and avoids
aggregating across projects for a principal.

## D7 Vault paths are relative to a per-project prefix

`vault://kv/erp#dsn` reads `<mount>/data/<prefix>/<project-id>/kv/erp` field `dsn`. The
server adds the project id, so a source cannot name another project's secret; segments are
restricted to `[A-Za-z0-9._-]` without `..`. The token file is re-read on every resolution.
