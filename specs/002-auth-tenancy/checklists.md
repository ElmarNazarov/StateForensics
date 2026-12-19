# Checklists — auth-security work package

## Security review

- [x] Revocation checked on every request; children and sessions die with the parent.
- [x] No bearer credential stored by the web console; session cookie `HttpOnly`,
      `SameSite=Strict`, `Secure`/`__Host-` behind TLS.
- [x] CSRF token required for cookie-authenticated writes; cross-origin `Origin` refused.
- [x] Global admin tokens cannot open sessions and are refused from browsers.
- [x] No implicit admin access to project data; break-glass expiring, reasoned, audited.
- [x] Owner-only: cloud AI egress, deletion, policy, owner/admin/reviewer grants.
- [x] Approvals reference policy version and hash; stale after a policy change.
- [x] TLS listener; plaintext non-loopback refused without an explicit setting.
- [x] OIDC: issuer, audience, expiry, signature, max lifetime, `email_verified`, namespacing.
- [x] Vault token from a file, never logged; project-relative paths only.
- [x] IDOR: foreign ids are 404 without detail on every object route and the job SSE stream.
- [ ] Full OIDC login flow in the web console (later UI work package).
- [ ] Bootstrap admin token lifetime (90 d) unchanged; rotation is now possible with
      `token revoke` and documented.
