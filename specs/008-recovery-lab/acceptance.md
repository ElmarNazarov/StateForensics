# Acceptance — Recovery planning and lab rehearsal

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Acceptance criteria of the recovery-lab work package

- A rehearsal's lab payload contains no real logical id, business key, restricted value or
  evidence reference; a payload that would is refused (`UNKNOWN` trial).
- Unsigned, wrongly signed and cross-project lab calls fail (401 / 404).
- `LAB_VERIFIED` requires the lab-read baseline, unchanged controls, an executed and detected
  negative control, and safe restart / out-of-order / newer-version runs, in addition to the
  earlier guards; an unsafe adapter rehearses to `FAILED`.
- Every action class except `manual_correction` has a lab adapter in both profiles with
  positive and negative contract cases; `manual_correction` never executes.
- Synthesis composes multi-kind sets and alternative orders within the §8.5 bounds and lists
  every rejected constraint.
- The trial evidence re-derives the same verdict offline; the manifest carries §7's fields.
- `verify-current-state` reports `VERIFIED_CURRENT_STATE` / `PARTIAL` / `UNKNOWN` with a
  reason, target before/after values and the unaffected re-check.

## Open gaps

- Catalog validation runs when a plan is created, not when a rule set is created.
- The lab fixtures are in-memory models of a system (`compose-demo@1`, `shipping-demo@1`),
  not separate deployed ERP/warehouse services; lab network isolation (Compose internal
  network, Helm NetworkPolicy) is still not tested at runtime.
- The second lab profile is deployed by Compose, not by the Helm chart.
- MCP and the Python/TypeScript SDK clients have no manifest or experiment methods yet.
