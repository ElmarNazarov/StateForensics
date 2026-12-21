# Access contract (summary; `api/openapi.yaml` is authoritative)

| Endpoint | Who | Notes |
|---|---|---|
| `POST /v1/tokens` | any principal | narrows only; `sources` needs `projects`; `ttl_hours` 0 = default (7 d), max deployment maximum; `Cache-Control: no-store` |
| `GET /v1/tokens[?subject=s\|*]` | own; admins any | no hashes; includes sessions (`kind: "session"`) |
| `POST /v1/tokens/{id}/revoke` | owner of the token; admins | cascades to children; idempotent; other subject → 404 |
| `POST /v1/sessions` | bearer: personal `sf_` token or OIDC ID token | refuses admin, service, session; sets `sf_session` / `__Host-sf_session` (`HttpOnly; SameSite=Strict; Path=/`, `Secure` behind TLS); body has `csrf_token` |
| `GET /v1/sessions/current` | session cookie | session view and `csrf_token`; 404 otherwise |
| `DELETE /v1/sessions/current` | session cookie + `X-SF-CSRF` | revokes and clears the cookie |
| `GET /v1/projects/{p}/policy` | project members | `version`, `hash`, effective self-approval |
| `PUT /v1/projects/{p}/policy` | owners | `expected_version`, both booleans required; overrides within role bounds |
| `GET /v1/projects/{p}/policy/versions/{n}` | project members | 0 = default policy |
| `POST /v1/projects/{p}/break-glass` | global admin, bearer only | `role` auditor\|owner, `reason` 10..500, `ttl_hours` 1..24 |
| `GET /v1/ops/connector-health\|worker-pools?project=p` | `ops.read` in p; admins any | no `project` → admins only (deployment view) |

Cookie-authenticated state-changing requests (`POST`, `PUT`, `DELETE`) need `X-SF-CSRF` and,
when the browser sends `Origin`, the same origin. A bearer header always takes precedence over
the cookie; session secrets (`sfs_`) are never accepted as bearer tokens.
