# Plan — Projects, roles and isolation

## Where it lives

- `internal/auth/` — tokens, sessions (`session.go`), cascading revocation, policy object
  (`policy.go`), OIDC verifier (`oidc.go`), authorization matrix.
- `internal/service/access.go` — token list/revoke, sessions, policy, break-glass, ops views,
  source visibility; owner-only checks in `service.go` and `investigate.go`; policy-bound
  approvals in `recovery.go`, `rules.go`, `ops.go`; job result withholding in `jobs.go`.
- `internal/api/access.go` — cookie/CSRF authentication and the access routes.
- `cmd/api/listen.go` — TLS listener and plaintext refusal.
- `internal/sources/vault.go` — Vault KV v2 resolver; `internal/runtime` wires `SF_VAULT_*`
  and token/session lifetimes.
- `cmd/cli` (`token list|revoke`, `project policy`, `project break-glass`), `sdk/python`,
  `sdk/typescript` (`tokens`, `revoke_token`/`revokeToken`, `issue_token`/`issueToken`).
- `apps/web` — sign-in exchanges the token for a session cookie (minimal change; the UI is
  rebuilt by a later work package).
- `crates/artifact/src/bundle.rs` — export policy.

## Contracts

- JSON Schemas in `schemas/`, REST contract in `api/openapi.yaml` (generated from
  `scripts/spec/gen_openapi.py`), engine JSON protocol in `crates/engine`.
- `contracts/access.md` — sessions, CSRF, token and policy endpoints.

## Decisions

- Toolchains and container builds: `docs/adr/0001-toolchain-and-build-environment.md`.
- This work package: `decisions.md`.
