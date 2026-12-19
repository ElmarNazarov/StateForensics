# Acceptance — Controlled cause-injection lab experiments

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Acceptance criteria

- Without an approved, reproduced experiment no hypothesis reaches `EXPERIMENT_SUPPORTED`.
- An approved experiment on `compose-demo@1` with fault `handler_failure` reproduces the S1-like
  "reserved below quantity" violation, its control does not, and the next investigation shows
  `EXPERIMENT_SUPPORTED` with `trial:<id>` and a no-historical-claim statement.
- A fixture that does not model the case reproduces nothing.
- Experiments need a separate reviewer and are bound to finding signature, hypothesis, fault
  and profile.

## Open gaps

- Proposed traceability move: SF-FR-22 and SF-T-21 from `007-evidence-investigation` to
  `014-lab-experiments` (registry owner).
- No MCP tool or SDK method yet; no benchmark case measures experiment precision (SF-NFR-08
  is unchanged by this work).
