# Acceptance — Recovery planning and lab rehearsal

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Acceptance criteria of the recovery-lab extension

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
- Probes inside the running lab containers (Compose) find no default route, no public name
  resolution, no outbound connection and no access to the core network, while a runner on
  the core and lab networks reaches both lab profiles and an unsigned call is refused
  (`just lab-isolation-check`).
- `verify-current-state` reports `VERIFIED_CURRENT_STATE` / `PARTIAL` / `UNKNOWN` with a
  reason, target before/after values and the unaffected re-check.

## Open gaps

- Catalog validation runs when a plan is created, not when a rule set is created.
- The lab fixtures are in-memory models of a system (`compose-demo@1`, `shipping-demo@1`),
  not separate deployed ERP/warehouse services. Lab network isolation is tested at runtime for
  Compose (`just lab-isolation-check`) and for the Helm NetworkPolicy on a multi-node kind
  cluster with Calico (`just helm-multinode`, CI job `helm-multinode`, 26/26 probes in
  `benchmarks/results/helm-multinode-20261224T123232Z.json`); not on a production cluster.
- The second lab profile is deployed by Compose, not by the Helm chart.
- MCP exposes the manifest and experiments through the existing read-only evidence tools
  (`get_recovery_evidence`, `get_evidence_timeline`); the §9 tool list is unchanged.
