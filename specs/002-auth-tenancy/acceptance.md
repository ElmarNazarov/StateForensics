# Acceptance — Projects, roles and isolation

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Open gaps

- The web console signs in with a personal token exchanged for a session cookie; the OIDC
  authorization-code login flow in the browser is left to the UI work package.
- The bootstrap admin token keeps its 90-day lifetime; operators rotate it with
  `stateforensics token revoke` after issuing personal tokens (documented in operations.md).
- Helm still injects source secrets as environment variables when operators choose that;
  `vault://` is the recommended path and is now implemented.
